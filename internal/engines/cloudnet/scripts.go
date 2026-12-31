package cloudnet

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// The two scripts, and what tells one state of a container from another. What
// goes into a script is an address, a range or a number that has been parsed
// here, never text from a client, and nothing is taken from a file: the scripts
// see the instance's own /etc/hosts, and a root who writes 0.0.0.0/1 in it would
// have been given a route to half the internet.

// DockersRoute matches the default route with metric 0 in /proc/net/route: the
// destination, the gateway, the flags, two counts and the metric. That it is
// gone is what a boot script waits for.
const DockersRoute = "\t00000000\t[0-9A-F]*\t0003\t[0-9]*\t[0-9]*\t0\t"

// Docker's own default route has metric 0, which nothing can stand in front of,
// so it moves to 100 whatever is asked for.
const findGateway = `gw=$(ip route | awk '/^default via/ {print $3; exit}')
[ -n "$gw" ] || exit 0
`

const closeWay = `ip route replace unreachable default metric 50 || exit 1
`

const moveWay = `if ip route | grep '^default via' | grep -qv metric; then
  ip route replace default via "$gw" metric 100 && ip route del default via "$gw" metric 0 || exit 1
fi
`

const openWay = `if ip route | grep -q '^unreachable default'; then
  ip route del unreachable default metric 50 || exit 1
fi
`

// forgetOthers takes away the routes of those who are gone: every one but the
// defaults, the bridge's own and those that $keep names.
const forgetOthers = `ip route | grep -v -e '^default' -e '^unreachable default' -e 'scope link' | while read -r a b rest; do
  to=$a; [ "$a" = unreachable ] && to=$b
  case " $keep " in *" $to "*) ;; *) ip route del $a $b $rest;; esac
done
`

type peer struct{ ip, bridge string }

// peersOf are the others that run now, by their addresses.
func (n *Net) peersOf(w Want) []peer {
	n.mu.Lock()
	defer n.mu.Unlock()
	at := map[string]string{}
	for _, m := range n.members {
		if at[m.id] == "" {
			at[m.id] = address(m.bridge)
		}
	}
	var out []peer
	for ip, id := range w.Peers {
		if a := address(ip); a != "" && at[id] != "" && a != address(w.IP) {
			out = append(out, peer{a, at[id]})
		}
	}
	slices.SortFunc(out, func(a, b peer) int { return strings.Compare(a.ip, b.ip) })
	return out
}

type way struct{ to, bridge string } // bridge is "" where nothing leads to it

// waysOf are the ranges that another container leads to. Everything is two halves,
// as a default route is what says whether there is a way to the internet.
func (n *Net) waysOf(w Want) []way {
	n.mu.Lock()
	defer n.mu.Unlock()
	at := map[string]string{}
	for _, m := range n.members {
		at[m.id] = address(m.bridge)
	}
	var out []way
	for to, id := range w.Via {
		p, err := netip.ParsePrefix(to)
		if err != nil || !p.Addr().Is4() {
			continue
		}
		all := []string{p.Masked().String()}
		if p.Bits() == 0 {
			all = []string{"0.0.0.0/1", "128.0.0.0/1"}
		}
		for _, r := range all {
			out = append(out, way{r, at[id]})
		}
	}
	slices.SortFunc(out, func(a, b way) int { return strings.Compare(a.to, b.to) })
	return out
}

func address(s string) string {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return ""
	}
	return a.String()
}

