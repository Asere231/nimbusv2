package azure

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/Asere231/nimbusv2/internal/authz"
	"github.com/Asere231/nimbusv2/internal/azure/abac"
)

// Linked access. A write that puts one resource to use in another needs a permission
// on that one as well: an interface joins a subnet, and whoever may write interfaces
// in one group may not thereby join the subnets of every other. Until 2026-12-29 only
// the resource that was written was asked about.
//
// The names are those of Microsoft's permission reference (role-based-access-control/
// permissions/networking, read 2026-12-29). For a disk there is no join: that a
// machine's write needs disks/write on it is what Azure's refusals name, and no page
// that was found says so. What has no action of its own has to be one that the caller
// may read, which is Nimbus's choice: for a VPN connection Microsoft asks for nothing
// on the gateways (vpn-gateway/roles-permissions, read 2026-12-29), but nobody
// should join what they cannot see.
//
// Asked of what Microsoft.Network and Microsoft.Compute write. A cluster's subnet and
// a storage account's network rules are not asked about. A private endpoint that needs nobody's
// approval asks for the right to approve it (private-link/rbac-permissions, read
// 2026-12-29): it leads past the firewall of what it is for.
var joins = map[string]string{
	"microsoft.network/virtualnetworks":                   "Microsoft.Network/virtualNetworks/peer/action",
	"microsoft.network/virtualnetworks/subnets":           "Microsoft.Network/virtualNetworks/subnets/join/action",
	"microsoft.network/networksecuritygroups":             "Microsoft.Network/networkSecurityGroups/join/action",
	"microsoft.network/publicipaddresses":                 "Microsoft.Network/publicIPAddresses/join/action",
	"microsoft.network/routetables":                       "Microsoft.Network/routeTables/join/action",
	"microsoft.network/natgateways":                       "Microsoft.Network/natGateways/join/action",
	"microsoft.network/networkinterfaces":                 "Microsoft.Network/networkInterfaces/join/action",
	"microsoft.network/applicationsecuritygroups":         "Microsoft.Network/applicationSecurityGroups/joinIpConfiguration/action",
	"microsoft.network/loadbalancers/backendaddresspools": "Microsoft.Network/loadBalancers/backendAddressPools/join/action",
	"microsoft.compute/disks":                             "Microsoft.Compute/disks/write",
}

// linkedRefusal asks for each resource that a write begins to use: what the resource
// names already is not asked about again.
func (s *Server) linkedRefusal(t target, body, existing map[string]any) *armError {
	if lt := strings.ToLower(t.Type); !strings.HasPrefix(lt, "microsoft.network/") && !strings.HasPrefix(lt, "microsoft.compute/") {
		return nil
	}
	if eq(t.Type, "Microsoft.Network/privateEndpoints") {
		if aerr := s.mayApprove(t, body, existing); aerr != nil {
			return aerr
		}
	}
	had := map[string]bool{}
	linkedIDs(existing, "", func(id string) *armError { had[refKey(id)] = true; return nil })
	return linkedIDs(body, "", func(id string) *armError {
		if key := refKey(id); had[key] || key == refKey(t.ID) || strings.HasPrefix(key, refKey(t.ID)+"/") || strings.HasPrefix(refKey(t.ID), key+"/") {
			return nil // or it is a part of what is written, or what that is a part of
		}
		linked, ok := parseTarget(refKey(id))
		if !ok || linked.Kind != "resource" {
			return nil
		}
		lt := strings.ToLower(linked.Type)
		action := joins[lt]
		if action == "" && (strings.HasPrefix(lt, "microsoft.network/") || strings.HasPrefix(lt, "microsoft.compute/")) {
			action = s.canonicalType(linked.Type) + "/read"
		}
		if strings.HasPrefix(action, "Microsoft.Network/applicationSecurityGroups/") && strings.Contains(strings.ToLower(t.Type), "/networksecuritygroups") {
			action = "Microsoft.Network/applicationSecurityGroups/joinNetworkSecurityRule/action"
		}
		return s.mayUse(t, action, id)
	})
}

