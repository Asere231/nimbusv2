package gcp

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
)

// Reserved addresses, and which address an instance gets.
//
// Google's addresses and globalAddresses references, read 2026-12-27. An
// address is EXTERNAL unless it says INTERNAL. An internal one is taken from
// its subnetwork's range, and what is reserved is given to nobody else: an
// instance gets it by asking for it. Whether one is in use, and by what, is
// worked out when it is read, so that it cannot be out of step with the
// instances and routers that have it.
//
// The codes and words of the refusals are Nimbus's, except in-use, which is
// that of a network (compute_inuse.go). A global address is reserved and read
// back, and nothing here can use one: that takes a load balancer.

// claimed is every internal address somebody has on a subnetwork, or on a
// network where the instances name no subnetwork.
func (s *Server) claimed(subnetwork, network string) (byInstance, reserved map[string]string) {
	byInstance, reserved = map[string]string{}, map[string]string{}
	for _, res := range s.store.List(func(r *core.Resource) bool {
		return r.Cloud == "gcp" && (r.Type == TypeInstance || r.Type == TypeAddress)
	}) {
		var body addressed
		if json.Unmarshal(res.Body, &body) != nil {
			continue
		}
		if res.Type == TypeAddress {
			if body.AddressType == "INTERNAL" && subnetwork != "" && strings.EqualFold(body.Subnetwork, subnetwork) {
				reserved[body.Address] = res.ID
			}
			continue
		}
		for _, nic := range body.NICs {
			if strings.EqualFold(nic.Subnetwork, subnetwork) && (subnetwork != "" || strings.EqualFold(nic.Network, network)) {
				byInstance[nic.NetworkIP] = res.ID
			}
		}
	}
	return byInstance, reserved
}

// addressed is what an address, an instance and a router say about addresses.
type addressed struct {
	Address     string `json:"address"`
	AddressType string `json:"addressType"`
	Subnetwork  string `json:"subnetwork"`
	NICs        []struct {
		Network       string `json:"network"`
		Subnetwork    string `json:"subnetwork"`
		NetworkIP     string `json:"networkIP"`
		AccessConfigs []struct {
			NatIP string `json:"natIP"`
		} `json:"accessConfigs"`
	} `json:"networkInterfaces"`
	NATs []nat `json:"nats"`
}

// exactNames takes out of a body every field that is one of these but for its
// case. Go's decoder does not tell the two apart and a map does, so what was
// checked in one reading would be something else in the next. Google refuses a
// field it does not know.
func exactNames(v any) {
	switch v := v.(type) {
	case []any:
		for _, x := range v {
			exactNames(x)
		}
	case map[string]any:
		for k, x := range v {
			// Up and then down, as the decoder also takes a long s for an s and
			// the Kelvin sign for a k.
			if known := computeNames[strings.ToLower(strings.ToUpper(k))]; known != "" && known != k {
				delete(v, k)
			} else if k != "labels" {
				exactNames(x)
			}
		}
	}
}

var computeNames = func() map[string]string {
	out := map[string]string{}
	for _, name := range strings.Fields("name network subnetwork region zone address addressType purpose ipVersion status users labels " +
		"labelFingerprint prefixLength ipCidrRange networkInterfaces networkIP accessConfigs natIP networkTier nats natIps " +
		"natIpAllocateOption sourceSubnetworkIpRangesToNat sourceIpRangesToNat subnetworks endpointTypes type " +
		"tags items metadata serviceAccounts email scopes disks initializeParams sourceImage machineType " +
		"peerings networkPeering peerNetwork vpnGateway vpnGatewayInterface peerGcpGateway peerExternalGateway router sharedSecret " +
		"interfaces linkedVpnTunnel ipRange bgp asn bgpPeers interfaceName peerIpAddress peerAsn " +
		"direction priority disabled allowed denied IPProtocol ports sourceRanges destinationRanges sourceTags targetTags " +
		"sourceServiceAccounts targetServiceAccounts destRange nextHopGateway nextHopInstance nextHopIp " +
		"source sourceSnapshot sourceDisk sourceInstantSnapshot sourceStorageObject sourceMachineImage sizeGb diskSizeGb diskType diskName " +
		"deviceName mode boot autoDelete interface index physicalBlockSizeBytes provisionedIops provisionedThroughput " +
		"nimbusDisk nimbusNote lastAttachTimestamp lastDetachTimestamp") {
		out[strings.ToLower(name)] = name
	}
	return out
}()

// defaultRange is what a network's own subnetworks are cut from, for an
// instance that names none.
var defaultRange = netip.MustParsePrefix("10.128.0.0/9")

