package azure

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
)

// The parts of a network that decide something: interfaces and their addresses,
// security groups, route tables, public addresses and peerings. They were the
// stored JSON until 2026-12-28. network_filter.go reads them.

const (
	typeNSG           = "Microsoft.Network/networkSecurityGroups"
	typeSecurityRule  = typeNSG + "/securityRules"
	typeRouteTable    = "Microsoft.Network/routeTables"
	typeRoute         = typeRouteTable + "/routes"
	typeNIC           = "Microsoft.Network/networkInterfaces"
	typePublicIP      = "Microsoft.Network/publicIPAddresses"
	typePeering       = typeVNet + "/virtualNetworkPeerings"
	typeResourceGroup = "Microsoft.Resources/resourceGroups"
)

// heldThings are what the writes under way have taken: addresses, or interfaces, by
// the resource being written. Two writes of one resource may overlap, so its
// hold is let go when the last has been stored. nicMu guards them.
type heldThings map[string]*hold

type hold struct {
	writes int
	what   []string
}

func (h *heldThings) add(id string, what ...string) {
	if *h == nil {
		*h = heldThings{}
	}
	id = refKey(id)
	if (*h)[id] == nil {
		(*h)[id] = &hold{}
	}
	(*h)[id].writes++
	(*h)[id].what = append((*h)[id].what, what...)
}

// holder is another resource that has taken something, or "".
func (h heldThings) holder(what, but string) string {
	for id, held := range h {
		if id != refKey(but) && slices.Contains(held.what, what) {
			return id
		}
	}
	return ""
}

func (s *Server) releaseHold(h *heldThings, id string) {
	s.nicMu.Lock()
	defer s.nicMu.Unlock()
	if held := (*h)[refKey(id)]; held != nil {
		if held.writes--; held.writes == 0 {
			delete(*h, refKey(id))
		}
	}
}

type peeringBody struct {
	Properties struct {
		Remote *ref  `json:"remoteVirtualNetwork"`
		Access *bool `json:"allowVirtualNetworkAccess"`
	} `json:"properties"`
}

func registerNetworkPartHooks(s *Server) {
	s.registerListed(typeNSG, typeSecurityRule, "securityRules", checkSecurityRules, func(s *Server, t target, props map[string]any) {
		props["defaultSecurityRules"] = defaultSecurityRules(t.ID)
	})
	s.registerListed(typeRouteTable, typeRoute, "routes", nil, nil)

	s.registerHook(typeNIC, Hook{
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			return s.fillNIC(t, body, existing)
		},
		AfterPut: func(s *Server, t target, body map[string]any) { s.releaseHold(&s.nicPending, t.ID) },
		BeforeDelete: func(s *Server, t target) *armError {
			if vm := s.machineOf(t.ID); vm != "" {
				return &armError{400, "NicInUse", fmt.Sprintf("Network Interface %s is used by existing resource %s. In order to delete the network interface, it must be dissociated from the resource.", t.ID, vm)}
			}
			return nil
		},
	})
	s.registerHook(typePublicIP, Hook{
		// Azure gives a Static address when it is made. Here every one gets it
		// then. It is from 198.18.0.0/15, which is nobody's (RFC 2544), and
		// derived, as a client keeps it.
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			props := body["properties"].(map[string]any)
			if eq(str(props["publicIPAddressVersion"]), "IPv6") {
				return nil
			}
			props["ipAddress"] = publicIPFor(t.ID)
			return nil
		},
	})
	s.registerHook(typePeering, Hook{
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			props := body["properties"].(map[string]any)
			props["peeringState"], props["peeringSyncLevel"] = "Initiated", "FullyInSync"
			if len(s.peeringsBack(t.ParentID, str(objAt(props, "remoteVirtualNetwork")["id"]))) > 0 {
				props["peeringState"] = "Connected"
			}
			return nil
		},
		// Looked for again once this half is stored: of two made at once, the second to
		// be stored sees the first.
		AfterPut: func(s *Server, t target, body map[string]any) {
			for _, r := range s.peeringsBack(t.ParentID, str(objAt(body, "properties", "remoteVirtualNetwork")["id"])) {
				s.setPeeringState(r, "Connected")
				s.setPeeringState(t.ID, "Connected")
			}
		},
		AfterDelete: func(s *Server, t target, body map[string]any) {
			for _, r := range s.peeringsBack(t.ParentID, str(objAt(body, "properties", "remoteVirtualNetwork")["id"])) {
				s.setPeeringState(r, "Disconnected")
			}
		},
	})
}