func (s *Server) mayApprove(t target, body, existing map[string]any) *armError {
	// What was approved is this part of that resource, for this subnet.
	type way struct{ to, subnet, parts string }
	leadsTo := func(b map[string]any) (ways []way) {
		subnet := refKey(str(objAt(b, "properties", "subnet")["id"]))
		for _, raw := range asSlice(objAt(b, "properties")["privateLinkServiceConnections"]) {
			c, _ := raw.(map[string]any)
			to := objAt(c, "properties")
			if id := str(to["privateLinkServiceId"]); id != "" {
				ways = append(ways, way{id, subnet, strings.ToLower(fmt.Sprint(to["groupIds"]))})
			}
		}
		return ways
	}
	had := map[way]bool{}
	for _, w := range leadsTo(existing) {
		w.to = refKey(w.to)
		had[w] = true
	}
	for _, w := range leadsTo(body) {
		id := w.to
		w.to = refKey(id)
		to, ok := parseTarget(w.to)
		if !ok || to.Kind != "resource" || had[w] {
			continue
		}
		if aerr := s.mayUse(t, s.canonicalType(to.Type)+"/privateEndpointConnectionsApproval/action", id); aerr != nil {
			return aerr
		}
	}
	return nil
}

// linkedIDs calls found with every id that a body names, but for those in lists that
// say who uses the resource. A machine's list of interfaces is not one of these.
func linkedIDs(v any, under string, found func(id string) *armError) *armError {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			lk := strings.ToLower(k)
			if lk == "id" && str(x) != "" { // however it is spelt: some of what reads it does not mind
				if aerr := found(str(x)); aerr != nil {
					return aerr
				}
			}
			if lk == "networkinterfaces" && under != "networkprofile" || lk == "subnets" && under != "properties" {
				continue
			}
			if aerr := linkedIDs(x, lk, found); aerr != nil {
				return aerr
			}
		}
	case []any:
		for _, x := range v {
			// Of a group, a table or a gateway they are bare references to its users.
			if m, ok := x.(map[string]any); ok && under == "subnets" && len(m) == 1 && m["id"] != nil {
				continue
			}
			if aerr := linkedIDs(x, under, found); aerr != nil {
				return aerr
			}
		}
	}
	return nil
}

// mayUse asks whether the caller of a write has an action on another resource. A deny
// assignment is asked about for everybody, as it is of the resource that is written.
func (s *Server) mayUse(t target, action, id string) *armError {
	if action == "" {
		return nil
	}
	p := s.resolvePrincipal(&http.Request{Header: http.Header{"Authorization": {t.caller}}})
	scope := strings.TrimRight(id, "/")
	if d := s.denialOf(s.identities(p), t.stack, action, scope, strings.HasSuffix(action, "/delete")); d != nil && !strings.HasSuffix(action, "/read") {
		return &armError{http.StatusForbidden, "DenyAssignmentAuthorizationFailed", fmt.Sprintf(
			"The client '%s' may not perform action '%s' on the linked scope '%s', because of the deny assignment '%s' of deployment stack '%s'.", p.ID, action, scope, d.name, d.stack)}
	}
	if !s.cfg.EnforceIAM || p.Unrestricted {
		return nil
	}
	d := authz.Evaluate(authz.Request{Principal: p, Action: action, Resource: scope}, withFacts(s.rulesFor(p.ID), abac.Facts{}))
	if d.Allowed {
		return nil
	}
	return &armError{http.StatusForbidden, "LinkedAuthorizationFailed", fmt.Sprintf(
		"The client '%s' with object id '%s' has permission to perform action '%s/write' on scope '%s'; however, it does not have permission to perform action '%s' on the linked scope(s) '%s' or the linked scope(s) are invalid. %s",
		p.Name, p.ID, t.Type, t.ID, action, scope, d.Reason)}
}
