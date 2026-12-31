package cloudnet

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// served is a server behind doors that says who calls it.
func served(t *testing.T, d *Doors) (port int) {
	t.Helper()
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port = ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{ConnContext: WithCaller, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who, _ := CallerIn(r.Context())
		if who.Afar {
			who.Cloud = "afar"
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		io.WriteString(w, strings.Replace(who.Cloud+"/"+who.ID, "afar/", "afar", 1)+" "+host)
	})}
	go srv.Serve(d.Behind(port, ln))
	t.Cleanup(func() { srv.Close() })
	return port
}

func ask(t *testing.T, addr string) string {
	t.Helper()
	c := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Get("http://" + addr)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func at(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

func TestWhoComesThroughADoorIsKnown(t *testing.T) {
	needed := false
	d := &Doors{First: 42000 + os.Getpid()%10000, Needed: func() bool { return needed }}
	port := served(t, d)
	f := docker.NewFakeFor(t)
	f.EndOutput = "192.168.65.254\n"
	var leaves atomic.Value // the doors ask for it while the test changes it
	leaves.Store("198.18.0.7")
	n := New(Config{NamePrefix: "n", Cloud: "azure", FilterImage: filterImage, Doors: d, Want: func(id string) Want {
		as := leaves.Load().(string)
		return Want{Open: as != "", Filter: true, IP: map[string]string{"a": "10.0.0.4", "b": "10.0.0.5"}[id], LeavesAs: as}
	}}, f)
	up(t, n, f, "a", "b")
	if s := lastScript(f, "a", filterImage); strings.Contains(s, "DNAT") || n.Stale() != 0 {
		t.Error("there are doors, and nobody asks who calls:", s)
	}
	needed = true
	d.Changed(context.Background())
	doors := d.of(Caller{Cloud: "azure", ID: "a"}, nil)
	mine, other := doors[port], d.of(Caller{Cloud: "azure", ID: "b"}, nil)[port]
	s := lastScript(f, "a", filterImage)
	for _, want := range []string{
		"-d 192.168.65.254 -p tcp --dport " + strconv.Itoa(port) + " -j DNAT --to-destination 192.168.65.254:" + strconv.Itoa(mine) + "\n",
		"-A OUTPUT -d 192.168.65.254 -p tcp --dport " + strconv.Itoa(mine) + " -j ACCEPT\n-A OUTPUT -d 192.168.65.254 -p tcp --dport " + strconv.Itoa(port) + " -j REJECT --reject-with tcp-reset\n-A OUTPUT -d 192.168.65.254 -p tcp --dport " + strconv.Itoa(d.First) + ":" + strconv.Itoa(d.First+maxDoors-1) + " -j DROP\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %s", want, s)
		}
	}
	if strings.Index(s, " -j DROP\n") > strings.Index(s, "-A OUTPUT -d 192.168.65.254 -j ACCEPT") {
		t.Error("the others' doors are open to it")
	}
	if got := ask(t, at(mine)) + ", " + ask(t, at(other)) + ", " + ask(t, at(port)); got != "azure/a 198.18.0.7, azure/b 198.18.0.7, / 127.0.0.1" {
		t.Error(got)
	}
	leaves.Store("") // the address is that of now, and with no way out its own
	if got := ask(t, at(mine)); got != "azure/a 10.0.0.4" {
		t.Error(got)
	}
	if got := ask(t, at(served(t, &Doors{Here: "203.0.113.9"}))); got != "/ 203.0.113.9" {
		t.Error("this computer is", got)
	}
	n.Down("a")
	if got := ask(t, at(mine)); got != "" {
		t.Error("its door is open after it went:", got)
	}
	needed = false
	d.Changed(context.Background())
	if s := lastScript(f, "b", filterImage); strings.Contains(s, "DNAT") {
		t.Error("nobody asks any more, and its calls still go to its door")
	}
}