func publicIPFor(id string) string {
	sum := sha256.Sum256([]byte("nimbus/azure/public-ip/" + strings.ToLower(id)))
	return fmt.Sprintf("198.%d.%d.%d", 18+int(sum[0])%2, sum[1], 1+int(sum[2])%254)
}

// peeringsBack are the remote network's peerings with this one.
func (s *Server) peeringsBack(vnet, remote string) []string {
	var out []string
	for _, r := range s.store.Children(remote) {
		var p peeringBody
		if remote != "" && eq(r.Type, typePeering) && json.Unmarshal(r.Body, &p) == nil && p.Properties.Remote.key() == refKey(vnet) {
			out = append(out, r.ID)
		}
	}
	return out
}

func (s *Server) setPeeringState(id, state string) {
	_ = s.store.Update(id, func(body map[string]any) error {
		objAt(body, "properties")["peeringState"] = state
		return nil
	})
}

// registerListed registers a type that has its children in a list of its own as
// well, as a VNet has its subnets: a rule may be written inside its group or by
// itself, and each client reads it both ways. Written only one way, the other
// did not know it.
func (s *Server) registerListed(parent, child, field string, check func(list []any) *armError, fill func(*Server, target, map[string]any)) {
	entry := func(parentID string, item map[string]any) {
		id := parentID + "/" + field + "/" + str(item["name"])
		item["id"], item["type"], item["etag"] = id, child, etagFor(id)
		p, _ := item["properties"].(map[string]any)
		if p == nil {
			p = map[string]any{}
		}
		p["provisioningState"] = "Succeeded"
		item["properties"] = p
	}
	s.registerHook(parent, Hook{
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			props := body["properties"].(map[string]any)
			if _, sent := props[field]; !sent {
				props[field] = objAt(existing, "properties")[field] // they were made by themselves
			}
			list := []any{}
			for _, raw := range asList(props[field]) {
				if item, ok := raw.(map[string]any); ok && str(item["name"]) != "" {
					entry(t.ID, item)
					list = append(list, item)
				}
			}
			props[field] = list
			if fill != nil {
				fill(s, t, props)
			}
			if check != nil {
				return check(list)
			}
			return nil
		},
		AfterPut: func(s *Server, t target, body map[string]any) {
			want := map[string]bool{}
			for _, raw := range asList(objAt(body, "properties")[field]) {
				item := raw.(map[string]any)
				id := str(item["id"])
				want[strings.ToLower(id)] = true
				b, _ := json.Marshal(item)
				if had, err := s.store.Get(id); err == nil && string(had.Body) == string(b) {
					continue
				}
				s.store.Put(&core.Resource{Cloud: "azure", ID: id, Type: child, Name: str(item["name"]), ParentID: t.ID, Backing: "modelled", Body: b})
			}
			for _, r := range s.store.Children(t.ID) {
				if eq(r.Type, child) && !want[strings.ToLower(r.ID)] {
					_, _ = s.store.Delete(r.ID)
				}
			}
		},
		BeforeDelete: func(s *Server, t target) *armError {
			by := s.subnetsWith(t.ID)
			if parent == typeNSG {
				by = append(by, s.nicsWith(t.ID)...)
			}
			if len(by) == 0 {
				return nil
			}
			what := parent[strings.LastIndex(parent, "/")+1 : len(parent)-1]
			return &armError{400, "InUse" + strings.ToUpper(what[:1]) + what[1:] + "CannotBeDeleted",
				fmt.Sprintf("%s cannot be deleted because it is in use by the following resources: %s.", t.ID, strings.Join(by, ", "))}
		},
	})
	s.registerHook(child, Hook{
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			body["etag"] = etagFor(t.ID)
			if check == nil {
				return nil
			}
			list := []any{body}
			var parent map[string]any
			s.read(t.ParentID, &parent)
			for _, raw := range asList(objAt(parent, "properties")[field]) {
				if item, ok := raw.(map[string]any); ok && !eq(str(item["name"]), t.Name) {
					list = append(list, item)
				}
			}
			return check(list)
		},
		AfterPut: func(s *Server, t target, body map[string]any) {
			s.updateListed(t.ParentID, field, t.Name, body)
		},
		AfterDelete: func(s *Server, t target, body map[string]any) {
			s.updateListed(t.ParentID, field, t.Name, nil)
		},
	})
}

