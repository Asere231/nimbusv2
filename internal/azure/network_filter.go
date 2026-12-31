package azure

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// What a virtual network gives a running virtual machine: the addresses of the
// others in it and in the networks it is peered with, a way out or none, and
// what its network security groups let through. The engine carries it out
// (internal/engines/cloudnet).
//
// Microsoft's rules, from the pages under learn.microsoft.com/azure/
// virtual-network read 2026-12-28:
//
//   - A security group is of a subnet, of a network interface, or both, and with
//     two of them both have to allow. The lowest number that matches decides,
//     and connections are remembered. Six default rules come last: the network
//     itself may, anything may go out, and nothing else may come in.
//   - "Standard" public addresses, the only ones left, are closed until a group
//     opens them. So a machine without any group is reached from its network
//     and from nowhere else.
//   - A route of the subnet's table wins over the network's own when it is as
//     specific. "None" drops. An appliance or a gateway would pass it on, and
//     there is neither here, so nothing arrives.
//   - The way out is a NAT gateway, a public address, a load balancer's outbound
//     rule, or the default one that a subnet has unless it says it is private
//     (defaultOutboundAccess false).
//   - A public address is reached over the internet, and whoever comes from
//     there has the address they leave by.
//   - What a VPN connects is in vpn.go.
//   - A peering carries once both networks have one, and never further than that.
//
// Not followed: IPv6, any interface but the first, a rule about a service tag of
// Azure's own (this Nimbus stands for those, and is always reachable), and
// Azure Firewall. A new subnet of an API version after 2026-03-31 is private by
// default there; here one that does not say so is not.

type ref struct {
	ID string `json:"id"`
}

func (r *ref) key() string {
	if r == nil {
		return ""
	}
	return refKey(r.ID)
}

// refKey is an id as the store finds it. Compared as they were written, one with
// a slash at its end was another resource to a check and the same to a read.
func refKey(id string) string { return strings.ToLower(strings.TrimRight(id, "/")) }

// namedSince is when an interface got its machine or its label, so that a machine
// which comes to a network later, or renames itself, takes nobody's name there.
const namedSince = "nimbusNamedSince"

type nicBody struct {
	Since      time.Time `json:"nimbusNamedSince"`
	Properties struct {
		SecurityGroup *ref        `json:"networkSecurityGroup"`
		Configs       []nicConfig `json:"ipConfigurations"`
		DNS           struct {
			Label string `json:"internalDnsNameLabel"`
		} `json:"dnsSettings"`
	} `json:"properties"`
}

type nicConfig struct {
	Name       string `json:"name"`
	Properties struct {
		Address  string `json:"privateIPAddress"`
		Version  string `json:"privateIPAddressVersion"`
		Primary  bool   `json:"primary"`
		Subnet   *ref   `json:"subnet"`
		PublicIP *ref   `json:"publicIPAddress"`
		Groups   []ref  `json:"applicationSecurityGroups"`
		Pools    []ref  `json:"loadBalancerBackendAddressPools"`
	} `json:"properties"`
}

type subnetBody struct {
	Properties struct {
		Prefix          string   `json:"addressPrefix"`
		Prefixes        []string `json:"addressPrefixes"`
		SecurityGroup   *ref     `json:"networkSecurityGroup"`
		RouteTable      *ref     `json:"routeTable"`
		NatGateway      *ref     `json:"natGateway"`
		DefaultOutbound *bool    `json:"defaultOutboundAccess"`
	} `json:"properties"`
}

// four says whether a configuration is one with an IPv4 address. What says
// neither version is refused when it is written, and is neither here.
func (c nicConfig) four() bool { return c.Properties.Version == "" || eq(c.Properties.Version, "IPv4") }

func (b subnetBody) ranges() []string {
	if b.Properties.Prefix != "" {
		return append([]string{b.Properties.Prefix}, b.Properties.Prefixes...)
	}
	return b.Properties.Prefixes
}

// guest is a virtual machine as its network sees it.
type guest struct {
	id, ip, subnet, vnet, securityGroup string
	groups, pools                       []string
	public                              bool
	address                             string // its public one
	names                               []string
	since                               time.Time
}

func (s *Server) read(id string, into any) bool {
	res, err := s.store.Get(id)
	return id != "" && err == nil && json.Unmarshal(res.Body, into) == nil
}

