package azure

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// The firewalls of storage accounts and key vaults: networkAcls, and
// publicNetworkAccess.
//
// Microsoft's pages (storage/common/storage-network-security and key-vault/general/
// network-security, read 2026-12-29): with defaultAction Deny only what a rule names
// comes in. A rule is a range of public addresses, or a subnet, which is known by a
// service endpoint that the subnet has. publicNetworkAccess Disabled leaves the
// private endpoints alone, and those are asked no rule at all.
//
// Who calls is known of the instances of all three clouds, by their doors
// (cloudnet/doors.go). It is not of a pod, of another container, or of this computer:
// those come from 127.0.0.1 or from Docker, and are let in, as Terraform on this
// computer makes the containers of an account that denies everybody. Whoever comes to
// another address of this computer's may be anybody, and only a rule lets them in. Started with
// --internet-address they have that address, and the rules decide for them too.
//
// Not followed: resourceAccessRules and the trusted services (bypass), as no service
// of Azure's calls here; network security perimeters; and an address rule that the
// caller's own region would make useless.

// from is who calls, as far as that is known.
type from struct {
	addr   netip.Addr
	subnet string // of Azure's
	known  bool
}

func (s *Server) callerFrom(remote string, who cloudnet.Caller) from {
	f := from{}
	f.addr, _ = callerAddr(remote)
	f.known = who.ID != "" || who.Afar || f.addr.IsValid() && !f.addr.IsLoopback() && !f.addr.IsPrivate() && !f.addr.IsLinkLocalUnicast()
	if who.Cloud == "azure" {
		if res, err := s.store.Get(who.ID); err == nil {
			if g, ok := s.guestOf(res); ok {
				f.subnet = g.subnet
			}
		}
	}
	return f
}

// closedTo says whether a resource's firewall keeps somebody out. group is what a
// private endpoint calls the part that is asked for: blob, vault.
func (s *Server) closedTo(res *core.Resource, group, endpoint string, f from) bool {
	if res == nil || !f.known {
		return false
	}
	props := resourceProps(res)
	acls := objAt(props, "networkAcls")
	disabled := eq(str(props["publicNetworkAccess"]), "Disabled")
	if !disabled && !eq(str(acls["defaultAction"]), "Deny") || s.byPrivateEndpoint(res.ID, group, f.subnet) {
		return false
	}
	if disabled {
		return true
	}
	for _, raw := range asSlice(acls["ipRules"]) {
		if rule, _ := raw.(map[string]any); rule != nil && withinAny([]string{asRange(str(rule["value"]))}, f.addr.String()) {
			return false
		}
	}
	return !slices.ContainsFunc(asSlice(acls["virtualNetworkRules"]), func(raw any) bool {
		rule, _ := raw.(map[string]any)
		return f.subnet != "" && refKey(str(rule["id"])) == f.subnet && s.hasServiceEndpoint(f.subnet, endpoint)
	})
}

// asRange is a rule's address, which may be one or a range.
func asRange(s string) string {
	if a, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(a, a.BitLen()).String()
	}
	return s
}

func (s *Server) hasServiceEndpoint(subnet, service string) bool {
	var b struct {
		Properties struct {
			Endpoints []struct {
				Service string `json:"service"`
			} `json:"serviceEndpoints"`
		} `json:"properties"`
	}
	s.read(subnet, &b)
	for _, e := range b.Properties.Endpoints {
		if eq(e.Service, service) || eq(e.Service, service+".Global") {
			return true
		}
	}
	return false
}

