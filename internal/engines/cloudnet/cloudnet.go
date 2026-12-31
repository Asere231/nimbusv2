// Package cloudnet gives containers the network that a cloud says they have:
// the private addresses they reach each other at, whether they reach the
// internet, and what a security group or a firewall lets through.
//
// Docker's own network has none of that. Every container is on one bridge, may
// go anywhere, and has an address that no cloud ever told a client. What is
// needed is done inside each container's network namespace instead: a container
// that lives for half a second joins it with NET_ADMIN, which the instance does
// not have and so cannot undo. No Docker network is made for it, so two VPCs may
// have the same range, and a range may be the one this machine is on.
//
// Measured 2026-12-27 on Docker Desktop: about half a second for a change, and
// an open connection to Nimbus undisturbed.
//
// What stays reachable whatever a configuration says is this Nimbus -- the
// metadata service and every API are at the host's address -- and the name
// servers, which on GCE are the metadata server's own. So names resolve and
// connections are refused, as they do and are there.
package cloudnet

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// Want is what a cloud says of one of its containers now.
type Want struct {
	Open bool // it may reach the internet

	// IP is its private address. Without one it is on no network of the
	// cloud's: nobody reaches it, and only Open counts.
	IP    string
	Peers map[string]string // private address -> resource id, of who else is there
	// Public is the address it is reached at from the internet, and LeavesAs the
	// one it is seen by there: its own or a NAT's. Either may be "".
	Public, LeavesAs string
	// Names are what the addresses of its network are called, its own as well.
	Names  map[string][]string
	Within []string // the network's ranges: an address in them that nobody has goes nowhere

	// Via are ranges outside of the network that another container leads to, a VPN
	// gateway's, by its resource id: "" for one that nothing leads to now.
	Via map[string]string

	// Filter says that only what the rules allow gets in and out. An answer
	// to what was allowed always does.
	Filter  bool
	In, Out []Rule
	// AlsoIn and AlsoOut are a second list that has to let a new connection
	// through as well: of Azure's two network security groups, the other one.
	AlsoIn, AlsoOut []Rule
	// EdgeIn and EdgeOut come first and do not remember connections, so an
	// answer has to be allowed as well: a network ACL's.
	EdgeIn, EdgeOut []Rule
	// Published are the container's ports that Docker publishes to this
	// machine, where Nimbus itself asks for them whatever the rules say.
	Published []int

	alone bool        // cut off, as its rules could not be put in place
	doors map[int]int // see doors.go
	first int         // of all doors
	here  []string    // this computer's own addresses
}

// Rule allows or denies. The first that matches counts, and what none matches
// is dropped.
type Rule struct {
	Deny  bool
	Peer  string // a range or an address; "" is everywhere
	Proto string // "tcp", a number, or "" for all
	// Ports, both ends included, for a protocol that has them.
	Ports *[2]int
	// From are the ports it comes from, likewise.
	From *[2]int
	// ICMP is the type, and the code or -1.
	ICMP *[2]int
}

type Config struct {
	NamePrefix  string
	Want        func(resourceID string) Want
	FilterImage string // has iptables; empty for a cloud without rules
	Cloud       string // whose instances they are, for whoever is called
	Doors       *Doors // or nil: nobody asks who calls
}

type Net struct {
	cfg Config

	mu      sync.Mutex
	docker  docker.Client
	members map[string]*member // by container
	waiting bool               // for another try: see again
	// reachable is what staysReachable found, and when.
	reachable   []string
	reachableAt time.Time

	// settling is held by one Settle at a time, so that of two changes the
	// later one stands: each reads what is wanted once it has it.
	settling sync.Mutex
	naming   sync.Mutex // likewise, by settleNames
}

// member is one running container. The keys are what was last put in place.
type member struct {
	id, container, bridge string
	routes, filter        string
	names                 string // the lines of its hosts file
	failed, namesFailed   time.Time
}

const (
	dockersOwn = ""        // as Docker makes one: a way out, and nobody filtered
	unknown    = "unknown" // adopted from the last process
)

// RouteImage has an ip command, which debian and ubuntu do not. It is what an
// instance of no known image runs, so most machines have it.
const RouteImage = "alpine:3.20"

func New(cfg Config, d docker.Client) *Net {
	n := &Net{cfg: cfg, docker: d, members: map[string]*member{}}
	cfg.Doors.serve(n)
	return n
}

func (n *Net) SetDocker(d docker.Client) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.docker = d
}

func (n *Net) client() docker.Client {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.docker
}