// updateListed puts a child into its parent's list, in its old place if it had
// one, or takes it out.
func (s *Server) updateListed(parentID, field, name string, item map[string]any) {
	_ = s.store.Update(parentID, func(body map[string]any) error {
		props, _ := body["properties"].(map[string]any)
		if props == nil {
			return errNoChange
		}
		list := []any{}
		for _, raw := range asList(props[field]) {
			if had, ok := raw.(map[string]any); !ok || !eq(str(had["name"]), name) {
				list = append(list, raw)
			} else if item != nil {
				list, item = append(list, item), nil
			}
		}
		if item != nil {
			list = append(list, item)
		}
		props[field] = list
		return nil
	})
}

// checkSecurityRules refuses what Azure does: a number out of its range, and two
// rules of one direction with the same.
func checkSecurityRules(list []any) *armError {
	seen := map[string]string{}
	for _, raw := range list {
		item, _ := raw.(map[string]any)
		p, name := objAt(item, "properties"), str(item["name"])
		if aerr := checkSecurityRule(item); aerr != nil {
			return aerr
		}
		n := numberOf(p["priority"])
		if n < 100 || n > 4096 {
			return &armError{400, "SecurityRuleInvalidPriority", fmt.Sprintf("Security rule has invalid Priority. Value provided: %v Allowed range 100-4096.", p["priority"])}
		}
		k := fmt.Sprint(strings.ToLower(str(p["direction"])), n)
		if other := seen[k]; other != "" {
			return &armError{400, "SecurityRuleConflict", fmt.Sprintf("Security rule %s conflicts with rule %s. Rules cannot have the same Priority and Direction.", name, other)}
		}
		seen[k] = name
	}
	return nil
}

// checkSecurityRule refuses a rule with something left out or that cannot be
// read. Read leniently, one without ports was one for all of them. The codes are
// Nimbus's, but for the shape of their names.
func checkSecurityRule(item map[string]any) *armError {
	var r securityRule
	raw, _ := json.Marshal(item)
	err := json.Unmarshal(raw, &r)
	bad := func(what string) *armError {
		return &armError{400, "SecurityRuleInvalid" + strings.ReplaceAll(what, " ", ""), fmt.Sprintf("Security rule %s has invalid %s.", str(item["name"]), what)}
	}
	p := r.Properties
	oneOf := func(s string, of ...string) bool {
		return slices.ContainsFunc(of, func(o string) bool { return eq(o, s) })
	}
	ports := func(one string, more []string) bool {
		return !slices.ContainsFunc(portRanges(one, more), func(r *[2]int) bool {
			return r != nil && (r[0] < 0 || r[1] > 65535 || r[0] > r[1])
		})
	}
	addresses := func(one string, more []string, groups []ref) bool {
		all := append([]string{one}, more...)
		return len(groups) > 0 || slices.ContainsFunc(all, func(a string) bool { return a != "" })
	}
	switch {
	case err != nil:
		return &armError{400, "InvalidRequestFormat", fmt.Sprintf("Security rule %s cannot be read: %v", str(item["name"]), err)}
	case !oneOf(p.Direction, "Inbound", "Outbound"):
		return bad("Direction")
	case !oneOf(p.Access, "Allow", "Deny"):
		return bad("Access")
	case !oneOf(p.Protocol, "*", "Tcp", "Udp", "Icmp", "Esp", "Ah"):
		return bad("Protocol")
	case !ports(p.SourcePort, p.SourcePorts):
		return bad("Source Port Range")
	case !ports(p.Port, p.Ports):
		return bad("Destination Port Range")
	case !addresses(p.Source, p.Sources, p.SourceGroups) || !readableAddresses(p.Source, p.Sources):
		return bad("Source Address Prefix")
	case !addresses(p.To, p.Tos, p.ToGroups) || !readableAddresses(p.To, p.Tos):
		return bad("Destination Address Prefix")
	}
	return nil
}