func (s *Server) rangeOf(subnetwork string) netip.Prefix {
	res, err := s.store.Get(subnetwork)
	if err != nil {
		return defaultRange
	}
	var body struct {
		Range string `json:"ipCidrRange"`
	}
	_ = json.Unmarshal(res.Body, &body)
	p, err := netip.ParsePrefix(body.Range)
	if err != nil || !p.Addr().Is4() {
		return defaultRange
	}
	return p.Masked()
}

// internalIP is the address of an interface or a reservation: the one asked
// for, or the first that nobody has. The caller holds addrMu until it has
// stored it. self is the one asking, which may be there already.
func (s *Server) internalIP(asked, subnetwork, network, self string) (string, *apiError) {
	byInstance, reserved := s.claimed(subnetwork, network)
	within := s.rangeOf(subnetwork)
	isReservation := !strings.Contains(self, "/instances/")
	if asked != "" {
		a, err := netip.ParseAddr(asked)
		switch {
		case err != nil || !a.Is4():
			return "", badRequest("Invalid value for field 'networkIP': '%s'. It is not an IPv4 address.", asked)
		case !usable(within, a):
			return "", badRequest("Requested internal IP address '%s' is outside the subnetwork's range %s, or one that every subnetwork keeps for itself.", asked, within)
		case byInstance[asked] != "" && byInstance[asked] != self && !isReservation, // a reservation may take over one in use
			reserved[asked] != "" && isReservation:
			return "", addressTaken(asked)
		}
		return asked, nil
	}
	a := within.Addr()
	if within == defaultRange {
		a = netip.MustParseAddr(internalIPFor(self)).Prev()
	}
	for a = a.Next(); within.Contains(a); a = a.Next() {
		if ip := a.String(); usable(within, a) && byInstance[ip] == "" && reserved[ip] == "" {
			return ip, nil
		}
	}
	return "", errorf(http.StatusBadRequest, "ipSpaceExhausted", "RESOURCE_EXHAUSTED", "IP space of '%s' is exhausted.", relativeName(subnetwork))
}

// usable leaves out the four that Google keeps in every range: the network's,
// the gateway's, the one before the last and the last.
func usable(within netip.Prefix, a netip.Addr) bool {
	return within.Contains(a) && within.Contains(a.Prev()) && within.Contains(a.Prev().Prev()) &&
		within.Contains(a.Next()) && within.Contains(a.Next().Next())
}

func addressTaken(ip string) *apiError {
	return badRequest("IP '%s' is already being used by another resource.", ip)
}

// externalIP checks an external address that a client asks for: it has to be
// one reserved in the instance's region, and nobody else's.
func (s *Server) externalIP(asked, region, self string) *apiError {
	if asked == "" {
		return nil
	}
	all := s.store.List(func(r *core.Resource) bool { return r.Cloud == "gcp" })
	for _, res := range all {
		var body addressed
		if res.Type != TypeAddress || res.Location != region || json.Unmarshal(res.Body, &body) != nil ||
			body.AddressType != "EXTERNAL" || body.Address != asked {
			continue
		}
		for _, user := range s.addressUsers(res, all) {
			if user != self {
				return badRequest("External IP address '%s' is already in-use.", asked)
			}
		}
		return nil
	}
	return badRequest("External IP address '%s' is not reserved in region %s. Reserve it first, or leave natIP out for an ephemeral one.", asked, region)
}

func regionOfZone(zone string) string {
	zone = lastSegment(zone)
	return zone[:max(strings.LastIndex(zone, "-"), 0)]
}

// addressUsers are the instances and routers that have an address. It is given
// every resource, as it is also asked under the store's lock.
func (s *Server) addressUsers(address *core.Resource, all []*core.Resource) []string {
	var a addressed
	if address.Type != TypeAddress || json.Unmarshal(address.Body, &a) != nil {
		return nil
	}
	var users []string
	for _, res := range all {
		if res.Cloud != "gcp" || res.Type != TypeInstance && res.Type != TypeRouter {
			continue
		}
		var body addressed
		if json.Unmarshal(res.Body, &body) != nil {
			continue
		}
		has := false
		for _, nic := range body.NICs {
			if a.AddressType == "INTERNAL" {
				has = has || nic.NetworkIP == a.Address && strings.EqualFold(nic.Subnetwork, a.Subnetwork)
				continue
			}
			for _, cfg := range nic.AccessConfigs {
				has = has || cfg.NatIP == a.Address && regionOfZone(res.Location) == address.Location
			}
		}
		for _, n := range body.NATs {
			has = has || slices.ContainsFunc(n.IPs, func(ip string) bool { return strings.EqualFold(s.linkFor(ip), address.ID) })
		}
		if has {
			users = append(users, res.ID)
		}
	}
	return users
}

