package azure

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
)

// VPN gateways and their connections
// (learn.microsoft.com/azure/vpn-gateway/vpn-gateway-about-vpn-gateway-settings
// and virtual-networks-udr-overview, read 2026-12-28). A gateway is in its
// network's GatewaySubnet, and a connection of it is to another gateway
// (Vnet2Vnet) or to a device that a local network gateway describes by its
// address and the ranges behind it (IPsec). Each side makes its own, with the
// same shared key.
//
// Here a connection is up when there is one back with the same key: between two
// gateways of this Nimbus, whichever of the two ways they describe each other.
// To anything else it is made and reads NotConnected, as nobody is there. Once
// up, every subnet has the routes to the other side, but one whose route table
// has turned the gateway's off, and the VirtualNetwork tag means it too.
//
// No packet is encrypted. Not followed: BGP, point-to-site, ExpressRoute, and a
// gateway that is used through a peering (allowGatewayTransit).

const (
	typeVPNGateway   = "Microsoft.Network/virtualNetworkGateways"
	typeLocalGateway = "Microsoft.Network/localNetworkGateways"
	typeConnection   = "Microsoft.Network/connections"
)

func registerVPNHooks(s *Server) {
	s.registerHook(typeVPNGateway, Hook{
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			props := body["properties"].(map[string]any)
			configs := asSlice(props["ipConfigurations"])
			for i, one := range configs {
				c, _ := one.(map[string]any)
				subnet := str(objAt(c, "properties", "subnet")["id"])
				if _, name, _ := strings.Cut(strings.ToLower(subnet), "/subnets/"); name != "gatewaysubnet" {
					return badRequest("The subnet of a virtual network gateway has to be named GatewaySubnet; got %s.", subnet)
				}
				if !s.store.Exists(subnet) {
					return &armError{400, "InvalidResourceReference", fmt.Sprintf("Resource %s referenced by resource %s was not found.", subnet, t.ID)}
				}
				if c["name"] == nil {
					c["name"] = fmt.Sprint("default", i)
				}
				c["id"] = t.ID + "/ipConfigurations/" + str(c["name"])
			}
			if props["bgpSettings"] == nil {
				props["bgpSettings"] = map[string]any{}
			}
			bgp, _ := props["bgpSettings"].(map[string]any)
			setDefault(bgp, "asn", float64(65515)) // every gateway's until it says another
			setDefault(bgp, "peerWeight", float64(0))
			setDefault(props, "enableBgp", false)
			setDefault(props, "activeActive", false)
			setDefault(props, "gatewayType", "Vpn")
			setDefault(props, "vpnType", "RouteBased")
			return nil
		},
		BeforeDelete: func(s *Server, t target) *armError { return s.gatewayInUse(t) },
	})
	s.registerHook(typeLocalGateway, Hook{
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			props := body["properties"].(map[string]any)
			for _, r := range asSlice(objAt(props, "localNetworkAddressSpace")["addressPrefixes"]) {
				if _, err := netip.ParsePrefix(str(r)); err != nil {
					return badRequest("localNetworkAddressSpace has %q, which is not a range.", str(r))
				}
			}
			return nil
		},
		BeforeDelete: func(s *Server, t target) *armError { return s.gatewayInUse(t) },
	})
	s.registerHook(typeConnection, Hook{
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			props := body["properties"].(map[string]any)
			kind := str(props["connectionType"])
			far := map[string]string{"ipsec": "localNetworkGateway2", "vnet2vnet": "virtualNetworkGateway2"}[strings.ToLower(kind)]
			if far == "" {
				return badRequest("connectionType %q is not supported: Nimbus has IPsec and Vnet2Vnet connections.", kind)
			}
			for _, side := range []string{"virtualNetworkGateway1", far} {
				if id := str(objAt(props, side)["id"]); id == "" || !s.store.Exists(id) {
					return &armError{400, "InvalidResourceReference", fmt.Sprintf("Resource %s referenced by resource %s as %s was not found.", id, t.ID, side)}
				}
			}
			setDefault(props, "routingWeight", float64(0))
			setDefault(props, "enableBgp", false)
			setDefault(props, "usePolicyBasedTrafficSelectors", false)
			setDefault(props, "useLocalAzureIpAddress", false)
			setDefault(props, "connectionMode", "Default")
			for _, k := range []string{"ipsecPolicies", "trafficSelectorPolicies", "gatewayCustomBgpIpAddresses"} {
				setDefault(props, k, []any{})
			}
			delete(props, "connectionStatus")
			return nil
		},
	})
}