// byPrivateEndpoint says whether a subnet's network, or one it is peered with, has a
// private endpoint to a part of a resource. On Azure a private DNS zone has to say so
// as well; the names lead to Nimbus here whoever asks.
func (s *Server) byPrivateEndpoint(id, group, subnet string) bool {
	vnet, _, ok := strings.Cut(subnet, "/subnets/")
	if !ok {
		return false
	}
	near := append(s.peeredWith(vnet), vnet)
	for _, res := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, "Microsoft.Network/privateEndpoints") }) {
		props := resourceProps(res)
		at, _, _ := strings.Cut(refKey(str(objAt(props, "subnet")["id"])), "/subnets/")
		if !slices.Contains(near, at) {
			continue
		}
		// A manual one waits for the owner of what it leads to, who has no way to
		// approve it here.
		for _, raw := range asSlice(props["privateLinkServiceConnections"]) {
			c, _ := raw.(map[string]any)
			to := objAt(c, "properties")
			if refKey(str(to["privateLinkServiceId"])) != refKey(id) {
				continue
			}
			if slices.ContainsFunc(asSlice(to["groupIds"]), func(g any) bool { return eq(str(g), group) }) {
				return true
			}
		}
	}
	return false
}

// storageClosedTo is the storage accounts' firewall, over REST and for a mount.
func (s *Server) storageClosedTo(account, service, remote string, who cloudnet.Caller) bool {
	f := s.callerFrom(remote, who)
	if !f.known {
		return false
	}
	res, err := s.store.Get(s.storageAccountID(account))
	return err == nil && s.closedTo(res, service, "Microsoft.Storage", f)
}

// connClosed is storageClosedTo for a connection that is no request.
func (s *Server) connClosed(c net.Conn, account string) bool {
	who, _ := cloudnet.CallerOf(c)
	account = account[strings.LastIndex(account, `\`)+1:] // a mount may say AZURE\account
	return s.storageClosedTo(account, "file", c.RemoteAddr().String(), who)
}

// vaultClosedTo is the key vaults' firewall: the address that it keeps out, or "".
func (s *Server) vaultClosedTo(r *http.Request, vault string) string {
	who, _ := cloudnet.CallerIn(r.Context())
	f := s.callerFrom(r.RemoteAddr, who)
	if !s.closedTo(s.vaultResource(vault), "vault", "Microsoft.KeyVault", f) {
		return ""
	}
	return f.addr.String()
}

// asksWhoCalls says whether anything here lets in some callers and not others, which
// is when instances get doors.
func (s *Server) asksWhoCalls() bool {
	return len(s.store.List(func(r *core.Resource) bool {
		if r.Cloud != "azure" || !asksWho(r.Type) {
			return false
		}
		if eq(r.Type, typeStorageAccount) || eq(r.Type, typeKeyVault) {
			props := resourceProps(r)
			return eq(str(props["publicNetworkAccess"]), "Disabled") || eq(str(objAt(props, "networkAcls")["defaultAction"]), "Deny")
		}
		body := string(r.Body)
		for _, rule := range []string{`"publicNetworkAccess":"Disabled"`, `"ipSecurityRestrictions":[{`, `"scmIpSecurityRestrictions":[{`, `"inboundIpRules":[{`, `"ipRules":[{`} {
			if strings.Contains(body, rule) {
				return true
			}
		}
		return false
	})) > 0
}

// asksWho are the types with a list of who may call.
func asksWho(typ string) bool {
	typ = strings.ToLower(typ)
	for _, of := range []string{"microsoft.storage/storageaccounts", "microsoft.keyvault/vaults", "microsoft.web/sites", "microsoft.app/containerapps",
		"microsoft.eventgrid/", "microsoft.servicebus/", "microsoft.eventhub/", "microsoft.relay/"} {
		if strings.HasPrefix(typ, of) {
			return true
		}
	}
	return false
}

// settleDoors tells the instances of every cloud that a list of who may call came or
// went, and waits for that a while.
func (s *Server) settleDoors(typ string) {
	if s.cfg.Doors == nil || !asksWho(typ) && !eq(typ, typeResourceGroup) {
		return
	}
	done := make(chan struct{})
	s.provisions.Add(1)
	go func() {
		defer s.provisions.Done()
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), vmStartTimeout)
		defer cancel()
		s.cfg.Doors.Changed(ctx)
	}()
	select {
	case <-done:
	case <-time.After(settleWait):
	}
}