// viewed is a resource as it is read: an address with its status and users, a
// network with the state of its peerings, a tunnel with whether it is up,
// and everything else as it is stored.
func (s *Server) viewed(res *core.Resource) *core.Resource {
	if res.Type != TypeAddress && res.Type != TypeGlobalAddress && res.Type != TypeNetwork && res.Type != TypeVPNTunnel && res.Type != TypeDisk {
		return res
	}
	var body map[string]any
	if json.Unmarshal(res.Body, &body) != nil {
		return res
	}
	switch res.Type {
	case TypeNetwork:
		s.viewPeerings(res.ID, body)
	case TypeVPNTunnel:
		s.viewTunnel(res.ID, body)
	case TypeDisk:
		s.viewDisk(res.ID, body)
	default:
		body["status"] = "RESERVED"
		if users := s.addressUsers(res, s.store.List(func(r *core.Resource) bool { return r.Cloud == "gcp" })); len(users) > 0 {
			body["status"], body["users"] = "IN_USE", users
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return res
	}
	out := *res
	out.Body = raw
	return &out
}

// fillAddress is a reservation's create. The caller holds addrMu.
func (s *Server) fillAddress(scope string, body map[string]any) *apiError {
	link, asked := str(body["selfLink"]), str(body["address"])
	regional := scope != "global"
	if regional {
		body["region"] = s.computeProjectLink() + "/" + scope
	}
	body["addressType"] = orDefault(body["addressType"], "EXTERNAL")
	body["networkTier"] = orDefault(body["networkTier"], "PREMIUM")
	body["labelFingerprint"] = labelsFingerprint(link, mapOf(body["labels"]))
	delete(body, "status")
	delete(body, "users")
	v6 := str(body["ipVersion"]) == "IPV6"
	switch kind := str(body["addressType"]); {
	case kind == "EXTERNAL" && v6 && regional, kind == "INTERNAL" && v6:
		return badRequest("Nimbus reserves IPv6 addresses only as global external ones.")
	case kind == "EXTERNAL" && (str(body["subnetwork"]) != "" || str(body["network"]) != ""):
		return badRequest("An EXTERNAL address has no network and no subnetwork.")
	case kind == "EXTERNAL" && asked != "":
		// Only one that an instance has already, which keeps it from now on.
		if !regional || !s.hasExternal(asked, strings.TrimPrefix(scope, "regions/")) {
			return badRequest("Invalid value for field 'address': '%s'. An external address is Google's to choose, unless it is the ephemeral one of an instance in the region.", asked)
		}
	case kind == "EXTERNAL" && v6:
		four := netip.MustParseAddr(externalIPFor(link)).As4()
		six := netip.MustParseAddr("2001:db8::").As16() // for documentation, so nobody's
		copy(six[4:], four[:])
		body["address"] = netip.AddrFrom16(six).String()
	case kind == "EXTERNAL":
		body["address"] = externalIPFor(link)
	case kind != "INTERNAL":
		return badRequest("Invalid value for field 'addressType': '%s'.", kind)
	case regional:
		subnetwork := str(body["subnetwork"])
		if subnetwork == "" || str(body["network"]) != "" {
			return badRequest("A regional INTERNAL address names the subnetwork it is reserved in, and no network.")
		}
		subnetwork = s.linkFor(subnetwork)
		if res, err := s.store.Get(subnetwork); err != nil || res.Type != TypeSubnetwork {
			return notFound("The resource '%s' was not found", relativeName(subnetwork))
		}
		body["subnetwork"] = subnetwork
		body["purpose"] = orDefault(body["purpose"], "GCE_ENDPOINT")
		ip, aerr := s.internalIP(asked, subnetwork, "", link)
		if aerr != nil {
			return aerr
		}
		body["address"] = ip
	default:
		return s.fillGlobalInternal(asked, body)
	}
	return nil
}

// fillGlobalInternal is a range for Google's own services, or one address for
// Private Service Connect. One that is not asked for is found among those that
// overlap nothing on the network.
func (s *Server) fillGlobalInternal(asked string, body map[string]any) *apiError {
	network := s.linkFor(str(body["network"]))
	if res, err := s.store.Get(network); err != nil || res.Type != TypeNetwork {
		return badRequest("A global INTERNAL address names the network it is reserved in.")
	}
	body["network"] = network
	bits := 32
	if n, ok := body["prefixLength"].(float64); ok {
		bits = int(n)
	}
	if bits < 8 || bits > 32 {
		return badRequest("Invalid value for field 'prefixLength': '%d'. Must be from 8 to 32.", bits)
	}
	var has []netip.Prefix
	for _, res := range s.store.List(func(r *core.Resource) bool {
		return r.Cloud == "gcp" && (r.Type == TypeSubnetwork || r.Type == TypeGlobalAddress)
	}) {
		var b struct {
			Network string  `json:"network"`
			Range   string  `json:"ipCidrRange"`
			Address string  `json:"address"`
			Bits    float64 `json:"prefixLength"`
		}
		if json.Unmarshal(res.Body, &b) != nil || !strings.EqualFold(b.Network, network) {
			continue
		}
		if p, err := netip.ParsePrefix(b.Range); err == nil {
			has = append(has, p)
		} else if a, err := netip.ParseAddr(b.Address); err == nil {
			if b.Bits == 0 {
				b.Bits = 32
			}
			has = append(has, netip.PrefixFrom(a, int(b.Bits)))
		}
	}
	free := func(p netip.Prefix) bool { return !slices.ContainsFunc(has, p.Overlaps) }
	if asked != "" {
		a, err := netip.ParseAddr(asked)
		if err != nil || !a.Is4() || netip.PrefixFrom(a, bits).Masked().Addr() != a {
			return badRequest("Invalid value for field 'address': '%s'. It is not the first address of a /%d.", asked, bits)
		}
		if !free(netip.PrefixFrom(a, bits)) {
			return addressTaken(asked)
		}
		return nil
	}
	for n := uint32(10 << 24); n < 11<<24; n += 1 << (32 - bits) {
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}), bits)
		if free(p) {
			body["address"] = p.Addr().String()
			return nil
		}
	}
	return badRequest("No /%d is free on the network.", bits)
}