// gatewayInUse refuses to delete a gateway that a connection names.
func (s *Server) gatewayInUse(t target) *armError {
	for _, c := range s.connections() {
		if c.gateway == refKey(t.ID) || c.far == refKey(t.ID) || c.local == refKey(t.ID) {
			return &armError{400, "InUseGatewayCannotBeDeleted", fmt.Sprintf("Gateway %s cannot be deleted because it is in use by the connection %s.", t.ID, c.id)}
		}
	}
	return nil
}

// takeSharedKey moves a connection's key out of the body. A write that does not
// name it keeps the one it had, and one of nobody's gets one, as Azure does.
func takeSharedKey(body map[string]any, had map[string]string) map[string]string {
	props, _ := body["properties"].(map[string]any)
	key, given := props["sharedKey"].(string)
	delete(props, "sharedKey")
	if !given || key == "" {
		if key = had["sharedKey"]; key == "" {
			key = rand.Text()
		}
	}
	return map[string]string{"sharedKey": key}
}

// sharedKey answers {connection}/sharedkey, which is how both clients read the
// key and change it. handled is false for every other path.
func (s *Server) sharedKey(w http.ResponseWriter, r *http.Request, t target) (note string, handled bool) {
	if !eq(t.Type, typeConnection+"/sharedkey") {
		return "", false
	}
	res, err := s.store.Get(t.ID) // the path reads as a list, whose id is its parent's
	if err != nil || !eq(res.Type, typeConnection) {
		writeError(w, 404, "ResourceNotFound", "The connection %s was not found.", t.ID)
		return "no such connection", true
	}
	key := res.Secrets["sharedKey"]
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		body, err := readBody(r)
		if err != nil || str(body["value"]) == "" {
			writeError(w, 400, "InvalidRequestFormat", "A shared key needs a value.")
			return "no shared key", true
		}
		key = str(body["value"])
		next := *res
		next.Secrets = map[string]string{"sharedKey": key}
		s.store.Put(&next)
		s.settleNetwork(typeConnection)
	default:
		writeError(w, 405, "MethodNotAllowed", "A shared key is read and written.")
		return "", true
	}
	writeJSON(w, 200, map[string]any{"value": key, "id": t.ID + "/sharedkey"})
	return "", true
}

type connection struct {
	id, gateway, far, local, key string
}

func (s *Server) connections() []connection {
	var out []connection
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeConnection) }) {
		var b struct {
			Properties struct {
				One   *ref `json:"virtualNetworkGateway1"`
				Two   *ref `json:"virtualNetworkGateway2"`
				Local *ref `json:"localNetworkGateway2"`
			} `json:"properties"`
		}
		if json.Unmarshal(r.Body, &b) == nil {
			out = append(out, connection{r.ID, b.Properties.One.key(), b.Properties.Two.key(), b.Properties.Local.key(), r.Secrets["sharedKey"]})
		}
	}
	return out
}

// vpnSide is a gateway: its network, and the addresses others know it by.
type vpnSide struct {
	vnet      string
	addresses []string
}