// addressOldNICs gives an address to the interfaces that a Nimbus from before
// 2026-12-28 saved without one. Their machines would be on no network.
func (s *Server) addressOldNICs() {
	s.eachNIC(func(id string, nic nicBody) {
		t, ok := parseTarget(id)
		body := s.storedBody(id)
		if !ok || body == nil || !slices.ContainsFunc(nic.Properties.Configs, func(c nicConfig) bool {
			return c.Properties.Address == "" && c.Properties.Subnet.key() != "" && c.four()
		}) {
			return
		}
		if aerr := s.fillNIC(t, body, s.storedBody(id)); aerr == nil {
			_ = s.store.Update(id, func(was map[string]any) error {
				was["properties"] = body["properties"]
				return nil
			})
			s.releaseHold(&s.nicPending, id)
		}
	})
}

// refuseTakenNIC keeps a second machine from an interface that is on one, and
// so from its address. It holds them for this machine until it is stored, or two
// written at once had the same one.
func (s *Server) refuseTakenNIC(vm string, body map[string]any) *armError {
	raw, _ := json.Marshal(body)
	nics := nicsOf(raw)
	s.nicMu.Lock()
	defer s.nicMu.Unlock()
	for _, nic := range nics {
		other := s.machineOf(nic)
		if other == "" {
			other = s.vmPending.holder(nic, vm)
		}
		if other != "" && !eq(other, vm) {
			return &armError{400, "NicInUse", fmt.Sprintf("Network Interface %s is used by existing resource %s.", nic, other)}
		}
	}
	s.vmPending.add(vm, nics...)
	return nil
}

