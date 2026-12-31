package cloudnet

import (
	"fmt"
	"slices"
	"strings"
)

// Public addresses. An instance that reaches the internet reaches another one at
// that one's public address, from any network, as both are on the internet then.
//
// Nothing has such an address here. What is sent to it goes to the other
// container's address of Docker's instead, which a rule in the sender's own
// namespace changes, and the rules on both sides are asked about the public
// ones: who arrives is somebody with the address they leave by, which may be a
// NAT gateway's and shared. A program that asks who called is told Docker's.
//
// This machine is not on a cloud's internet and reaches nobody so.

// outsider is another running container as one sees it over the internet.
type outsider struct {
	bridge string
	at     string // is reached at, or ""
	as     string // arrives from, or ""
}

// outsiders is who is on the internet, by container.
func (n *Net) outsiders(all []member, wants map[string]Want) map[string]outsider {
	out := map[string]outsider{}
	for _, m := range all {
		w := wants[m.container]
		o := outsider{bridge: address(m.bridge), at: address(w.Public)}
		if w.Open {
			o.as = address(w.LeavesAs)
		}
		if n.cfg.FilterImage != "" && w.Filter && address(w.IP) != "" && o.bridge != "" && o.at+o.as != "" {
			out[m.container] = o
		}
	}
	return out
}

// seenBy is whom one of them reaches at a public address, and who reaches it.
func seenBy(container string, all map[string]outsider) []outsider {
	me, ok := all[container]
	if !ok {
		return nil
	}
	var out []outsider
	for c, o := range all {
		if me.as == "" {
			o.at = ""
		}
		if me.at == "" {
			o.as = ""
		}
		if c != container && o.at+o.as != "" {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b outsider) int { return strings.Compare(a.bridge, b.bridge) })
	return out
}

// publicChain is ours in the nat table. The rest of that table is Docker's,
// which answers names there on some networks.
const publicChain = "NIMBUS-PUBLIC"

func natRules(others []outsider, more ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*nat\n:%s - [0:0]\n", publicChain)
	for _, o := range others {
		if o.at != "" {
			fmt.Fprintf(&b, "-A %s -d %s -j DNAT --to-destination %s\n", publicChain, o.at, o.bridge)
		}
	}
	b.WriteString(strings.Join(more, "") + "COMMIT\n")
	return b.String()
}

// also are the addresses of Docker's that stand for public ones in a rule.
func (r Rule) also(others []outsider, public func(outsider) []string) []Rule {
	if r.Peer == "" {
		return nil
	}
	p, ok := prefix(r.Peer)
	if !ok {
		return nil
	}
	var out []Rule
	for _, o := range others {
		if p.Bits() > 0 && slices.ContainsFunc(public(o), func(a string) bool { x, ok := prefix(a); return ok && p.Contains(x.Addr()) }) {
			r.Peer = o.bridge
			out = append(out, r)
		}
	}
	return out
}