// guestOf is a machine with an address in a subnet that is there.
func (s *Server) guestOf(res *core.Resource) (guest, bool) {
	var vm struct {
		Properties struct {
			OS struct {
				ComputerName string `json:"computerName"`
			} `json:"osProfile"`
			Network struct {
				NICs []struct {
					ID         string `json:"id"`
					Properties struct {
						Primary bool `json:"primary"`
					} `json:"properties"`
				} `json:"networkInterfaces"`
			} `json:"networkProfile"`
		} `json:"properties"`
	}
	g := guest{id: res.ID}
	if json.Unmarshal(res.Body, &vm) != nil || len(vm.Properties.Network.NICs) == 0 {
		return g, false
	}
	first := vm.Properties.Network.NICs[0]
	for _, n := range vm.Properties.Network.NICs {
		if n.Properties.Primary {
			first = n
			break
		}
	}
	var nic nicBody
	if !s.read(first.ID, &nic) {
		return g, false
	}
	four := slices.DeleteFunc(nic.Properties.Configs, func(c nicConfig) bool { return !c.four() })
	if len(four) == 0 {
		return g, false
	}
	c := four[0]
	for _, x := range four {
		if x.Properties.Primary {
			c = x
			break
		}
	}
	g.ip, g.subnet, g.securityGroup = c.Properties.Address, c.Properties.Subnet.key(), nic.Properties.SecurityGroup.key()
	g.public = c.Properties.PublicIP.key() != ""
	if g.public {
		g.address = s.publicAddress(c.Properties.PublicIP.key())
	}
	for _, r := range c.Properties.Groups {
		g.groups = append(g.groups, r.key())
	}
	for _, r := range c.Properties.Pools {
		g.pools = append(g.pools, r.key())
	}
	g.vnet, _, _ = strings.Cut(g.subnet, "/subnets/")
	g.since = nic.Since
	for _, name := range []string{vm.Properties.OS.ComputerName, nic.Properties.DNS.Label} {
		if name = strings.ToLower(name); oneLabel.MatchString(name) {
			g.names = append(g.names, name)
		}
	}
	return g, g.ip != "" && s.store.Exists(g.subnet)
}

// called is what a machine says it is called, since when.
type called struct {
	ip    string
	names []string
	since time.Time
}

// oneLabel is a name without a dot. With one it could be anybody's, on the internet too.
var oneLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// internalDomain ends the names that Azure gives in a network, as an interface
// reports it (internalDomainNameSuffix). There too it is some letters of its own for
// each network, before a name that resolves nowhere outside.
func internalDomain(vnet string) string {
	sum := sha256.Sum256([]byte(refKey(vnet)))
	return strings.ToLower(base32.StdEncoding.EncodeToString(sum[:])[:26]) + ".bx.internal.cloudapp.net"
}