// fillNIC gives an interface its addresses. "Azure reserves five IP addresses in
// every subnet": the first four and the last.
func (s *Server) fillNIC(t target, body, existing map[string]any) *armError {
	props := body["properties"].(map[string]any)
	sum := sha256.Sum256([]byte(strings.ToLower(t.ID) + "/mac"))
	props["macAddress"] = fmt.Sprintf("00-0D-3A-%02X-%02X-%02X", sum[0], sum[1], sum[2])
	props["primary"] = true
	delete(props, "virtualMachine")
	if vm := s.machineOf(t.ID); vm != "" {
		props["virtualMachine"] = map[string]any{"id": vm}
	}
	had := map[string]map[string]any{}
	for _, raw := range asList(objAt(existing, "properties")["ipConfigurations"]) {
		if c, ok := raw.(map[string]any); ok {
			had[strings.ToLower(str(c["name"]))] = objAt(c, "properties")
		}
	}
	s.nicMu.Lock()
	defer s.nicMu.Unlock()
	mine := map[string]bool{}
	for i, raw := range asList(props["ipConfigurations"]) {
		c, _ := raw.(map[string]any)
		p, _ := c["properties"].(map[string]any)
		if p == nil {
			continue
		}
		id := t.ID + "/ipConfigurations/" + str(c["name"])
		c["id"], c["etag"], c["type"] = id, etagFor(id), typeNIC+"/ipConfigurations"
		p["provisioningState"] = "Succeeded"
		setDefault(p, "privateIPAddressVersion", "IPv4")
		setDefault(p, "privateIPAllocationMethod", "Dynamic")
		if _, said := p["primary"]; !said {
			p["primary"] = i == 0
		}
		subnet := strings.TrimRight(str(objAt(p, "subnet")["id"]), "/")
		if v := str(p["privateIPAddressVersion"]); !eq(v, "IPv4") && !eq(v, "IPv6") {
			return &armError{400, "InvalidRequestFormat", fmt.Sprintf("'%s' is not an IP address version: IPv4 or IPv6.", v)}
		}
		if subnet == "" || !eq(str(p["privateIPAddressVersion"]), "IPv4") {
			continue
		}
		var sn subnetBody
		if !s.read(subnet, &sn) {
			return &armError{400, "InvalidResourceReference", fmt.Sprintf("Resource %s referenced by resource %s was not found. Please make sure that the referenced resource exists, and that both resources are in the same region.", subnet, t.ID)}
		}
		was, asked := "", str(p["privateIPAddress"])
		if h := had[strings.ToLower(str(c["name"]))]; refKey(str(objAt(h, "subnet")["id"])) == refKey(subnet) {
			was = str(h["privateIPAddress"])
		}
		if !eq(str(p["privateIPAllocationMethod"]), "Static") {
			asked = ""
		} else if asked == "" {
			return &armError{400, "PrivateIPAddressRequired", fmt.Sprintf("The static address of %s is not given.", id)}
		}
		ip, aerr := freeAddress(sn, subnet, asked, was, s.takenAddresses(subnet, t.ID, mine))
		if aerr != nil {
			return aerr
		}
		p["privateIPAddress"] = ip
		mine[ip] = true
		vnet, _, _ := strings.Cut(refKey(subnet), "/subnets/")
		dns, _ := props["dnsSettings"].(map[string]any)
		if dns == nil {
			dns = map[string]any{}
			props["dnsSettings"] = dns
		}
		dns["internalDomainNameSuffix"] = internalDomain(vnet)
		if label := str(dns["internalDnsNameLabel"]); label != "" {
			dns["internalFqdn"] = label + "." + internalDomain(vnet)
		}
	}
	// Since when it has its name; see network_filter.go.
	label := func(b map[string]any) string {
		dns := objAt(b, "properties", "dnsSettings")
		return str(dns["internalDnsNameLabel"]) + "." + str(dns["internalDomainNameSuffix"])
	}
	body[namedSince] = existing[namedSince]
	if body[namedSince] == nil || !eq(label(body), label(existing)) {
		body[namedSince] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	// Held until the interface is stored, or two made at once had one address.
	s.nicPending.add(t.ID, slices.Collect(maps.Keys(mine))...)
	return nil
}

func freeAddress(sn subnetBody, subnet, asked, was string, taken map[string]bool) (string, *armError) {
	for _, r := range sn.ranges() {
		p, err := netip.ParsePrefix(r)
		if err != nil || !p.Addr().Is4() || p.Bits() > 29 {
			continue
		}
		p = p.Masked()
		four := p.Addr().As4()
		first, size := binary.BigEndian.Uint32(four[:]), uint32(1)<<(32-p.Bits())
		at := func(n uint32) string {
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], first+n)
			return netip.AddrFrom4(b).String()
		}
		if asked == "" && was != "" && !taken[was] {
			return was, nil
		}
		if a, err := netip.ParseAddr(asked); err == nil && p.Contains(a) {
			b := a.As4()
			switch n := binary.BigEndian.Uint32(b[:]) - first; {
			case n < 4 || n == size-1:
				return "", &armError{400, "PrivateIPAddressInReservedRange", fmt.Sprintf("Private static IP address %s falls within reserved IP range of subnet prefix %s.", asked, r)}
			case taken[asked]:
				return "", &armError{400, "PrivateIPAddressInUse", fmt.Sprintf("Private static IP address %s is already in use.", asked)}
			}
			return asked, nil
		}
		for n := uint32(4); asked == "" && n < size-1; n++ {
			if ip := at(n); !taken[ip] {
				return ip, nil
			}
		}
	}
	if asked != "" {
		return "", &armError{400, "PrivateIPAddressNotInSubnet", fmt.Sprintf("Private static IP address %s does not belong to the range of subnet %s.", asked, subnet)}
	}
	return "", &armError{400, "SubnetIsFull", fmt.Sprintf("Subnet %s does not have enough capacity for 1 IP addresses.", subnet)}
}

