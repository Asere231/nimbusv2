package gcp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
)

// HA VPN between two networks of this Nimbus (docs.cloud.google.com/
// network-connectivity/docs/vpn, and the vpnGateways, vpnTunnels and routers
// references, read 2026-12-28). It takes a gateway in each network; a tunnel
// from each to the other, on interfaces that name each other, with one shared
// secret; and a BGP session over it, which is an interface and a peer on the
// Cloud Router of each side that agree on addresses and AS numbers. Then each
// router tells the other of its subnets: those of its own region, or of them all
// where its network routes globally.
//
// No packet is encrypted: what is decided is who reaches whom. A tunnel to
// anything that is not a gateway of this Nimbus is made and stays down, as
// there is nobody at its other end. Classic VPN is refused: Google calls it
// deprecated for dynamic routing, and its static form needs forwarding rules.

var vpnKinds = []computeKind{
	{collection: "vpnGateways", regional: true, resourceType: TypeVPNGateway, kind: "compute#vpnGateway",
		fill: func(s *Server, scope string, body map[string]any) {
			body["region"] = s.base() + "/compute/v1/projects/" + s.cfg.ProjectID + "/" + scope
			body["stackType"] = orDefault(body["stackType"], "IPV4_ONLY")
			body["gatewayIpVersion"] = orDefault(body["gatewayIpVersion"], "IPV4")
			body["labelFingerprint"] = labelsFingerprint(str(body["selfLink"]), mapOf(body["labels"]))
			link := str(body["selfLink"])
			body["vpnInterfaces"] = []any{
				map[string]any{"id": 0, "ipAddress": externalIPFor(link + "/0")},
				map[string]any{"id": 1, "ipAddress": externalIPFor(link + "/1")},
			}
		},
		parent: func(s *Server, body map[string]any) string { return s.linkFor(str(body["network"])) }},
	{collection: "externalVpnGateways", resourceType: TypeVPNPeer, kind: "compute#externalVpnGateway",
		fill: func(s *Server, _ string, body map[string]any) {
			body["labelFingerprint"] = labelsFingerprint(str(body["selfLink"]), mapOf(body["labels"]))
		}},
	{collection: "vpnTunnels", regional: true, resourceType: TypeVPNTunnel, kind: "compute#vpnTunnel", secret: "sharedSecret",
		fill: func(s *Server, scope string, body map[string]any) {
			body["region"] = s.base() + "/compute/v1/projects/" + s.cfg.ProjectID + "/" + scope
			for _, k := range []string{"vpnGateway", "peerGcpGateway", "peerExternalGateway", "router"} {
				if ref := str(body[k]); ref != "" {
					body[k] = s.linkFor(ref)
				}
			}
			sum := sha256.Sum256([]byte("nimbus/vpn/" + str(body["selfLink"]) + "/" + str(body["sharedSecret"])))
			body["sharedSecretHash"] = base64.RawURLEncoding.EncodeToString(sum[:21])
			body["vpnGatewayInterface"] = orDefault(body["vpnGatewayInterface"], 0)
			body["ikeVersion"] = orDefault(body["ikeVersion"], 2)
			body["labelFingerprint"] = labelsFingerprint(str(body["selfLink"]), mapOf(body["labels"]))
			for _, k := range []string{"localTrafficSelector", "remoteTrafficSelector"} {
				body[k] = orDefault(body[k], []any{"0.0.0.0/0"})
			}
			if to := s.vpnAddress(str(body["peerGcpGateway"]), asInt(body["vpnGatewayInterface"])); to != "" {
				body["peerIp"] = to
			}
		},
		parent: func(s *Server, body map[string]any) string { return str(body["vpnGateway"]) }},
}

func (s *Server) vpnAddress(gateway string, at int) string {
	if res, err := s.store.Get(gateway); gateway == "" || err != nil || res.Type != TypeVPNGateway || at < 0 || at > 1 {
		return ""
	}
	return externalIPFor(gateway + "/" + string(rune('0'+at)))
}

