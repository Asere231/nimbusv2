package cloudnet

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// Who calls Nimbus. Docker Desktop brings every connection from a container as one
// from 127.0.0.1, so an address says nothing about which instance it is, and a
// firewall in front of a storage account could let in everybody or nobody.
//
// So each instance has a door: a port of this machine that is for it alone. What it
// sends to one of Nimbus's own ports goes to its door instead, by a rule in its
// network namespace, which it has no right to change. A connection through a door
// comes from that instance, at the address that the internet sees it by.
//
// The rules that send it there are put in place only where somebody asks who calls
// (Needed), so that a lab without a firewall is as it was. The other instances'
// doors are closed to each, and all of them to other computers. A container that is
// on no network of a cloud's could knock at one, and so could a program of this
// computer; neither is kept out as itself either.
//
// This computer has other addresses than the one that containers call it by, and
// Nimbus listens on them all. An instance has no way to them on Nimbus's ports, and
// what comes to one of them is from afar: it has no door, and may be anybody.

// Doors belong to one Nimbus. A nil one has none.
type Doors struct {
	// First is the lowest port of the doors, of which there are maxDoors.
	First int
	// Needed says whether anybody asks who calls.
	Needed func() bool
	// Here is the address that this computer has on the internet, or "".
	Here string

	// fromHere and nearHere are for the tests, whose calls all come from this
	// machine, and to it. They are set before anything is served.
	fromHere func(net.Addr) bool
	nearHere func(net.IP) bool

	mu    sync.Mutex
	ports map[int]*doorway          // what Nimbus listens on
	open  map[string]map[int]opened // by instance and port
	nets  []*Net
}

const (
	FirstDoor = 42000
	maxDoors  = 2000
)

type opened struct {
	net.Listener
	port int
}

// Caller is the instance at the other end of a connection.
type Caller struct {
	Cloud, ID string
	// Afar is somebody of whom nothing is known but that they are not on this
	// computer, or do not say so.
	Afar bool
}

func (c Caller) known() bool { return c.ID != "" || c.Afar }

// CallerOf says which instance a connection comes from, if that is known.
func CallerOf(c net.Conn) (Caller, bool) {
	if t, ok := c.(*tls.Conn); ok {
		c = t.NetConn()
	}
	if d, ok := c.(*through); ok && d.who.known() {
		return d.who, true
	}
	return Caller{}, false
}

type callerKey struct{}

// WithCaller is an http.Server's ConnContext.
func WithCaller(ctx context.Context, c net.Conn) context.Context {
	if who, ok := CallerOf(c); ok {
		return context.WithValue(ctx, callerKey{}, who)
	}
	return ctx
}

// CallerIn is who a request's context says it is from.
func CallerIn(ctx context.Context) (Caller, bool) {
	who, ok := ctx.Value(callerKey{}).(Caller)
	return who, ok
}

// through is a connection whose far end is known better than its socket says.
type through struct {
	net.Conn
	who  Caller
	from net.Addr
}

func (c *through) RemoteAddr() net.Addr { return c.from }

// CloseWrite is for whoever relays: a wrapped connection would hide it.
func (c *through) CloseWrite() error {
	if w, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return w.CloseWrite()
	}
	return errors.New("cannot close one side")
}

// doorway is a listener that also has what comes through the doors.
type doorway struct {
	net.Listener
	doors *Doors
	port  int
	came  chan net.Conn
	done  chan struct{}
	once  sync.Once
	fail  error // written before done is closed, or never
}

// Behind has a listener of Nimbus's, on a port that instances call, take what comes
// through the doors as well.
func (d *Doors) Behind(port int, ln net.Listener) net.Listener {
	if d == nil {
		return ln
	}
	w := &doorway{Listener: ln, doors: d, port: port, came: make(chan net.Conn), done: make(chan struct{})}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				var again net.Error
				if errors.As(err, &again) && again.Timeout() {
					continue
				}
				w.once.Do(func() { w.fail = err; close(w.done) })
				return
			}
			w.give(d.asHere(c))
		}
	}()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ports == nil {
		d.ports = map[int]*doorway{}
	}
	d.ports[port] = w
	return w
}

func (w *doorway) give(c net.Conn) {
	select {
	case w.came <- c:
	case <-w.done:
		c.Close()
	}
}

func (w *doorway) Accept() (net.Conn, error) {
	select {
	case c := <-w.came:
		return c, nil
	case <-w.done:
		if w.fail != nil {
			return nil, w.fail
		}
		return nil, net.ErrClosed
	}
}