// With a real Docker: an instance's call comes through its door though it names
// Nimbus's own port, and another's door is shut.
func TestARealInstanceHasADoorOfItsOwn(t *testing.T) {
	if os.Getenv("NIMBUS_DOCKER_TESTS") == "" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 to run it")
	}
	needed := false
	d := &Doors{First: 42000 + os.Getpid()%10000, Needed: func() bool { return needed }}
	port := served(t, d)
	cli, ctx := docker.NewCLI(), context.Background()
	ips := map[string]string{"nimbus-doortest-a": "10.9.0.4", "nimbus-doortest-b": "10.9.0.5"}
	n := New(Config{NamePrefix: "nimbus-doortest", Cloud: "azure", FilterImage: filterImage, Doors: d, Want: func(id string) Want {
		return Want{Open: true, Filter: true, IP: ips[id], LeavesAs: "198.18.0." + ips[id][len(ips[id])-1:], Out: []Rule{{}}}
	}}, cli)
	for name := range ips {
		_ = cli.Remove(ctx, name)
		t.Cleanup(func() { _ = cli.Remove(ctx, name) })
		if _, err := cli.Run(ctx, docker.RunOptions{Name: name, Image: RouteImage, Args: []string{"sleep", "300"}}); err != nil {
			t.Fatal(err)
		}
		n.Up(ctx, name, name)
	}
	// A connection from before there were doors is nobody's, who is let in. So it ends
	// when they are made, though its program would go on asking.
	const twice = `for i in 1 2; do printf 'GET / HTTP/1.1\r\nHost: x\r\n\r\n'; echo asked $i >>/tmp/asked; [ $i = 2 ] || until [ -e /tmp/go ]; do sleep 0.2; done; done; sleep 3`
	if _, err := cli.Exec(ctx, "nimbus-doortest-a", "sh", "-c", fmt.Sprintf("(%s) | nc host.docker.internal %d >/tmp/got 2>&1 & until grep -q HTTP/1.1 /tmp/got; do sleep 0.1; done", twice, port)); err != nil {
		t.Fatal(err)
	}
	needed = true
	d.Changed(ctx)
	out, err := cli.Exec(ctx, "nimbus-doortest-a", "sh", "-c", "touch /tmp/go; sleep 3; cat /tmp/asked; grep -c HTTP/1.1 /tmp/got")
	if want := "asked 1\nasked 2\n1\n"; err != nil || string(out) != want {
		t.Errorf("a connection from before the doors: %q %v, want %q", out, err, want)
	}
	get := func(from string, port int) string {
		out, _ := cli.Exec(ctx, from, "sh", "-c", "wget -T 4 -qO- http://host.docker.internal:"+strconv.Itoa(port)+"; true")
		return string(out)
	}
	for name, ip := range ips {
		if got := get(name, port); got != "azure/"+name+" 198.18.0."+ip[len(ip)-1:] {
			t.Errorf("%s is %q", name, got)
		}
	}
	others := d.of(Caller{Cloud: "azure", ID: "nimbus-doortest-b"}, nil)[port]
	if got := get("nimbus-doortest-a", others); got != "" {
		t.Error("it came in as another:", got)
	}
	// This computer has other addresses, and Nimbus listens on them all.
	n.mu.Lock()
	reachable := slices.Clone(n.reachable)
	n.mu.Unlock()
	for _, a := range addresses() {
		if slices.Contains(reachable, a) {
			continue // Docker Engine's host is called by its bridge's
		}
		for _, p := range []int{port, others} {
			out, _ := cli.Exec(ctx, "nimbus-doortest-a", "sh", "-c", fmt.Sprintf("wget -T 2 -qO- http://%s:%d; true", a, p))
			if len(out) != 0 {
				t.Errorf("by %s, port %d, it is %q", a, p, out)
			}
		}
	}
}

// Anybody else at a door would be taken for the instance whose it is.
func TestADoorIsShutToOtherComputers(t *testing.T) {
	var here atomic.Bool
	d := &Doors{First: 42000 + os.Getpid()%10000, Needed: func() bool { return true }, fromHere: func(net.Addr) bool { return here.Load() }}
	served(t, d)
	for _, port := range d.of(Caller{Cloud: "azure", ID: "a"}, func() string { return "198.18.0.7" }) {
		here.Store(true)
		if got := ask(t, at(port)); got != "azure/a 198.18.0.7" {
			t.Error("its own door:", got)
		}
		here.Store(false)
		if got := ask(t, at(port)); got != "" {
			t.Error("another computer came in as the instance:", got)
		}
	}
	for ip, want := range map[string]bool{"127.0.0.1": true, "203.0.113.4": false} {
		if FromHere(&net.TCPAddr{IP: net.ParseIP(ip)}) != want {
			t.Error(ip, "is not", want)
		}
	}
}