type tunnel struct {
	Link    string `json:"selfLink"`
	Gateway string `json:"vpnGateway"`
	At      int    `json:"vpnGatewayInterface"`
	Peer    string `json:"peerGcpGateway"`
	Router  string `json:"router"`
	secret  string
}

// checkTunnel refuses a tunnel that names what is not there.
func (s *Server) checkTunnel(scope string, body map[string]any) *apiError {
	if str(body["targetVpnGateway"]) != "" {
		return badRequest("Nimbus does not support Classic VPN (targetVpnGateway); use an HA VPN gateway (vpnGateway).")
	}
	for _, f := range []struct{ field, kind string }{{"vpnGateway", TypeVPNGateway}, {"router", TypeRouter}, {"peerGcpGateway", TypeVPNGateway}, {"peerExternalGateway", TypeVPNPeer}} {
		ref := str(body[f.field])
		if ref == "" {
			if f.field == "vpnGateway" || f.field == "router" {
				return badRequest("Required field '%s' not specified", f.field)
			}
			continue
		}
		res, err := s.store.Get(s.linkFor(ref))
		if err != nil || res.Type != f.kind {
			return badRequest("Invalid value for field '%s': '%s'. The referenced resource does not exist.", f.field, ref)
		}
		if f.kind != TypeVPNPeer && "regions/"+res.Location != scope {
			return badRequest("Invalid value for field '%s': '%s'. It is in another region than the tunnel.", f.field, ref)
		}
	}
	if str(body["sharedSecret"]) == "" {
		return badRequest("Required field 'sharedSecret' not specified")
	}
	if (str(body["peerGcpGateway"]) == "") == (str(body["peerExternalGateway"]) == "") {
		return badRequest("A tunnel of an HA VPN gateway has either a peerGcpGateway or a peerExternalGateway.")
	}
	if at := asInt(orDefault(body["vpnGatewayInterface"], 0)); at != 0 && at != 1 {
		return badRequest("Invalid value for field 'vpnGatewayInterface': an HA VPN gateway has the interfaces 0 and 1.")
	}
	return nil
}

func (s *Server) tunnels() []tunnel {
	var out []tunnel
	for _, r := range s.store.List(func(r *core.Resource) bool { return r.Type == TypeVPNTunnel }) {
		t := tunnel{secret: r.Secrets["sharedSecret"]}
		if json.Unmarshal(r.Body, &t) == nil {
			out = append(out, t)
		}
	}
	return out
}

// farEnd is the tunnel that comes back from the other gateway, on the interface
// of the same number, as Google has them face each other.
func farEnd(t tunnel, all []tunnel) *tunnel {
	for i, o := range all {
		if o.Gateway == t.Peer && o.Peer == t.Gateway && o.At == t.At && o.Link != t.Link && t.Peer != "" {
			return &all[i]
		}
	}
	return nil
}

func (s *Server) viewTunnel(link string, body map[string]any) {
	all := s.tunnels()
	status, says := "NO_INCOMING_PACKETS", "Nobody is at the other end: the peer is not a gateway of this Nimbus."
	if at := slices.IndexFunc(all, func(t tunnel) bool { return t.Link == link }); at >= 0 && all[at].Peer != "" {
		switch far := farEnd(all[at], all); {
		case far == nil:
			status, says = "FIRST_HANDSHAKE", "The peer gateway has no tunnel back yet."
		case far.secret != all[at].secret:
			status, says = "AUTHORIZATION_ERROR", "The two sides have different shared secrets."
		default:
			status, says = "ESTABLISHED", "Tunnel is up and running."
		}
	}
	body["status"], body["detailedStatus"] = status, says
}