// Prepare is called before a container is made, and says whether what runs in it
// should wait until its routes have been changed: see DockersRoute.
func (n *Net) Prepare(ctx context.Context, id string) bool {
	if n == nil || n.routesKey(n.cfg.Want(id)) == dockersOwn {
		return false
	}
	if err := n.ensure(ctx, RouteImage); err != nil {
		log.Printf("nimbus: %v", err)
		return false
	}
	return true
}

// Up says that a container runs now, with the network that Docker gave it. It
// and those that are to reach it have what they should when this returns.
func (n *Net) Up(ctx context.Context, container, id string) {
	if n == nil {
		return
	}
	n.join(ctx, container, id, dockersOwn)
	n.Settle(ctx)
}

// Adopt is Up for a container of the last process. Nothing is changed yet.
func (n *Net) Adopt(ctx context.Context, container, id string) {
	if n != nil {
		n.join(ctx, container, id, unknown)
	}
}

// Has says whether a container is one it knows.
func (n *Net) Has(container string) bool {
	if n == nil {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.members[container] != nil
}

// AdoptUnlessPlain is Adopt for what is replaced whenever it comes to a network
// or leaves one, so that a container without one is known to be as Docker made it.
func (n *Net) AdoptUnlessPlain(ctx context.Context, container, id string) {
	if n == nil {
		return
	}
	as := unknown
	if w := n.cfg.Want(id); n.routesKey(w) == dockersOwn && n.filterKey(w, nil) == dockersOwn {
		as = dockersOwn
	}
	n.join(ctx, container, id, as)
}

func (n *Net) join(ctx context.Context, container, id, as string) {
	c, err := n.client().Inspect(ctx, container)
	if err != nil {
		log.Printf("nimbus: %s: the address Docker gave it is not known, so nothing reaches it: %v", container, err)
	}
	filter := as
	if n.cfg.FilterImage == "" {
		filter = dockersOwn
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.members[container] = &member{id: id, container: container, bridge: c.IP, routes: as, filter: filter, names: as}
}

// Down says that a container is off or gone, and has no network. The others
// forget it at the next Settle.
func (n *Net) Down(container string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if m := n.members[container]; m != nil {
		n.cfg.Doors.shut(Caller{Cloud: n.cfg.Cloud, ID: m.id})
	}
	delete(n.members, container)
}

// change is what one member lacks.
type change struct {
	m              *member
	want           Want
	outside        []outsider
	routes, filter string
	names          string
}

// retry is how long one that could not be changed is left alone. What fails is
// mostly a pull with no network, and each change of any network would wait for
// it.
var retry = time.Minute

func (n *Net) stale() []change {
	n.mu.Lock()
	var all []member
	for _, m := range n.members {
		all = append(all, *m)
	}
	n.mu.Unlock()
	wants := map[string]Want{}
	for _, m := range all {
		w := n.cfg.Want(m.id)
		if w.doors = n.doorsOf(m.id, w); len(w.doors) > 0 {
			w.first, w.here = n.cfg.Doors.first(), addresses()
		}
		wants[m.container] = w
	}
	outside := n.outsiders(all, wants)
	var out []change
	for _, m := range all {
		if time.Since(m.failed) < retry {
			continue
		}
		c := change{m: &m, want: wants[m.container], outside: seenBy(m.container, outside)}
		c.routes, c.filter, c.names = n.routesKey(c.want), n.filterKey(c.want, c.outside), hostLines(c.want.Names)
		if c.names != m.names && time.Since(m.namesFailed) < retry {
			c.names = m.names // which is no reason to leave the rest alone
		}
		if c.routes != m.routes || c.filter != m.filter || c.names != m.names {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b change) int { return strings.Compare(a.m.container, b.m.container) })
	return out
}

// Stale says how many running containers are not as the cloud says now.
func (n *Net) Stale() int {
	if n == nil {
		return 0
	}
	return len(n.stale())
}

// Settle puts right every container that Stale counts, several at once. One
// that cannot be is said in the log and goes on running as it is: Docker without
// an image is not a reason to have no instances.
func (n *Net) Settle(ctx context.Context) {
	if n == nil {
		return
	}
	n.settleRules(ctx)
	n.settleNames(ctx)
}

func (n *Net) settleRules(ctx context.Context) {
	n.settling.Lock()
	defer n.settling.Unlock()
	// Again until there is nothing left: what is wanted may change while a
	// container is changed, and change back to what that one was, which then
	// counts as nothing to do for whoever asks meanwhile.
	for range 10 {
		todo := slices.DeleteFunc(n.stale(), change.onlyNames)
		var wg sync.WaitGroup
		var failed atomic.Bool
		slots := make(chan struct{}, 6)
		for _, c := range todo {
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				if !n.apply(ctx, c) {
					failed.Store(true)
				}
			}()
		}
		wg.Wait()
		if len(todo) == 0 || failed.Load() {
			return
		}
	}
}

// apply does the routes last, as a boot script waits for them. It says whether they
// and the filter are in place.
func (n *Net) apply(ctx context.Context, c change) bool {
	var err error
	if c.filter != c.m.filter {
		if err = n.run(ctx, c.m, "filter", n.cfg.FilterImage, c.filter == dockersOwn, func(open []string) string { return filterScript(c.want, open, c.outside) }); err == nil {
			n.record(c.m, func(m *member) { m.filter = c.filter })
		} else {
			// Unfiltered it would be open to the whole network and might go
			// where no rule lets it, so it has no address there, no routes to
			// the others and no way out until its rules are in place.
			err = fmt.Errorf("its rules are not in place, so it is on no network: %w", err)
			c.want = Want{alone: true}
			c.routes = unknown
		}
	}
	if c.firstNames() {
		n.tellNames(ctx, c, false)
	}
	if c.routes != c.m.routes || err != nil {
		rerr := n.run(ctx, c.m, "route", RouteImage, c.routes == dockersOwn, func(open []string) string { return n.routeScript(c.want, open) })
		if rerr == nil {
			n.record(c.m, func(m *member) { m.routes = c.routes })
		} else {
			err = errors.Join(err, fmt.Errorf("its routes are as they were: %w", rerr))
		}
	}
	if err != nil && n.record(c.m, func(m *member) { m.failed = time.Now() }) {
		log.Printf("nimbus: %s: %v", c.m.container, err)
		n.again()
	}
	return err == nil
}

// again settles once more when those that failed may be tried again.
func (n *Net) again() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.waiting || retry == 0 {
		return
	}
	n.waiting = true
	time.AfterFunc(retry+time.Second, func() {
		n.mu.Lock()
		n.waiting = false
		n.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		n.Settle(ctx)
	})
}