func (s *Server) vpnSideOf(gateway string) vpnSide {
	var b struct {
		Properties struct {
			Configs []nicConfig `json:"ipConfigurations"`
		} `json:"properties"`
	}
	var out vpnSide
	if !s.read(gateway, &b) {
		return out
	}
	for _, c := range b.Properties.Configs {
		out.vnet, _, _ = strings.Cut(c.Properties.Subnet.key(), "/subnets/")
		if a := s.publicAddress(c.Properties.PublicIP.key()); a != "" {
			out.addresses = append(out.addresses, a)
		}
	}
	return out
}

func (s *Server) publicAddress(id string) string {
	var ip struct {
		Properties struct {
			Address string `json:"ipAddress"`
		} `json:"properties"`
	}
	s.read(id, &ip)
	return ip.Properties.Address
}

// localGateway is what a local network gateway says of the other side.
func (s *Server) localGateway(id string) (address string, ranges []string) {
	var b struct {
		Properties struct {
			Address string `json:"gatewayIpAddress"`
			Space   struct {
				Prefixes []string `json:"addressPrefixes"`
			} `json:"localNetworkAddressSpace"`
		} `json:"properties"`
	}
	s.read(id, &b)
	return b.Properties.Address, b.Properties.Space.Prefixes
}

// leadsTo says whether a connection is to a gateway, and the ranges it says are
// there: all of its network for a Vnet2Vnet one.
func (s *Server) leadsTo(c connection, gateway string, side vpnSide) ([]string, bool) {
	if c.far != "" {
		return s.addressSpace(side.vnet), c.far == gateway
	}
	address, ranges := s.localGateway(c.local)
	return ranges, address != "" && slices.Contains(side.addresses, address)
}

// vpnReach is a network at the other end of a connection that is up, and the
// ranges of it that each side has a route to.
type vpnReach struct {
	vnet         string
	there, whose []string // what I reach of it, and what it reaches of mine
}

// overVPN are the networks that one is connected with.
func (s *Server) overVPN(vnet string) []vpnReach {
	all := s.connections()
	if len(all) == 0 {
		return nil
	}
	sides := map[string]vpnSide{}
	for _, c := range all {
		sides[c.gateway] = s.vpnSideOf(c.gateway)
	}
	var out []vpnReach
	for _, c := range all {
		if sides[c.gateway].vnet != vnet {
			continue
		}
		for _, back := range all {
			if back.gateway == c.gateway || back.key != c.key {
				continue
			}
			there, ok := s.leadsTo(c, back.gateway, sides[back.gateway])
			whose, okBack := s.leadsTo(back, c.gateway, sides[c.gateway])
			if ok && okBack {
				out = append(out, vpnReach{sides[back.gateway].vnet, there, whose})
			}
		}
	}
	return out
}

// connectionStatus is put in a connection as it is read.
func (s *Server) connectionStatus(raw []byte) []byte {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return raw
	}
	id := str(body["id"])
	status := "NotConnected"
	all := s.connections()
	at := slices.IndexFunc(all, func(c connection) bool { return eq(c.id, id) })
	if at >= 0 {
		mine := s.vpnSideOf(all[at].gateway)
		for _, back := range all {
			_, ok := s.leadsTo(all[at], back.gateway, s.vpnSideOf(back.gateway))
			_, okBack := s.leadsTo(back, all[at].gateway, mine)
			if ok && okBack && back.key == all[at].key && back.gateway != all[at].gateway {
				status = "Connected"
			}
		}
	}
	props, _ := body["properties"].(map[string]any)
	if props == nil {
		return raw
	}
	props["connectionStatus"] = status
	return mustJSON(body)
}

func withinAny(ranges []string, ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && slices.ContainsFunc(ranges, func(r string) bool {
		p, err := netip.ParsePrefix(r)
		return err == nil && p.Contains(a)
	})
}

// viewed is a resource's body with what is worked out as it is read.
func (s *Server) viewed(res *core.Resource) []byte {
	if eq(res.Type, typeConnection) {
		return s.connectionStatus(res.Body)
	}
	return s.withMessageCounts(res)
}