// hasExternal says whether an instance in a region has an external address.
func (s *Server) hasExternal(ip, region string) bool {
	for _, res := range s.store.List(func(r *core.Resource) bool {
		return r.Cloud == "gcp" && r.Type == TypeInstance && regionOfZone(r.Location) == region
	}) {
		var body addressed
		_ = json.Unmarshal(res.Body, &body)
		for _, nic := range body.NICs {
			for _, cfg := range nic.AccessConfigs {
				if cfg.NatIP == ip {
					return true
				}
			}
		}
	}
	return false
}

// setComputeLabels is setLabels on an address, which has no patch. It replaces
// them all, with the fingerprint that was read, as an instance's does.
func (s *Server) setComputeLabels(w http.ResponseWriter, r *http.Request, kind *computeKind, scope, name string) string {
	link := s.computeSelfLink(kind, scope, name)
	var req struct {
		LabelFingerprint string         `json:"labelFingerprint"`
		Labels           map[string]any `json:"labels"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, badRequest("%v", err))
		return "compute setLabels: bad body"
	}
	var refused *apiError
	err := s.store.Update(link, func(body map[string]any) error {
		if !sameFingerprint(req.LabelFingerprint, str(body["labelFingerprint"])) {
			refused = preconditionFailed("Supplied fingerprint does not match current label fingerprint.")
			return errors.New("refused")
		}
		if req.Labels == nil {
			req.Labels = map[string]any{}
		}
		body["labels"], body["labelFingerprint"] = req.Labels, labelsFingerprint(link, req.Labels)
		return nil
	})
	if refused == nil && err != nil {
		refused = notFound("The resource '%s' was not found", relativeName(link))
	}
	if refused != nil {
		writeError(w, refused)
		return "compute setLabels: " + refused.Message
	}
	writeJSON(w, http.StatusOK, s.newOperation(scope, "setLabels", link))
	return ""
}

// addressPermission is Google's name for a call about an address: a global one
// has names of its own, and so has making and deleting an internal one ("one
// or more of" compute.addresses.create and .createInternal, says the
// reference, and a role that has only the second is for internal ones).
func (s *Server) addressPermission(r *http.Request, parts []string, permission string) string {
	verb, ok := strings.CutPrefix(permission, "compute.addresses.")
	if parts = versioned(parts); !ok || len(parts) < 5 {
		return permission
	}
	// As serveCompute reads the path and fillAddress the body, or a request
	// would be asked about one thing and do another.
	scope, collection, name := splitComputeScope(parts[4:])
	kind := "addresses"
	if collection == "addresses" && scope == "global" {
		kind = "globalAddresses"
	}
	var body map[string]any
	switch verb {
	case "create":
		_ = json.Unmarshal(peekBody(r), &body)
	case "delete":
		if res, err := s.store.Get(s.computeLink(scope, "addresses", name)); err == nil {
			_ = json.Unmarshal(res.Body, &body)
		}
	}
	if str(body["addressType"]) == "INTERNAL" {
		verb += "Internal"
	}
	return "compute." + kind + "." + verb
}