// takenAddresses are those of the other interfaces of a subnet, and mine. nicMu
// is held.
func (s *Server) takenAddresses(subnet, but string, mine map[string]bool) map[string]bool {
	taken := map[string]bool{}
	for ip := range mine {
		taken[ip] = true
	}
	for id, held := range s.nicPending {
		for _, ip := range held.what {
			if id != refKey(but) {
				taken[ip] = true
			}
		}
	}
	s.eachNIC(func(id string, nic nicBody) {
		for _, c := range nic.Properties.Configs {
			if !eq(id, but) && eq(c.Properties.Subnet.key(), subnet) {
				taken[c.Properties.Address] = true
			}
		}
	})
	return taken
}

func (s *Server) eachNIC(do func(id string, nic nicBody)) {
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeNIC) }) {
		var nic nicBody
		if json.Unmarshal(r.Body, &nic) == nil {
			do(r.ID, nic)
		}
	}
}

// nicsWith are the interfaces that a security group is on.
func (s *Server) nicsWith(group string) (out []string) {
	s.eachNIC(func(id string, nic nicBody) {
		if nic.Properties.SecurityGroup.key() == strings.ToLower(group) {
			out = append(out, id)
		}
	})
	return out
}

// subnetsWith are the subnets that a security group or a route table is on.
func (s *Server) subnetsWith(id string) (out []string) {
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeSubnet) }) {
		var sn subnetBody
		if json.Unmarshal(r.Body, &sn) == nil &&
			slices.Contains([]string{sn.Properties.SecurityGroup.key(), sn.Properties.RouteTable.key()}, strings.ToLower(id)) {
			out = append(out, r.ID)
		}
	}
	return out
}

// refuseUsedSubnet keeps a subnet, or the network around it, while an interface
// is in it.
func (s *Server) refuseUsedSubnet(id string) *armError {
	var by []string
	s.eachNIC(func(nic string, b nicBody) {
		if slices.ContainsFunc(b.Properties.Configs, func(c nicConfig) bool {
			return strings.HasPrefix(c.Properties.Subnet.key()+"/", strings.ToLower(id)+"/")
		}) {
			by = append(by, nic)
		}
	})
	if len(by) == 0 {
		return nil
	}
	return &armError{400, "InUseSubnetCannotBeDeleted", fmt.Sprintf("Subnet %s is in use by %s and cannot be deleted. In order to delete the subnet, delete all the resources within the subnet.", lastPathSegment(id), strings.Join(by, ", "))}
}

// machineOf is the virtual machine that an interface is on.
func (s *Server) machineOf(nic string) string {
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeVirtualMachine) }) {
		if slices.ContainsFunc(nicsOf(r.Body), func(id string) bool { return id == refKey(nic) }) {
			return r.ID
		}
	}
	return ""
}

// nicsOf are the interfaces of a machine, as refKey has them.
func nicsOf(raw []byte) []string {
	var vm struct {
		Properties struct {
			Network struct {
				NICs []ref `json:"networkInterfaces"`
			} `json:"networkProfile"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(raw, &vm)
	var out []string
	for _, n := range vm.Properties.Network.NICs {
		out = append(out, refKey(n.ID))
	}
	return out
}

// tieNICs writes on each interface which machine it is on, which is where az
// reads a machine's addresses from (az vm list-ip-addresses).
func (s *Server) tieNICs() {
	s.eachNIC(func(id string, _ nicBody) {
		vm := s.machineOf(id)
		_ = s.store.Update(id, func(body map[string]any) error {
			props := objAt(body, "properties")
			if str(objAt(props, "virtualMachine")["id"]) == vm {
				return errNoChange
			}
			if vm == "" {
				delete(props, "virtualMachine")
			} else {
				props["virtualMachine"] = map[string]any{"id": vm}
				body[namedSince] = time.Now().UTC().Format(time.RFC3339Nano)
			}
			return nil
		})
	})
}