// To an address that containers do not call this computer by, anybody may come.
func TestWhoComesToAnotherAddressIsFromAfar(t *testing.T) {
	var here, near atomic.Bool
	d := &Doors{First: 42000 + os.Getpid()%10000, Needed: func() bool { return true }, Here: "203.0.113.9",
		fromHere: func(net.Addr) bool { return here.Load() }, nearHere: func(net.IP) bool { return near.Load() }}
	port := served(t, d)
	door := d.of(Caller{Cloud: "azure", ID: "a"}, func() string { return "198.18.0.7" })[port]
	near.Store(true)
	if got := ask(t, at(port)); got != "afar 127.0.0.1" {
		t.Error("another computer is", got)
	}
	here.Store(true)
	near.Store(false)
	if got := ask(t, at(door)); got != "" {
		t.Error("it came in as the instance:", got)
	}
	if got := ask(t, at(port)); got != "afar 127.0.0.1" {
		t.Error("it is", got)
	}
	w := Want{Filter: true, IP: "10.0.0.4", Within: []string{"10.0.0.0/16"}, doors: map[int]int{4701: 42001}, first: 42000, here: []string{"10.0.0.9", "192.168.1.66", "192.168.65.254"}}
	rules := filterRules(w, []string{"192.168.65.254"}, nil)
	for _, want := range []string{"-A OUTPUT -d 192.168.1.66 -p tcp --dport 4701 -j DROP\n", "-A OUTPUT -d 192.168.1.66 -p tcp --dport 42000:43999 -j DROP\n"} {
		if !strings.Contains(rules, want) {
			t.Errorf("no %q in %s", want, rules)
		}
	}
	if strings.Contains(rules, "10.0.0.9") || strings.Contains(rules, "-d 192.168.65.254 -p tcp --dport 4701 -j DROP") {
		t.Error("too much is closed:", rules)
	}
}

// Without a door it would come to Nimbus's port as nobody known, who is let in.
func TestAPortWithoutADoorIsClosed(t *testing.T) {
	d := &Doors{First: 70000, Needed: func() bool { return true }} // there is no such port
	port := served(t, d)
	w := Want{Filter: true, IP: "10.0.0.4", doors: d.of(Caller{Cloud: "azure", ID: "a"}, nil), first: d.first()}
	rules := filterRules(w, []string{"192.168.65.254"}, nil)
	drop := strings.Index(rules, "-A OUTPUT -d 192.168.65.254 -p tcp --dport "+strconv.Itoa(port)+" -j DROP\n")
	if drop < 0 || drop > strings.Index(rules, "-A OUTPUT -d 192.168.65.254 -j ACCEPT") {
		t.Error("it is open:", rules)
	}
	if s := doorRules(w.doors, []string{"192.168.65.254"}); s != "" {
		t.Error("it leads nowhere:", s)
	}
}

// late is a listener that says it is closed a while after it was.
type late struct {
	net.Listener
	say, said chan struct{}
}

func (l late) Accept() (net.Conn, error) {
	<-l.say
	defer close(l.said)
	return nil, io.ErrUnexpectedEOF
}

func (l late) Close() error { return nil }

// Why a listener ended is settled once: whoever waits at it reads that without a
// lock, and what is said after it was closed came too late.
func TestAListenerThatWasClosedSaysNothingElseLater(t *testing.T) {
	l := late{say: make(chan struct{}), said: make(chan struct{})}
	ln := (&Doors{}).Behind(1, l)
	ln.Close()
	close(l.say)
	<-l.said
	time.Sleep(20 * time.Millisecond)
	if _, err := ln.Accept(); err != net.ErrClosed {
		t.Error("it ended with", err)
	}
}