func (s *Server) networkOf(id string) cloudnet.Want {
	res, err := s.store.Get(id)
	if err != nil {
		return cloudnet.Want{}
	}
	me, ok := s.guestOf(res)
	if !ok {
		// One without an interface is as Docker made it. One whose interface
		// or subnet is not there is on no network: what cannot be worked out
		// is closed.
		return cloudnet.Want{Open: len(nicsOf(res.Body)) == 0, Filter: len(nicsOf(res.Body)) > 0}
	}
	var sn subnetBody
	s.read(me.subnet, &sn)
	routes := s.routesOf(sn.Properties.RouteTable.key())
	w := cloudnet.Want{IP: me.ip, Filter: true, Peers: map[string]string{}, Names: map[string][]string{}, Open: s.goesOutside(me, sn, routes)}
	if w.Open {
		w.LeavesAs = s.leavesAs(me, sn)
		w.Public = me.address // which is of no use without a way back
	}

	// A network with name servers of its own asks those, and not Azure's.
	var network struct {
		Properties struct {
			DHCP struct {
				Servers []string `json:"dnsServers"`
			} `json:"dhcpOptions"`
		} `json:"properties"`
	}
	s.read(me.vnet, &network)
	named := len(network.Properties.DHCP.Servers) == 0

	near := map[string]bool{me.vnet: true}
	own := s.addressSpace(me.vnet)
	w.Within = own
	for _, other := range s.peeredWith(me.vnet) {
		near[other] = true
		w.Within = append(w.Within, s.addressSpace(other)...)
	}
	// Over a VPN the gateway's routes are the subnet's, unless its route table
	// has turned them off, and the range is of what the connection says is there.
	vpn := map[string]vpnReach{}
	if s.gatewayRoutes(sn.Properties.RouteTable.key()) {
		for _, v := range s.overVPN(me.vnet) {
			if withinAny(v.whose, me.ip) && !near[v.vnet] {
				vpn[v.vnet] = v
				w.Within = append(w.Within, v.there...)
			}
		}
	}
	members := map[string][]string{}
	var calls []called
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeVirtualMachine) }) {
		g, ok := s.guestOf(r)
		if v, over := vpn[g.vnet]; ok && over && withinAny(v.there, g.ip) && s.gatewayRoutes(s.routeTableOf(g.subnet)) {
			if _, twice := w.Peers[g.ip]; !twice && g.ip != me.ip && routes.carries(g.ip, w.Within) {
				w.Peers[g.ip] = g.id
			}
			continue
		}
		if !ok || !near[g.vnet] {
			continue
		}
		for _, a := range g.groups {
			members[a] = append(members[a], g.ip)
		}
		if g.vnet == me.vnet && named {
			calls = append(calls, called{g.ip, g.names, g.since})
		}
		if _, twice := w.Peers[g.ip]; !twice && g.ip != me.ip && routes.carries(g.ip, w.Within) {
			w.Peers[g.ip] = g.id
		}
	}

	// Of two with one name the one that had it first has it, so that nobody takes another's.
	slices.SortStableFunc(calls, func(a, b called) int { return a.since.Compare(b.since) })
	taken := map[string]bool{}
	for _, c := range calls {
		for _, name := range c.names {
			if !taken[name] {
				taken[name] = true
				w.Names[c.ip] = append(w.Names[c.ip], name+"."+internalDomain(me.vnet), name)
			}
		}
	}

	view := groupView{me: me, near: w.Within, members: members}
	switch subnets, mine := sn.Properties.SecurityGroup.key(), me.securityGroup; {
	case subnets != "" && mine != "":
		w.In, w.Out = view.lists(s.rulesOf(subnets))
		w.AlsoIn, w.AlsoOut = view.lists(s.rulesOf(mine))
	case subnets != "" || mine != "":
		w.In, w.Out = view.lists(s.rulesOf(subnets + mine))
	default:
		for _, r := range w.Within {
			w.In = append(w.In, cloudnet.Rule{Peer: r})
		}
		w.Out = []cloudnet.Rule{{}}
	}
	return w
}

// gatewayRoutes says whether a subnet with this route table has the routes of its
// network's gateway.
func (s *Server) gatewayRoutes(table string) bool {
	var b struct {
		Properties struct {
			Off bool `json:"disableBgpRoutePropagation"`
		} `json:"properties"`
	}
	return !s.read(table, &b) || !b.Properties.Off
}

func (s *Server) routeTableOf(subnet string) string {
	var sn subnetBody
	s.read(subnet, &sn)
	return sn.Properties.RouteTable.key()
}

// leavesAs is the address that others on the internet see: the machine's own, its
// NAT gateway's, or one of Azure's that nobody knows, which is one for a subnet.
func (s *Server) leavesAs(me guest, sn subnetBody) string {
	var gw struct {
		Properties struct {
			Addresses []ref `json:"publicIpAddresses"`
		} `json:"properties"`
	}
	if s.read(sn.Properties.NatGateway.key(), &gw) && len(gw.Properties.Addresses) > 0 {
		return s.publicAddress(gw.Properties.Addresses[0].key())
	}
	if me.address != "" {
		return me.address
	}
	return publicIPFor(me.subnet)
}

// goesOutside says whether a machine reaches the internet.
func (s *Server) goesOutside(me guest, sn subnetBody, routes routeList) bool {
	// Two addresses, as a table may name the two halves of the internet.
	for _, there := range []string{"1.1.1.1", "200.1.1.1"} {
		if hop := routes.hop(there, nil); hop != "" && !eq(hop, "Internet") {
			return false
		}
	}
	if d := sn.Properties.DefaultOutbound; me.public || d == nil || *d {
		return true
	}
	var gw struct {
		Properties struct {
			Addresses []ref `json:"publicIpAddresses"`
			Prefixes  []ref `json:"publicIpPrefixes"`
		} `json:"properties"`
	}
	if s.read(sn.Properties.NatGateway.key(), &gw) && len(gw.Properties.Addresses)+len(gw.Properties.Prefixes) > 0 {
		return true
	}
	return slices.ContainsFunc(me.pools, s.poolGoesOutside)
}