func ranges(in []string) []string {
	var out []string
	for _, s := range in {
		if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is4() {
			out = append(out, p.Masked().String())
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (n *Net) routesKey(w Want) string {
	if w.Open && address(w.IP) == "" {
		return dockersOwn
	}
	return fmt.Sprint(w.Open, address(w.IP), n.peersOf(w), ranges(w.Within), n.waysOf(w))
}

func (n *Net) routeScript(w Want, open []string) string {
	var b strings.Builder
	b.WriteString(findGateway)
	if !w.Open {
		b.WriteString(closeWay)
	}
	for _, a := range open {
		fmt.Fprintf(&b, "[ %s = \"$gw\" ] || ip route replace %s via \"$gw\"\n", a, a)
	}
	if ip := address(w.IP); ip != "" {
		// Docker's own address is never a /32, so this is one from before.
		fmt.Fprintf(&b, "for a in $(ip addr show dev eth0 | awk '/inet .*\\/32 / {print $2}'); do [ $a = %s/32 ] || ip addr del $a dev eth0; done\n", ip)
		keep := slices.Clone(open)
		fmt.Fprintf(&b, "ip addr show dev eth0 | grep -q ' %s/32 ' || ip addr add %s/32 dev eth0 || exit 1\n", ip, ip)
		for _, p := range n.peersOf(w) {
			fmt.Fprintf(&b, "ip route replace %s via %s src %s\n", p.ip, p.bridge, ip)
			keep = append(keep, p.ip)
		}
		// Behind the bridge's own route, which may be the same range.
		for _, r := range ranges(w.Within) {
			fmt.Fprintf(&b, "ip route replace unreachable %s metric 200\n", r)
			keep = append(keep, r)
		}
		// Behind the bridge's own as well, or nobody at all would be reached.
		for _, x := range n.waysOf(w) {
			if x.bridge == "" {
				fmt.Fprintf(&b, "ip route replace unreachable %s metric 150\n", x.to)
			} else {
				fmt.Fprintf(&b, "ip route replace %s via %s src %s metric 150\n", x.to, x.bridge, ip)
			}
			keep = append(keep, strings.TrimSuffix(x.to, "/32"))
		}
		fmt.Fprintf(&b, "keep='%s'\n%s", strings.Join(keep, " "), forgetOthers)
	}
	if w.alone {
		fmt.Fprintf(&b, "for a in $(ip addr show dev eth0 | awk '/inet .*\\/32 / {print $2}'); do ip addr del $a dev eth0; done\nkeep='%s'\n%s", strings.Join(open, " "), forgetOthers)
	}
	b.WriteString(moveWay)
	if w.Open {
		b.WriteString(openWay)
	}
	return b.String()
}

func (n *Net) filterKey(w Want, outside []outsider) string {
	if !w.Filter || n.cfg.FilterImage == "" {
		return dockersOwn
	}
	return filterRules(w, nil, outside) + natRules(outside) + fmt.Sprint(w.doors)
}

func filterScript(w Want, open []string, outside []outsider) string {
	// Not with the others flushed: see publicChain. A container that was never
	// given one needs none, on a kernel that may have no nat table at all.
	nat := "iptables -w -t nat -F " + publicChain + " 2>/dev/null\n"
	if len(outside)+len(w.doors) > 0 {
		nat = "iptables-restore -w --noflush <<'END' || exit 1\n" + natRules(outside, doorRules(w.doors, open)) + "END\n" +
			"iptables -w -t nat -C OUTPUT -j " + publicChain + " 2>/dev/null || iptables -w -t nat -A OUTPUT -j " + publicChain + " || exit 1\n"
	}
	return findGateway + nat + "sed \"s/" + bridgeHost + "/$gw/\" <<'END' | iptables-restore -w\n" + filterRules(w, open, outside) + "END\n"
}

// bridgeHost stands for this machine as the container sees it: Docker brings what
// comes to a published port from there.
const bridgeHost = "BRIDGE-HOST"

// filterRules is the whole table, put in place in one step. The instance has no
// NET_ADMIN, so there are no rules but these.
func filterRules(w Want, open []string, outside []outsider) string {
	var b strings.Builder
	policy := "ACCEPT"
	if w.Filter {
		policy = "DROP"
	}
	fmt.Fprintf(&b, "*filter\n:INPUT %s [0:0]\n:FORWARD %s [0:0]\n:OUTPUT %s [0:0]\n", policy, policy, policy)
	if w.Filter {
		b.WriteString(":EDGE-INPUT - [0:0]\n:EDGE-OUTPUT - [0:0]\n:ALSO-INPUT - [0:0]\n:ALSO-OUTPUT - [0:0]\n")
		const answers = "-m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT\n"
		b.WriteString("-A INPUT -i lo -j ACCEPT\n-A OUTPUT -o lo -j ACCEPT\n")
		b.WriteString(closedDoors(w, open))
		for _, a := range open {
			fmt.Fprintf(&b, "-A INPUT -s %s %s-A OUTPUT -d %s -j ACCEPT\n", a, answers, a)
		}
		for _, port := range w.Published {
			fmt.Fprintf(&b, "-A INPUT -s %s -p tcp --dport %d -j ACCEPT\n-A OUTPUT -d %s -p tcp --sport %d %s", bridgeHost, port, bridgeHost, port, answers)
		}
		for _, d := range []struct {
			chain, end        string
			edge, also, rules []Rule
			public            func(outsider) []string
		}{
			{"INPUT", "-s", w.EdgeIn, w.AlsoIn, w.In, func(o outsider) []string { return []string{o.as} }},
			{"OUTPUT", "-d", w.EdgeOut, w.AlsoOut, w.Out, func(o outsider) []string { return []string{o.at} }},
		} {
			write := func(chain, allow string, rules []Rule, public func(outsider) []string) {
				for _, r := range rules {
					b.WriteString(r.line(chain, d.end, allow))
					for _, x := range r.also(outside, public) {
						b.WriteString(x.line(chain, d.end, allow))
					}
				}
			}
			either := func(o outsider) []string { return []string{o.at, o.as} }
			ask := func(first string, rules []Rule, public func(outsider) []string) {
				if rules == nil {
					return
				}
				fmt.Fprintf(&b, "-A %s -j %s-%s\n", d.chain, first, d.chain)
				write(first+"-"+d.chain, "RETURN", rules, public)
				fmt.Fprintf(&b, "-A %s-%s -j DROP\n", first, d.chain)
			}
			ask("EDGE", d.edge, either) // an answer too
			fmt.Fprintf(&b, "-A %s %s", d.chain, answers)
			ask("ALSO", d.also, d.public)
			write(d.chain, "ACCEPT", d.rules, d.public)
		}
	}
	b.WriteString("COMMIT\n")
	return b.String()
}

// line is the rule for iptables, or nothing for one that no IPv4 packet matches
// or that cannot be read. One that denies and cannot be read denies everything.
func (r Rule) line(chain, end, allow string) string {
	var b strings.Builder
	b.WriteString("-A " + chain)
	then := allow
	if r.Deny {
		then = "DROP"
	}
	unreadable := func() string {
		if r.Deny {
			return "-A " + chain + " -j DROP\n"
		}
		return ""
	}
	if r.Peer != "" {
		p, ok := prefix(r.Peer)
		if !ok {
			return unreadable()
		}
		if !p.Addr().Is4() {
			return ""
		}
		b.WriteString(" " + end + " " + p.Masked().String())
	}
	proto := r.Proto
	if number := map[string]string{"6": "tcp", "17": "udp", "1": "icmp", "132": "sctp"}[proto]; number != "" {
		proto = number
	}
	switch proto {
	case "":
	case "tcp", "udp", "sctp", "icmp":
		b.WriteString(" -p " + proto)
	case "58", "icmpv6":
		return ""
	case "esp", "ah", "ipip":
		b.WriteString(" -p " + map[string]string{"esp": "50", "ah": "51", "ipip": "94"}[proto])
	default:
		if v, err := strconv.Atoi(proto); err != nil || v < 0 || v > 255 {
			return unreadable()
		}
		b.WriteString(" -p " + proto)
	}
	for _, side := range []struct {
		option string
		ports  *[2]int
	}{{"--sport", r.From}, {"--dport", r.Ports}} {
		if side.ports == nil || proto != "tcp" && proto != "udp" && proto != "sctp" {
			continue
		}
		from, to := side.ports[0], side.ports[1]
		if from < 0 || to > 65535 || from > to {
			return unreadable()
		}
		fmt.Fprintf(&b, " %s %d:%d", side.option, from, to)
	}
	if r.ICMP != nil && proto == "icmp" && r.ICMP[0] >= 0 {
		if r.ICMP[0] > 255 || r.ICMP[1] > 255 {
			return unreadable()
		}
		fmt.Fprintf(&b, " --icmp-type %d", r.ICMP[0])
		if r.ICMP[1] >= 0 {
			fmt.Fprintf(&b, "/%d", r.ICMP[1])
		}
	}
	return b.String() + " -j " + then + "\n"
}

// prefix reads a range, or one address as a range.
func prefix(s string) (netip.Prefix, bool) {
	if a, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	p, err := netip.ParsePrefix(s)
	return p, err == nil
}
