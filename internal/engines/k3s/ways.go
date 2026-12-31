package k3s

import (
	"context"
	"fmt"
	"log"
	"strings"
)

// Whether a node's pods reach the internet.
//
// A private node on EKS or GKE has no public address, and reaches the internet
// only through a NAT. Here every node is a container that Docker lets out, so a
// node without a way out drops what its pods send there, in its own packet
// filter, as it does for the metadata address (routes.go).
//
// Only what pods send: the node itself goes on pulling images, k3s's own among
// them. On GKE a private node gets Docker Hub's popular images from Google's
// mirror; on EKS it does not, and one with no way to the control plane does not
// even join. A pod on the host's network counts as the node.
//
// This machine, the cluster and the name server stay reachable, so names resolve
// and connections get no answer, as they do there.

const wayChain = "NIMBUS-OUTSIDE"

const (
	wayOpen   = "open"
	wayClosed = "closed"
)

// podResolver is where k3s's CoreDNS asks for other names when the container's
// own resolver is Docker's, which a pod cannot reach.
const podResolver = "8.8.8.8/32"

const closePodsWay = `IP=$(awk '$2=="host.docker.internal" && $1!~/:/{print $1;exit}' /etc/hosts)
NET=$(ip route show dev eth0 scope link | awk '{print $1;exit}')
[ -n "$IP" ] && [ -n "$NET" ] || { echo "no address for host.docker.internal, or no network"; exit 1; }
iptables -w -t mangle -N ` + wayChain + ` 2>/dev/null
iptables -w -t mangle -C FORWARD -i cni0 -o eth0 -j ` + wayChain + ` 2>/dev/null || iptables -w -t mangle -I FORWARD 1 -i cni0 -o eth0 -j ` + wayChain + ` || exit 1
iptables-restore -w --noflush <<END
*mangle
-F ` + wayChain + `
-A ` + wayChain + ` -d $IP/32 -j RETURN
-A ` + wayChain + ` -d $NET -j RETURN
-A ` + wayChain + ` -d ` + podResolver + ` -p udp --dport 53 -j RETURN
-A ` + wayChain + ` -d ` + podResolver + ` -p tcp --dport 53 -j RETURN
-A ` + wayChain + ` -j DROP
COMMIT
END
`

const openPodsWay = `iptables -w -t mangle -F ` + wayChain + ` 2>/dev/null; true`

func (e *Engine) wayWanted(id, node string) string {
	if e.cfg.NoWayOut(id, node) {
		return wayClosed
	}
	return wayOpen
}

// noteWay records how a node is. "" is not known: one that another process left.
func (e *Engine) noteWay(node, way string) {
	e.routesMu.Lock()
	defer e.routesMu.Unlock()
	if e.ways == nil {
		e.ways = map[string]string{}
	}
	e.ways[node] = way
}

func (e *Engine) wayOf(node string) string {
	e.routesMu.Lock()
	defer e.routesMu.Unlock()
	return e.ways[node]
}

// StaleWays says how many nodes are not as the cloud says now. A cluster whose
// nodes are changing is not asked: it puts them right when it is done.
func (e *Engine) StaleWays() int {
	n := 0
	for _, cl := range e.clusters.all() {
		if e.cfg.NoWayOut == nil {
			return 0
		}
		for _, node := range e.NodeContainers(cl.ResourceID) {
			if e.wayOf(node) != e.wayWanted(cl.ResourceID, node) {
				n++
			}
		}
	}
	return n
}

// SettleWays puts right what StaleWays counts.
func (e *Engine) SettleWays(ctx context.Context) {
	for _, cl := range e.clusters.all() {
		e.settleWays(ctx, cl.ResourceID, e.NodeContainers(cl.ResourceID))
	}
}

// settleWays is one at a time, and asks what is wanted when its turn comes. A
// node that cannot be changed is said in the log and goes on as it is.
func (e *Engine) settleWays(ctx context.Context, id string, nodes []string) {
	if e.cfg.NoWayOut == nil {
		return
	}
	e.waysMu.Lock()
	defer e.waysMu.Unlock()
	for _, node := range nodes {
		way := e.wayWanted(id, node)
		if way == e.wayOf(node) {
			continue
		}
		script := openPodsWay
		if way == wayClosed {
			script = closePodsWay
		}
		if out, err := e.docker.Exec(ctx, node, "sh", "-c", script); err != nil {
			if ctx.Err() == nil && e.Get(id) != nil {
				log.Printf("nimbus: node %s: the way out of its pods could not be changed: %v", node, fmt.Errorf("%w %s", err, strings.TrimSpace(string(out))))
			}
			continue
		}
		e.noteWay(node, way)
	}
}