func (w *doorway) Close() error {
	w.doors.mu.Lock()
	if w.doors.ports[w.port] == w {
		delete(w.doors.ports, w.port)
	}
	w.doors.mu.Unlock()
	err := w.Listener.Close()
	w.once.Do(func() { close(w.done) })
	return err
}

// asHere gives a connection that came to the port itself this computer's address,
// where it was said.
func (d *Doors) asHere(c net.Conn) net.Conn {
	from, ok := c.RemoteAddr().(*net.TCPAddr)
	if ok && !d.isFromHere(from) || !d.near(c.LocalAddr()) {
		return &through{Conn: c, who: Caller{Afar: true}, from: c.RemoteAddr()}
	}
	if address(d.Here) == "" || !ok || !(from.IP.IsLoopback() || from.IP.IsPrivate()) {
		return c
	}
	return &through{Conn: c, from: &net.TCPAddr{IP: net.ParseIP(d.Here), Port: from.Port}}
}

func (d *Doors) isFromHere(a net.Addr) bool {
	if d.fromHere != nil {
		return d.fromHere(a)
	}
	return FromHere(a)
}

func nearHere(ip net.IP) bool {
	if ip.IsLoopback() {
		return true
	}
	bridge, err := net.InterfaceByName("docker0")
	if err != nil {
		return false
	}
	addrs, _ := bridge.Addrs()
	return slices.ContainsFunc(addrs, func(a net.Addr) bool { n, ok := a.(*net.IPNet); return ok && n.IP.Equal(ip) })
}

// near says whether a connection came to an address that this computer's programs
// and its containers call it by.
func (d *Doors) near(local net.Addr) bool {
	at, ok := local.(*net.TCPAddr)
	near := d.nearHere
	if near == nil {
		near = nearHere
	}
	if !ok || near(at.IP) {
		return true
	}
	d.mu.Lock()
	nets := slices.Clone(d.nets)
	d.mu.Unlock()
	return slices.ContainsFunc(nets, func(n *Net) bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return slices.Contains(n.reachable, at.IP.String())
	})
}

// addresses are this computer's, but for its loopback.
func addresses() (out []string) {
	all, _ := net.InterfaceAddrs()
	for _, a := range all {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			out = append(out, n.IP.String())
		}
	}
	slices.Sort(out)
	return out
}

// of are the doors of an instance, by the port that each stands for, opened if they
// are not, and 0 for one that cannot be. at is the address that others see it by.
func (d *Doors) of(who Caller, at func() string) map[int]int {
	if d == nil || d.Needed == nil || !d.Needed() {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	key := who.Cloud + " " + strings.ToLower(who.ID)
	if d.open == nil {
		d.open = map[string]map[int]opened{}
	}
	if d.open[key] == nil {
		d.open[key] = map[int]opened{}
	}
	out := map[int]int{}
	for port := range d.ports {
		o, ok := d.open[key][port]
		if !ok {
			var err error
			if o, err = d.free(); err != nil {
				// As somebody unknown it would be let in, so it does not get there.
				log.Printf("nimbus: %s has no door of its own, so port %d is closed to it: %v", who.ID, port, err)
				out[port] = 0
				continue
			}
			d.open[key][port] = o
			go d.answer(o, port, who, at)
		}
		out[port] = o.port
	}
	return out
}

func (d *Doors) free() (opened, error) {
	used := map[int]bool{}
	for _, of := range d.open {
		for _, o := range of {
			used[o.port] = true
		}
	}
	for p := d.first(); p < d.first()+maxDoors; p++ {
		if used[p] {
			continue
		}
		if ln, err := net.Listen("tcp", fmt.Sprintf(":%d", p)); err == nil {
			return opened{ln, p}, nil
		}
	}
	return opened{}, fmt.Errorf("the ports %d to %d are taken", d.first(), d.first()+maxDoors-1)
}

func (d *Doors) first() int {
	if d.First == 0 {
		return FirstDoor
	}
	return d.First
}

func (d *Doors) answer(o opened, port int, who Caller, at func() string) {
	for {
		c, err := o.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go func() {
			from, _ := c.RemoteAddr().(*net.TCPAddr)
			ip := net.ParseIP(at()) // now, and not when the door was made
			d.mu.Lock()
			w := d.ports[port]
			d.mu.Unlock()
			if ip == nil || from == nil || w == nil || !d.isFromHere(from) || !d.near(c.LocalAddr()) {
				c.Close()
				return
			}
			w.give(&through{Conn: c, who: who, from: &net.TCPAddr{IP: ip, Port: from.Port}})
		}()
	}
}

// shut closes the doors of an instance that is gone.
func (d *Doors) shut(who Caller) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	key := who.Cloud + " " + strings.ToLower(who.ID)
	for _, o := range d.open[key] {
		o.Close()
	}
	delete(d.open, key)
}

