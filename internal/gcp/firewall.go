package gcp

import (
	"encoding/json"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// What a VPC network gives a running instance: the addresses of the others on
// it, a way out or none (nat.go), and what the firewall rules let through. The
// engine carries it out (internal/engines/cloudnet).
//
// Google's rules (docs.cloud.google.com/firewall/docs/firewalls, read
// 2026-12-28): a rule is of a network and is for the instances that its target
// tags or service accounts name, or for all of them. The lowest priority number
// that matches decides, a deny before an allow of the same number. Under them
// all, everything may leave and nothing may come in. Answers are let through.
//
// Not followed: an instance's second interface, IPv6, and firewall policies. A
// network that was never made is the default one, and has the rules that Google
// makes with that. What is over a peering or a VPN is in peering.go and vpn.go.

type firewallRule struct {
	Network      string   `json:"network"`
	Direction    string   `json:"direction"`
	Priority     int      `json:"priority"`
	Disabled     bool     `json:"disabled"`
	Sources      []string `json:"sourceRanges"`
	Destinations []string `json:"destinationRanges"`
	SourceTags   []string `json:"sourceTags"`
	SourceSAs    []string `json:"sourceServiceAccounts"`
	TargetTags   []string `json:"targetTags"`
	TargetSAs    []string `json:"targetServiceAccounts"`
	Allowed      []match  `json:"allowed"`
	Denied       []match  `json:"denied"`
}

type match struct {
	Proto string   `json:"IPProtocol"`
	Ports []string `json:"ports"`
}

// guest is an instance as a firewall sees it.
type guest struct {
	link, network, ip, region string
	name, zone                string
	public                    string // its external address
	tags, accounts            []string
}

func (s *Server) guestOf(res *core.Resource) guest {
	var body struct {
		NICs []struct {
			Network   string `json:"network"`
			NetworkIP string `json:"networkIP"`
			Access    []struct {
				NatIP string `json:"natIP"`
			} `json:"accessConfigs"`
		} `json:"networkInterfaces"`
		Tags struct {
			Items []string `json:"items"`
		} `json:"tags"`
		Accounts []struct {
			Email string `json:"email"`
		} `json:"serviceAccounts"`
	}
	g := guest{link: res.ID}
	if json.Unmarshal(res.Body, &body) != nil || len(body.NICs) == 0 {
		return g
	}
	g.network, g.ip, g.tags = strings.ToLower(s.linkFor(body.NICs[0].Network)), body.NICs[0].NetworkIP, body.Tags.Items
	g.region, g.zone, g.name = regionOfZone(res.Location), res.Location, res.Name
	if len(body.NICs[0].Access) > 0 {
		g.public = body.NICs[0].Access[0].NatIP
	}
	for _, a := range body.Accounts {
		g.accounts = append(g.accounts, a.Email)
	}
	return g
}

// namesOf is what an instance is called on its network: Google's zonal DNS name,
// and its own alone in its zone, which is the first that a name is looked for in
// (docs.cloud.google.com/compute/docs/internal-dns). The older name without a zone
// is for projects from before 2018, so it is not here.
func (s *Server) namesOf(g, asked guest) []string {
	names := []string{g.name + "." + g.zone + ".c." + s.cfg.ProjectID + ".internal"}
	if g.zone == asked.zone {
		names = append(names, g.name)
	}
	return names
}

func (s *Server) networkOf(link string) cloudnet.Want {
	res, err := s.store.Get(link)
	if err != nil || res.Type != TypeInstance {
		return cloudnet.Want{}
	}
	me := s.guestOf(res)
	w := cloudnet.Want{Open: s.reachesInternet(link), IP: me.ip, Filter: true, Peers: map[string]string{}, Names: map[string][]string{}}
	w.Public, w.LeavesAs = me.public, me.public
	if me.public == "" {
		w.LeavesAs = s.natAddress(link)
	}
	var others, beyond []guest
	for _, r := range s.store.List(func(r *core.Resource) bool { return r.Cloud == "gcp" && r.Type == TypeInstance }) {
		if g := s.guestOf(r); g.network == me.network && g.ip != "" {
			others = append(others, g)
			w.Names[g.ip] = s.namesOf(g, me)
			if g.ip != me.ip {
				w.Peers[g.ip] = g.link
			}
		} else if g.ip != "" {
			beyond = append(beyond, g)
		}
	}
	if len(beyond) > 0 {
		vpns := s.overVPN()
		for _, g := range beyond {
			if _, own := w.Peers[g.ip]; !own && g.ip != me.ip && s.carries(me, g, vpns) {
				w.Peers[g.ip] = g.link
				w.Within = append(w.Within, g.ip+"/32")
			}
		}
	}
	rules := []firewallRule{}
	for _, r := range s.store.List(func(r *core.Resource) bool {
		return r.Cloud == "gcp" && (r.Type == TypeFirewall || r.Type == TypeSubnetwork)
	}) {
		var f firewallRule
		if json.Unmarshal(r.Body, &f) != nil || strings.ToLower(s.linkFor(f.Network)) != me.network {
			continue
		}
		if r.Type == TypeSubnetwork {
			w.Within = append(w.Within, s.rangeOf(r.ID).String())
		} else if !f.Disabled {
			rules = append(rules, f)
		}
	}
	if !s.store.Exists(me.network) || !slices.ContainsFunc(w.Within, func(r string) bool { return !strings.HasSuffix(r, "/32") }) {
		w.Within = append(w.Within, defaultRange.String())
	}
	if !s.store.Exists(me.network) {
		rules = append(rules, defaultRules...)
	}
	slices.SortStableFunc(rules, func(a, b firewallRule) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		return len(b.Denied) - len(a.Denied)
	})
	for _, f := range rules {
		if !f.targets(me) {
			continue
		}
		if f.Direction == "EGRESS" {
			w.Out = append(w.Out, f.lines(orEverywhere(f.Destinations))...)
		} else if len(f.Destinations) == 0 || slices.ContainsFunc(f.Destinations, func(r string) bool { return inRange(r, me.ip) }) {
			w.In = append(w.In, f.lines(f.from(others))...)
		}
	}
	w.Out = append(w.Out, cloudnet.Rule{})
	return w
}