// record changes a member that is still the one that was looked at.
func (n *Net) record(was *member, change func(*member)) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	m := n.members[was.container]
	if m == nil || m.bridge != was.bridge {
		return false
	}
	change(m)
	return true
}

func (n *Net) run(ctx context.Context, m *member, what, image string, plain bool, script func(open []string) string) error {
	if present, err := n.client().ImagePresent(ctx, image); err == nil && !present && plain {
		return nil // what is to be taken away was never put there
	}
	if err := n.ensure(ctx, image); err != nil {
		return err
	}
	open, err := n.staysReachable(ctx)
	if err != nil {
		return err
	}
	_, err = n.client().RunToEnd(ctx, docker.RunOptions{
		Name: m.container + "-" + what, Image: image, Entrypoint: "/bin/sh",
		Args:    []string{"-c", script(open)},
		Network: docker.NamespaceOf(m.container), CapAdd: []string{"NET_ADMIN"},
		Labels: map[string]string{docker.LabelResource: m.id, docker.LabelRole: "route"},
	})
	return err
}

func (n *Net) ensure(ctx context.Context, image string) error {
	d := n.client()
	present, err := d.ImagePresent(ctx, image)
	if err != nil || present {
		return err
	}
	return d.Pull(ctx, image)
}

// staysReachable are the addresses of the host and of the name servers, as a new
// container has them: one that is asked nothing else, and that no instance can
// write in. They are kept for a while, as a network's changes come together.
func (n *Net) staysReachable(ctx context.Context) ([]string, error) {
	n.mu.Lock()
	known, at := n.reachable, n.reachableAt
	n.mu.Unlock()
	if time.Since(at) < time.Minute {
		return known, nil
	}
	if err := n.ensure(ctx, RouteImage); err != nil {
		return nil, err
	}
	out, err := n.client().RunToEnd(ctx, docker.RunOptions{
		Name: n.cfg.NamePrefix + "-route-" + strings.ToLower(rand.Text()), Image: RouteImage,
		Args:   []string{"sh", "-c", `awk '/^nameserver/ {print $2}' /etc/resolv.conf; awk '$2 == "` + docker.HostAlias + `" {print $1}' /etc/hosts`},
		Labels: map[string]string{docker.LabelRole: "route"},
	})
	if err != nil {
		return nil, err
	}
	known = nil
	for _, field := range strings.Fields(string(out)) {
		if a, err := netip.ParseAddr(field); err == nil && a.Is4() && !a.IsLoopback() && !a.IsUnspecified() {
			known = append(known, a.String())
		}
	}
	n.mu.Lock()
	n.reachable, n.reachableAt = known, time.Now()
	n.mu.Unlock()
	return known, nil
}