// Changed is called when somebody may ask who calls who did not, or no more. It
// returns when every instance has been told.
func (d *Doors) Changed(ctx context.Context) {
	if d == nil {
		return
	}
	d.mu.Lock()
	nets := slices.Clone(d.nets)
	d.mu.Unlock()
	var wg sync.WaitGroup
	for _, n := range nets {
		if n.Stale() > 0 {
			wg.Add(1)
			go func() { defer wg.Done(); n.Settle(ctx) }()
		}
	}
	wg.Wait()
}

func (d *Doors) serve(n *Net) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nets = append(d.nets, n)
}

// doorsOf are a member's own doors, as Want has them.
func (n *Net) doorsOf(id string, w Want) map[int]int {
	if n.cfg.Doors == nil || n.cfg.FilterImage == "" || !w.Filter || address(w.IP) == "" {
		return nil
	}
	return n.cfg.Doors.of(Caller{Cloud: n.cfg.Cloud, ID: id}, func() string {
		now := n.cfg.Want(id)
		if a := address(now.LeavesAs); a != "" && now.Open {
			return a
		}
		return address(now.IP)
	})
}

// doorRules send what goes to Nimbus's ports to the member's own doors.
func doorRules(doors map[int]int, open []string) string {
	var b strings.Builder
	for _, port := range sortedPorts(doors) {
		for _, a := range open {
			if doors[port] == 0 {
				continue
			}
			fmt.Fprintf(&b, "-A %s -d %s -p tcp --dport %d -j DNAT --to-destination %s:%d\n", publicChain, a, port, a, doors[port])
		}
	}
	return b.String()
}

// closedDoors keep it from the others'.
func closedDoors(w Want, open []string) string {
	if len(w.doors) == 0 {
		return ""
	}
	var b strings.Builder
	for _, a := range open {
		for _, port := range sortedPorts(w.doors) {
			if w.doors[port] == 0 {
				fmt.Fprintf(&b, "-A OUTPUT -d %s -p tcp --dport %d -j DROP\n", a, port)
				continue
			}
			fmt.Fprintf(&b, "-A OUTPUT -d %s -p tcp --dport %d -j ACCEPT\n", a, w.doors[port])
			// What still names the port itself was not sent to the door, so it is a
			// connection from before there was one, and nobody's. It ends here.
			fmt.Fprintf(&b, "-A OUTPUT -d %s -p tcp --dport %d -j REJECT --reject-with tcp-reset\n", a, port)
		}
		fmt.Fprintf(&b, "-A OUTPUT -d %s -p tcp --dport %d:%d -j DROP\n", a, w.first, w.first+maxDoors-1)
	}
	for _, a := range w.here { // nor by another address of this computer's
		ip, err := netip.ParseAddr(a)
		if err != nil || slices.Contains(open, a) || slices.ContainsFunc(w.Within, func(r string) bool { p, ok := prefix(r); return ok && p.Contains(ip) }) {
			continue // an address in its own network is an instance's
		}
		for _, port := range sortedPorts(w.doors) {
			fmt.Fprintf(&b, "-A OUTPUT -d %s -p tcp --dport %d -j DROP\n", a, port)
		}
		fmt.Fprintf(&b, "-A OUTPUT -d %s -p tcp --dport %d:%d -j DROP\n", a, w.first, w.first+maxDoors-1)
	}
	return b.String()
}

func sortedPorts(doors map[int]int) []int {
	var out []int
	for p := range doors {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// FromHere says whether an address is of this machine, or of a container on one
// of Docker's networks. Docker Desktop's containers come from this machine.
func FromHere(a net.Addr) bool {
	tcp, ok := a.(*net.TCPAddr)
	if !ok {
		return false
	}
	if tcp.IP.IsLoopback() {
		return true
	}
	all, _ := net.Interfaces()
	for _, i := range all {
		docker := strings.HasPrefix(i.Name, "docker") || strings.HasPrefix(i.Name, "br-")
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && (n.IP.Equal(tcp.IP) || docker && n.Contains(tcp.IP)) {
				return true
			}
		}
	}
	return false
}

// SocketOf is the address that a connection's socket has, whoever is behind it.
func SocketOf(c net.Conn) net.Addr {
	if d, ok := c.(*through); ok {
		return d.Conn.RemoteAddr()
	}
	return c.RemoteAddr()
}

// AsCaller is a context of a request that comes from an instance.
func AsCaller(ctx context.Context, who Caller) context.Context {
	if !who.known() {
		return ctx
	}
	return context.WithValue(ctx, callerKey{}, who)
}