type cloudRouter struct {
	Network string `json:"network"`
	Region  string `json:"-"`
	BGP     struct {
		ASN    int64    `json:"asn"`
		Mode   string   `json:"advertiseMode"`
		Groups []string `json:"advertisedGroups"`
		Ranges []struct {
			Range string `json:"range"`
		} `json:"advertisedIpRanges"`
	} `json:"bgp"`
	Interfaces []struct {
		Name   string `json:"name"`
		Range  string `json:"ipRange"`
		Tunnel string `json:"linkedVpnTunnel"`
	} `json:"interfaces"`
	Peers []struct {
		Interface string `json:"interfaceName"`
		Address   string `json:"ipAddress"`
		PeerIP    string `json:"peerIpAddress"`
		PeerASN   int64  `json:"peerAsn"`
		Enable    string `json:"enable"`
	} `json:"bgpPeers"`
}

func (s *Server) router(link string) *cloudRouter {
	res, err := s.store.Get(link)
	if err != nil || res.Type != TypeRouter {
		return nil
	}
	c := cloudRouter{Region: res.Location}
	if json.Unmarshal(res.Body, &c) != nil {
		return nil
	}
	c.Network = strings.ToLower(s.linkFor(c.Network))
	return &c
}

// session is what a router has over a tunnel: its own address, and the one and
// the AS number it expects of the other.
func (c *cloudRouter) session(s *Server, tunnel string) (own, peer string, asn int64) {
	for _, i := range c.Interfaces {
		if !strings.EqualFold(s.linkFor(i.Tunnel), tunnel) {
			continue
		}
		for _, p := range c.Peers {
			if p.Interface == i.Name && p.Enable != "FALSE" {
				own, _, _ = strings.Cut(i.Range, "/")
				if p.Address != "" {
					own = p.Address
				}
				return own, p.PeerIP, p.PeerASN
			}
		}
	}
	return "", "", 0
}

// overVPN are the pairs of routers with a session between them, both ways.
func (s *Server) overVPN() [][2]*cloudRouter {
	var out [][2]*cloudRouter
	all := s.tunnels()
	for _, t := range all {
		far := farEnd(t, all)
		if far == nil || far.secret != t.secret {
			continue
		}
		a, b := s.router(t.Router), s.router(far.Router)
		if a == nil || b == nil {
			continue
		}
		mine, wants, asn := a.session(s, t.Link)
		theirs, back, backASN := b.session(s, far.Link)
		if mine != "" && mine == back && theirs == wants && theirs != "" && asn == b.BGP.ASN && backASN == a.BGP.ASN {
			out = append(out, [2]*cloudRouter{a, b})
		}
	}
	return out
}

// tells says whether a router tells its peers of an instance's address, and
// hears tells whether what it learns is of use there: in its own region, or in
// all of them where the network's dynamic routing is global.
func (s *Server) tells(c *cloudRouter, g guest) bool {
	if c.BGP.Mode == "CUSTOM" && !slices.Contains(c.BGP.Groups, "ALL_SUBNETS") {
		return slices.ContainsFunc(c.BGP.Ranges, func(r struct {
			Range string `json:"range"`
		}) bool {
			return inRange(r.Range, g.ip)
		})
	}
	return s.hears(c, g)
}

func (s *Server) hears(c *cloudRouter, g guest) bool {
	if c.Region == g.region {
		return true
	}
	res, err := s.store.Get(c.Network)
	if err != nil {
		return false
	}
	var n struct {
		Routing struct {
			Mode string `json:"routingMode"`
		} `json:"routingConfig"`
	}
	return json.Unmarshal(res.Body, &n) == nil && n.Routing.Mode == "GLOBAL"
}

// carries says whether two instances of different networks reach each other,
// over a peering or a VPN.
func (s *Server) carries(a, b guest, vpns [][2]*cloudRouter) bool {
	if _, err := netip.ParseAddr(b.ip); err != nil {
		return false
	}
	if s.peered(a.network, b.network) {
		return true
	}
	way := func(from, to guest) bool {
		return slices.ContainsFunc(vpns, func(v [2]*cloudRouter) bool {
			return v[0].Network == from.network && v[1].Network == to.network && s.hears(v[0], from) && s.tells(v[1], to)
		})
	}
	return way(a, b) && way(b, a)
}

func isVPN(collection string) bool {
	return slices.ContainsFunc(vpnKinds, func(k computeKind) bool { return k.collection == collection })
}