// poolGoesOutside says whether an outbound rule of a load balancer is for the
// machines of a backend pool.
func (s *Server) poolGoesOutside(pool string) bool {
	id, _, _ := strings.Cut(pool, "/backendaddresspools/")
	var lb struct {
		Properties struct {
			Outbound []struct {
				Properties struct {
					Pool *ref `json:"backendAddressPool"`
				} `json:"properties"`
			} `json:"outboundRules"`
		} `json:"properties"`
	}
	if !s.read(id, &lb) {
		return false
	}
	for _, r := range lb.Properties.Outbound {
		if r.Properties.Pool.key() == pool {
			return true
		}
	}
	return false
}

type route struct {
	to  netip.Prefix
	hop string
}

type routeList []route

func (s *Server) routesOf(table string) routeList {
	var body struct {
		Properties struct {
			Routes []struct {
				Properties struct {
					To  string `json:"addressPrefix"`
					Hop string `json:"nextHopType"`
				} `json:"properties"`
			} `json:"routes"`
		} `json:"properties"`
	}
	s.read(table, &body)
	var out routeList
	for _, r := range body.Properties.Routes {
		if p, err := netip.ParsePrefix(r.Properties.To); err == nil {
			out = append(out, route{p.Masked(), r.Properties.Hop})
		}
	}
	return out
}

// hop is where the table sends an address, or "" where the most specific of the
// network's own ranges wins.
func (l routeList) hop(ip string, own []string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	bits, hop := 0, ""
	for _, r := range own {
		if p, err := netip.ParsePrefix(r); err == nil && p.Contains(a) {
			bits = max(bits, p.Bits())
		}
	}
	for _, r := range l {
		if r.to.Contains(a) && r.to.Bits() >= bits {
			bits, hop = r.to.Bits(), r.hop
		}
	}
	return hop
}

// carries says whether what is sent to another machine gets there.
func (l routeList) carries(ip string, own []string) bool {
	hop := l.hop(ip, own)
	return hop == "" || eq(hop, "VnetLocal")
}

func (s *Server) addressSpace(vnet string) []string {
	var body struct {
		Properties struct {
			Space struct {
				Prefixes []string `json:"addressPrefixes"`
			} `json:"addressSpace"`
		} `json:"properties"`
	}
	s.read(vnet, &body)
	return slices.Clone(body.Properties.Space.Prefixes)
}

// peeredWith are the networks that this one has a peering with and that have one
// back. Either side can say that the other may not in
// (allowVirtualNetworkAccess), and then nothing is carried: an answer could not
// be either.
func (s *Server) peeredWith(vnet string) []string {
	to := func(from string) []string {
		var out []string
		for _, r := range s.store.Children(from) {
			var p peeringBody
			if eq(r.Type, typePeering) && json.Unmarshal(r.Body, &p) == nil && (p.Properties.Access == nil || *p.Properties.Access) {
				out = append(out, p.Properties.Remote.key())
			}
		}
		return out
	}
	var out []string
	for _, other := range to(vnet) {
		if other != vnet && slices.Contains(to(other), vnet) && !slices.Contains(out, other) {
			out = append(out, other)
		}
	}
	return out
}

// securityRule is a rule of a network security group.
type securityRule struct {
	Name       string `json:"name"`
	Properties struct {
		Protocol     string   `json:"protocol"`
		Access       string   `json:"access"`
		Direction    string   `json:"direction"`
		Priority     int      `json:"priority"`
		Source       string   `json:"sourceAddressPrefix"`
		Sources      []string `json:"sourceAddressPrefixes"`
		SourceGroups []ref    `json:"sourceApplicationSecurityGroups"`
		SourcePort   string   `json:"sourcePortRange"`
		SourcePorts  []string `json:"sourcePortRanges"`
		To           string   `json:"destinationAddressPrefix"`
		Tos          []string `json:"destinationAddressPrefixes"`
		ToGroups     []ref    `json:"destinationApplicationSecurityGroups"`
		Port         string   `json:"destinationPortRange"`
		Ports        []string `json:"destinationPortRanges"`
	} `json:"properties"`
}