// defaultRules are what Google makes with a project's default network.
var defaultRules = []firewallRule{
	{Priority: 65534, Sources: []string{"10.128.0.0/9"}, Allowed: []match{{Proto: "tcp"}, {Proto: "udp"}, {Proto: "icmp"}}},
	{Priority: 65534, Allowed: []match{{Proto: "tcp", Ports: []string{"22", "3389"}}, {Proto: "icmp"}}},
}

func (f firewallRule) targets(g guest) bool {
	return len(f.TargetTags) == 0 && len(f.TargetSAs) == 0 || haveOne(f.TargetTags, g.tags) || haveOne(f.TargetSAs, g.accounts)
}

func haveOne(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool { return slices.Contains(b, x) })
}

// from is who an ingress rule is about: any of its ranges, tags and accounts.
func (f firewallRule) from(others []guest) []string {
	if len(f.SourceTags) == 0 && len(f.SourceSAs) == 0 {
		return orEverywhere(f.Sources)
	}
	peers := slices.Clone(f.Sources)
	for _, g := range others {
		if haveOne(f.SourceTags, g.tags) || haveOne(f.SourceSAs, g.accounts) {
			peers = append(peers, g.ip)
		}
	}
	slices.Sort(peers)
	return slices.Compact(peers)
}

func orEverywhere(ranges []string) []string {
	if len(ranges) == 0 {
		return []string{""}
	}
	return ranges
}

func inRange(r, ip string) bool {
	p, err := netip.ParsePrefix(r)
	a, aerr := netip.ParseAddr(ip)
	return err == nil && aerr == nil && p.Contains(a) || r == ip
}

// lines are the rule for each of its peers, protocols and ports. A port that
// cannot be read is one the engine cannot either, so that it allows nothing and
// a deny of it denies all.
func (f firewallRule) lines(peers []string) []cloudnet.Rule {
	var out []cloudnet.Rule
	for _, peer := range peers {
		for i, m := range slices.Concat(f.Denied, f.Allowed) {
			r := cloudnet.Rule{Deny: i < len(f.Denied), Peer: peer, Proto: strings.ToLower(m.Proto)}
			if r.Proto == "all" {
				r.Proto = ""
			}
			if len(m.Ports) == 0 {
				out = append(out, r)
			}
			for _, ports := range m.Ports {
				first, last, ranged := strings.Cut(ports, "-")
				from, ferr := strconv.Atoi(strings.TrimSpace(first))
				to, terr := from, ferr
				if ranged {
					to, terr = strconv.Atoi(strings.TrimSpace(last))
				}
				if ferr != nil || terr != nil {
					from, to = -1, -1
				}
				r.Ports = &[2]int{from, to}
				out = append(out, r)
			}
		}
	}
	return out
}