// defaultSecurityRules are the six that every group has, as Azure lists them.
func defaultSecurityRules(group string) []any {
	var out []any
	for _, r := range []struct {
		name, from, to, access, direction, says string
		priority                                int
	}{
		{"AllowVnetInBound", "VirtualNetwork", "VirtualNetwork", "Allow", "Inbound", "Allow inbound traffic from all VMs in VNET", 65000},
		{"AllowAzureLoadBalancerInBound", "AzureLoadBalancer", "*", "Allow", "Inbound", "Allow inbound traffic from azure load balancer", 65001},
		{"DenyAllInBound", "*", "*", "Deny", "Inbound", "Deny all inbound traffic", 65500},
		{"AllowVnetOutBound", "VirtualNetwork", "VirtualNetwork", "Allow", "Outbound", "Allow outbound traffic from all VMs to all VMs in VNET", 65000},
		{"AllowInternetOutBound", "*", "Internet", "Allow", "Outbound", "Allow outbound traffic from all VMs to Internet", 65001},
		{"DenyAllOutBound", "*", "*", "Deny", "Outbound", "Deny all outbound traffic", 65500},
	} {
		id := group + "/defaultSecurityRules/" + r.name
		out = append(out, map[string]any{"id": id, "name": r.name, "etag": etagFor(id), "type": typeNSG + "/defaultSecurityRules",
			"properties": map[string]any{"provisioningState": "Succeeded", "description": r.says, "protocol": "*",
				"sourcePortRange": "*", "destinationPortRange": "*", "sourceAddressPrefix": r.from, "destinationAddressPrefix": r.to,
				"access": r.access, "priority": float64(r.priority), "direction": r.direction}})
	}
	return out
}

// rulesOf are a group's rules in the order they count, the defaults last. A
// group that is not there, or cannot be read, has none, which lets nothing
// through.
func (s *Server) rulesOf(group string) []securityRule {
	var body struct {
		Properties struct {
			Rules []securityRule `json:"securityRules"`
		} `json:"properties"`
	}
	if !s.read(group, &body) {
		return nil
	}
	var last []securityRule
	raw, _ := json.Marshal(defaultSecurityRules(group))
	_ = json.Unmarshal(raw, &last)
	all := append(body.Properties.Rules, last...)
	slices.SortStableFunc(all, func(a, b securityRule) int { return a.Properties.Priority - b.Properties.Priority })
	return all
}

// groupView is what a rule's words mean to one machine.
type groupView struct {
	me      guest
	near    []string            // the ranges of its network and of the peered ones
	members map[string][]string // the addresses of an application security group
}

func (v groupView) lists(rules []securityRule) (in, out []cloudnet.Rule) {
	in, out = []cloudnet.Rule{}, []cloudnet.Rule{}
	for _, r := range rules {
		p := r.Properties
		from := v.addresses(p.Source, p.Sources, p.SourceGroups)
		to := v.addresses(p.To, p.Tos, p.ToGroups)
		if !readableAddresses(p.Source, p.Sources) || !readableAddresses(p.To, p.Tos) {
			if from, to = []string{""}, []string{""}; eq(p.Access, "Allow") {
				continue // one that cannot be read allows nothing, and a deny of it all
			}
		}
		if eq(p.Direction, "Inbound") && v.isMe(to) {
			in = append(in, r.lines(from)...)
		} else if eq(p.Direction, "Outbound") && v.isMe(from) {
			out = append(out, r.lines(to)...)
		}
	}
	return in, out
}

// addresses are the ranges that a rule names, "" for everywhere.
func (v groupView) addresses(one string, more []string, groups []ref) []string {
	var out []string
	for _, a := range append([]string{one}, more...) {
		switch strings.ToLower(a) {
		case "":
		case "*", "any", "0.0.0.0/0":
			return []string{""}
		case "virtualnetwork":
			out = append(out, v.near...)
		case "internet":
			out = append(out, outsideOf(v.near)...)
		case "azureloadbalancer":
			out = append(out, "168.63.129.16")
		default:
			if a[0] >= '0' && a[0] <= '9' || strings.Contains(a, ":") {
				out = append(out, a) // and not a service tag
			}
		}
	}
	for _, g := range groups {
		out = append(out, v.members[g.key()]...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

var serviceTag = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(\.[A-Za-z0-9]+)*$`)

// readableAddresses says whether each is an address, a range or shaped like a
// service tag. A deny of anything else would have denied nothing.
func readableAddresses(one string, more []string) bool {
	return !slices.ContainsFunc(append([]string{one}, more...), func(a string) bool {
		if a == "" || a == "*" || serviceTag.MatchString(a) {
			return false
		}
		p, perr := netip.ParsePrefix(a)
		ip, aerr := netip.ParseAddr(a)
		return perr != nil && aerr != nil || p.Addr().Is4In6() || ip.Is4In6()
	})
}

func (v groupView) isMe(ranges []string) bool {
	me, err := netip.ParseAddr(v.me.ip)
	return err == nil && slices.ContainsFunc(ranges, func(r string) bool {
		if r == "" || r == v.me.ip {
			return true
		}
		p, err := netip.ParsePrefix(r)
		return err == nil && p.Contains(me)
	})
}

// lines are a rule for each of its addresses, protocols and ports. A port that
// cannot be read is one the engine cannot either, so that it allows nothing and
// a deny of it denies all.
func (r securityRule) lines(peers []string) []cloudnet.Rule {
	p := r.Properties
	from, to := portRanges(p.SourcePort, p.SourcePorts), portRanges(p.Port, p.Ports)
	protocols := []string{strings.ToLower(p.Protocol)}
	if protocols[0] == "*" || protocols[0] == "any" || protocols[0] == "" {
		protocols = []string{""}
		if from[0] != nil || to[0] != nil {
			protocols = []string{"tcp", "udp"} // the ones with ports
		}
	}
	var out []cloudnet.Rule
	for _, peer := range peers {
		for _, proto := range protocols {
			for _, f := range from {
				for _, t := range to {
					out = append(out, cloudnet.Rule{Deny: !eq(p.Access, "Allow"), Peer: peer, Proto: proto, From: f, Ports: t})
				}
			}
		}
	}
	return out
}

// portRanges are the ports of a rule, one nil for all of them. A rule that says
// none has one that cannot be read.
func portRanges(one string, more []string) []*[2]int {
	var out []*[2]int
	for _, s := range append([]string{one}, more...) {
		if s == "*" {
			return []*[2]int{nil}
		}
		if s == "" {
			continue
		}
		first, last, ranged := strings.Cut(s, "-")
		if !ranged {
			last = first
		}
		a, aerr := strconv.Atoi(strings.TrimSpace(first))
		b, berr := strconv.Atoi(strings.TrimSpace(last))
		if aerr != nil || berr != nil {
			a, b = -1, -1
		}
		out = append(out, &[2]int{a, b})
	}
	if out == nil {
		return []*[2]int{{-1, -1}}
	}
	return out
}

// outsideOf is every address but those of the ranges, as ranges.
func outsideOf(ranges []string) []string {
	left := []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}
	for _, r := range ranges {
		gone, err := netip.ParsePrefix(r)
		if err != nil || !gone.Addr().Is4() {
			continue
		}
		var next []netip.Prefix
		for _, p := range left {
			next = append(next, without(p, gone.Masked())...)
		}
		left = next
	}
	var out []string
	for _, p := range left {
		out = append(out, p.String())
	}
	return out
}

func without(p, gone netip.Prefix) []netip.Prefix {
	if !p.Overlaps(gone) {
		return []netip.Prefix{p}
	}
	if gone.Bits() <= p.Bits() {
		return nil
	}
	low := netip.PrefixFrom(p.Addr(), p.Bits()+1)
	four := p.Addr().As4()
	four[p.Bits()/8] |= 0x80 >> (p.Bits() % 8)
	high := netip.PrefixFrom(netip.AddrFrom4(four), p.Bits()+1)
	return append(without(low, gone), without(high, gone)...)
}

// settleWait is how long an answer is held for the machines it changes.
const settleWait = 5 * time.Second

// settleNetwork brings a change in a network to the machines that run, and waits
// for that a while, so that Terraform's next step finds it done.
func (s *Server) settleNetwork(typ string) {
	s.settleDoors(typ)
	if typ = strings.ToLower(typ); !strings.HasPrefix(typ, "microsoft.network/") && !strings.HasPrefix(typ, "microsoft.compute/") &&
		!eq(typ, typeResourceGroup) || s.net.Stale() == 0 {
		return
	}
	done := make(chan struct{})
	s.provisions.Add(1)
	go func() {
		defer s.provisions.Done()
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), vmStartTimeout)
		defer cancel()
		s.net.Settle(ctx)
	}()
	select {
	case <-done:
	case <-time.After(settleWait):
	}
}
