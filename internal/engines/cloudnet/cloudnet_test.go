package cloudnet

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

const filterImage = "rancher/k3s:v1.34.12-k3s1"

// up starts containers as an engine does, each with its name as resource id.
func up(t *testing.T, n *Net, d docker.Client, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := d.Run(context.Background(), docker.RunOptions{Name: name, Image: RouteImage}); err != nil {
			t.Fatal(err)
		}
		n.Up(context.Background(), name, name)
	}
}

// did is what was run in each container's network since the last look: "name
// route" or "name filter".
func did(f *docker.Fake, from *int) []string {
	var out []string
	for _, o := range f.Ended[*from:] {
		if c, ok := strings.CutPrefix(o.Network, "container:"); ok {
			what := "route"
			if o.Image == filterImage {
				what = "filter"
			}
			out = append(out, c+" "+what)
		}
	}
	*from = len(f.Ended)
	slices.Sort(out)
	return out
}

func lastScript(f *docker.Fake, container, image string) string {
	for _, o := range slices.Backward(f.Ended) {
		if o.Network == "container:"+container && o.Image == image {
			return o.Args[1]
		}
	}
	return ""
}

func TestTheWayOutFollowsWhatTheCloudSays(t *testing.T) {
	ctx := context.Background()
	open, seen := false, 0
	f := docker.NewFakeFor(t)
	n := New(Config{NamePrefix: "n", Want: func(string) Want { return Want{Open: open} }}, f)
	want := func(want ...string) {
		t.Helper()
		if got := did(f, &seen); !slices.Equal(got, want) {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if !n.Prepare(ctx, "a") {
		t.Error("what runs in it does not wait")
	}
	up(t, n, f, "a")
	want("a route")
	if o := f.Ended[len(f.Ended)-1]; !slices.Equal(o.CapAdd, []string{"NET_ADMIN"}) || !strings.Contains(o.Args[1], "unreachable default") {
		t.Error(o)
	}
	if o := f.Runs[0]; len(o.CapAdd) != 0 {
		t.Error("the instance could undo it")
	}
	n.Settle(ctx)
	want()
	open = true
	if n.Prepare(ctx, "b") || n.Stale() != 1 {
		t.Error(n.Stale())
	}
	n.Settle(ctx)
	want("a route")
	if s := lastScript(f, "a", RouteImage); strings.Contains(s, "replace unreachable default") || !strings.Contains(s, "del unreachable default") {
		t.Error(s)
	}
	n.Down("a")
	open = false
	n.Settle(ctx)
	want()
	// The next process does not know how it was left, so it asks for it again.
	n = New(n.cfg, f)
	n.Adopt(ctx, "a", "a")
	want()
	n.Settle(ctx)
	want("a route")
}

func TestWithoutANetworkNothingIsDone(t *testing.T) {
	f := docker.NewFakeFor(t)
	var none *Net
	if none.Prepare(context.Background(), "a") || none.Stale() != 0 {
		t.Error("none")
	}
	up(t, none, f, "a")
	none.Adopt(context.Background(), "a", "a")
	none.Down("a")
	open := New(Config{Want: func(string) Want { return Want{Open: true} }, FilterImage: filterImage}, f)
	up(t, open, f, "b")
	if len(f.Ended) != 0 {
		t.Error(f.Ended)
	}
}

// The addresses are a new container's, and only addresses: an instance's own
// files are its root's to write.
func TestOnlyAddressesStayReachable(t *testing.T) {
	f := docker.NewFakeFor(t)
	f.EndOutput = "192.168.65.7\n0.0.0.0/1\n0.0.0.0\n127.0.0.11\nfdc4::254\n$(reboot)\n192.168.65.254\n"
	n := New(Config{NamePrefix: "n", Want: func(string) Want { return Want{IP: "10.0.0.5", Filter: true} }, FilterImage: filterImage}, f)
	up(t, n, f, "a", "b")
	if len(f.Ended) != 5 || f.Ended[0].Network != "" {
		t.Fatal("it is looked at once, in a network of its own", f.Ended)
	}
	route, filter := lastScript(f, "b", RouteImage), lastScript(f, "b", filterImage)
	for _, a := range []string{"192.168.65.7", "192.168.65.254"} {
		if !strings.Contains(route, "ip route replace "+a+` via "$gw"`) || !strings.Contains(filter, "-A OUTPUT -d "+a+" -j ACCEPT") {
			t.Error(a, route, filter)
		}
	}
	for _, s := range []string{"0.0.0.0", "127.0.0.11", "fdc4", "reboot", "/etc/"} {
		if strings.Contains(route+filter, s) && s != "0.0.0.0" || strings.Contains(route, s) {
			t.Error(s, route, filter)
		}
	}
}

func TestPeersKnowEachOther(t *testing.T) {
	ctx := context.Background()
	f := docker.NewFakeFor(t)
	seen := 0
	ips := map[string]string{"10.0.0.4": "a", "10.0.0.5": "b", "10.0.0.6": "c", "nonsense; reboot": "a"}
	n := New(Config{Want: func(id string) Want {
		w := Want{Open: true, Peers: ips, Within: []string{"10.0.0.0/16", "x", "fd00::/8"}}
		for ip, who := range ips {
			if who == id && address(ip) != "" {
				w.IP = ip
			}
		}
		return w
	}}, f)
	up(t, n, f, "a")
	if s := lastScript(f, "a", RouteImage); strings.Contains(s, "10.0.0.5") || strings.Contains(s, "nonsense") || !strings.Contains(s, "ip addr add 10.0.0.4/32") ||
		!strings.Contains(s, "replace unreachable 10.0.0.0/16 metric 200") || strings.Contains(s, "fd00") {
		t.Error(s)
	}
	did(f, &seen)
	up(t, n, f, "b")
	if got := did(f, &seen); !slices.Equal(got, []string{"a route", "b route"}) {
		t.Error("the one that was there does not learn of it", got)
	}
	b, _ := f.Inspect(ctx, "b")
	if s := lastScript(f, "a", RouteImage); !strings.Contains(s, "ip route replace 10.0.0.5 via "+b.IP+" src 10.0.0.4\n") || !strings.Contains(s, "keep='10.0.0.5 10.0.0.0/16'") {
		t.Error(s)
	}
	n.Down("b")
	n.Settle(ctx)
	if s := lastScript(f, "a", RouteImage); strings.Contains(s, "10.0.0.5") {
		t.Error("it still has the route of one that is gone", s)
	}
}

func TestWhatCannotBeChangedIsTriedAgain(t *testing.T) {
	ctx := context.Background()
	f := docker.NewFakeFor(t)
	seen := 0
	f.FailEnd = errors.New("no")
	n := New(Config{Want: func(string) Want { return Want{} }}, f)
	up(t, n, f, "a")
	f.FailEnd = nil
	n.Settle(ctx)
	if got := did(f, &seen); len(got) != 0 {
		t.Error("not at once, or every change of a network waits for it", got)
	}
	defer func(d time.Duration) { retry = d }(retry)
	retry = 0
	n.Settle(ctx)
	if got := did(f, &seen); !slices.Equal(got, []string{"a route"}) {
		t.Error(got)
	}
}

func TestWithoutItsRulesItIsOnNoNetwork(t *testing.T) {
	ctx := context.Background()
	f := docker.NewFakeFor(t)
	n := New(Config{FilterImage: filterImage, Want: func(string) Want {
		return Want{Open: true, IP: "10.0.0.4", Filter: true, Within: []string{"10.0.0.0/16"}}
	}}, f)
	f.FailEnd, f.FailEndImage = errors.New("no"), filterImage
	defer func(d time.Duration) { retry = d }(retry)
	retry = 0
	up(t, n, f, "a")
	if s := lastScript(f, "a", RouteImage); !strings.Contains(s, "ip addr del $a") || !strings.Contains(s, "ip route del $a $b") || !strings.Contains(s, "replace unreachable default") || strings.Contains(s, "ip addr add") {
		t.Error("everybody reaches it, unfiltered:", s)
	}
	if n.Stale() != 1 {
		t.Error("that is not as it should be")
	}
	f.FailEnd = nil
	n.Settle(ctx)
	if s := lastScript(f, "a", RouteImage); !strings.Contains(s, "ip addr add 10.0.0.4/32") || n.Stale() != 0 {
		t.Error(s)
	}
}

func TestTheRulesAsIptablesReadsThem(t *testing.T) {
	ports := func(a, b int) *[2]int { return &[2]int{a, b} }
	for _, c := range []struct {
		rule Rule
		want string
	}{
		{Rule{}, "-A INPUT -j ACCEPT"},
		{Rule{Peer: "0.0.0.0/0", Proto: "tcp", Ports: ports(80, 80)}, "-A INPUT -s 0.0.0.0/0 -p tcp --dport 80:80 -j ACCEPT"},
		{Rule{Peer: "10.0.0.5", Proto: "17", Ports: ports(0, 65535)}, "-A INPUT -s 10.0.0.5/32 -p udp --dport 0:65535 -j ACCEPT"},
		{Rule{Peer: "10.0.7.9/16", Proto: "tcp"}, "-A INPUT -s 10.0.0.0/16 -p tcp -j ACCEPT"},
		{Rule{Proto: "icmp", ICMP: ports(8, -1)}, "-A INPUT -p icmp --icmp-type 8 -j ACCEPT"},
		{Rule{Proto: "icmp", ICMP: ports(3, 4)}, "-A INPUT -p icmp --icmp-type 3/4 -j ACCEPT"},
		{Rule{Proto: "1", ICMP: ports(-1, -1)}, "-A INPUT -p icmp -j ACCEPT"},
		{Rule{Proto: "esp"}, "-A INPUT -p 50 -j ACCEPT"},
		{Rule{Proto: "47", Ports: ports(1, 2)}, "-A INPUT -p 47 -j ACCEPT"},
		{Rule{Deny: true, Proto: "tcp", Ports: ports(22, 22)}, "-A INPUT -p tcp --dport 22:22 -j DROP"},
		{Rule{Proto: "udp", From: ports(53, 53), Ports: ports(1, 9)}, "-A INPUT -p udp --sport 53:53 --dport 1:9 -j ACCEPT"},
		{Rule{Deny: true, Proto: "tcp", From: ports(9, 8)}, "-A INPUT -j DROP"},
		// No IPv4 packet is meant.
		{Rule{Peer: "::/0"}, ""},
		{Rule{Deny: true, Peer: "fd00::1"}, ""},
		{Rule{Proto: "58"}, ""},
		// What cannot be read allows nothing, and a deny of it denies all.
		{Rule{Peer: "x -j ACCEPT"}, ""},
		{Rule{Proto: "tcp\n-A INPUT"}, ""},
		{Rule{Proto: "256"}, ""},
		{Rule{Proto: "tcp", Ports: ports(5, 4)}, ""},
		{Rule{Proto: "tcp", Ports: ports(1, 70000)}, ""},
		{Rule{Proto: "icmp", ICMP: ports(300, 0)}, ""},
		{Rule{Deny: true, Peer: "x"}, "-A INPUT -j DROP"},
		{Rule{Deny: true, Proto: "tcp", Ports: ports(-1, -1)}, "-A INPUT -j DROP"},
	} {
		if got := strings.TrimSuffix(c.rule.line("INPUT", "-s", "ACCEPT"), "\n"); got != c.want {
			t.Errorf("%+v: %q, want %q", c.rule, got, c.want)
		}
	}
}

// A second list has to let a new connection through as well, and an answer
// passes both.
func TestTwoListsBothHaveToAllow(t *testing.T) {
	s := filterRules(Want{Filter: true, In: []Rule{{Proto: "tcp"}}, AlsoIn: []Rule{{Deny: true, Peer: "10.0.0.9"}, {}}}, nil, nil)
	at := -1
	for _, line := range []string{
		"-A INPUT -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT",
		"-A INPUT -p tcp -j ACCEPT",
	} {
		i := strings.Index(s, line+"\n")
		if i <= at || strings.Contains(s[:max(i, 0)], "-A INPUT -j ALSO-INPUT\n") != (at >= 0) {
			t.Fatalf("%q is not in its place in\n%s", line, s)
		}
		at = i
	}
	if !strings.Contains(s, "-A ALSO-INPUT -s 10.0.0.9/32 -j DROP\n-A ALSO-INPUT -j RETURN\n-A ALSO-INPUT -j DROP\n") {
		t.Error(s)
	}
	if strings.Contains(s, "-j ALSO-OUTPUT") {
		t.Error("a list that is not there asks nothing:", s)
	}
}

// What is wanted goes to B and back to A while a container is being changed to
// B. Whoever asked for A was told there was nothing to do, and B stayed.
func TestAChangeThatIsTakenBackMeanwhileDoesNotStay(t *testing.T) {
	f := docker.NewFakeFor(t)
	var asked atomic.Int32
	open := true
	n := New(Config{Want: func(string) Want {
		if asked.Add(1) == 2 { // the look that finds something to do
			return Want{}
		}
		return Want{Open: open}
	}}, f)
	n.join(context.Background(), "a", "a", dockersOwn)
	asked.Store(1)
	n.Settle(context.Background())
	if s := lastScript(f, "a", RouteImage); strings.Contains(s, "replace unreachable default") {
		t.Error("it is closed for good:", s)
	}
	if n.Stale() != 0 {
		t.Error("not settled")
	}
}

func TestAFilterIsTakenAwayAgain(t *testing.T) {
	f := docker.NewFakeFor(t)
	seen, filter := 0, true
	n := New(Config{Want: func(string) Want { return Want{Open: true, Filter: filter} }, FilterImage: filterImage}, f)
	up(t, n, f, "a")
	if s := lastScript(f, "a", filterImage); !strings.Contains(s, ":INPUT DROP") || !strings.Contains(s, ":OUTPUT DROP") {
		t.Error(s)
	}
	did(f, &seen)
	filter = false
	n.Settle(context.Background())
	if s := lastScript(f, "a", filterImage); !strings.Contains(s, ":INPUT ACCEPT") || strings.Contains(s, "-A ") {
		t.Error(s)
	}
}

// Whoever reaches the internet reaches a public address, and each side's rules
// are about the public address of the other.
func TestAPublicAddressIsAskedAboutAsSuch(t *testing.T) {
	all := []member{{container: "a", bridge: "172.17.0.2"}, {container: "b", bridge: "172.17.0.3"}, {container: "c", bridge: "172.17.0.4"}}
	wants := map[string]Want{
		"a": {Open: true, IP: "10.0.0.4", Filter: true, LeavesAs: "198.51.100.1"},
		"b": {Open: true, IP: "10.9.0.4", Filter: true, Public: "198.51.100.2", LeavesAs: "198.51.100.2"},
		"c": {IP: "10.0.0.5", Filter: true, LeavesAs: "198.51.100.3"}, // no way out
	}
	on := New(Config{FilterImage: filterImage}, nil).outsiders(all, wants)
	a, b, c := seenBy("a", on), seenBy("b", on), seenBy("c", on)
	if len(a) != 1 || a[0] != (outsider{"172.17.0.3", "198.51.100.2", ""}) || len(b) != 1 || b[0] != (outsider{"172.17.0.2", "", "198.51.100.1"}) || c != nil {
		t.Fatal(a, b, c)
	}
	if s := natRules(a); !strings.Contains(s, "-d 198.51.100.2 -j DNAT --to-destination 172.17.0.3\n") || strings.Contains(natRules(b), "DNAT") {
		t.Error(s)
	}
	s := filterRules(Want{Filter: true, In: []Rule{{Deny: true, Peer: "198.51.100.1/32"}, {Peer: "198.51.100.0/24"}, {}},
		Out: []Rule{{Peer: "198.51.100.0/24"}}, EdgeOut: []Rule{{Peer: "198.51.100.1"}}}, nil, b)
	for _, line := range []string{
		"-A INPUT -s 198.51.100.1/32 -j DROP\n-A INPUT -s 172.17.0.2/32 -j DROP\n-A INPUT -s 198.51.100.0/24 -j ACCEPT\n-A INPUT -s 172.17.0.2/32 -j ACCEPT\n-A INPUT -j ACCEPT\n",
		"-A EDGE-OUTPUT -d 172.17.0.2/32 -j RETURN\n",
	} {
		if !strings.Contains(s, line) {
			t.Errorf("no %q in\n%s", line, s)
		}
	}
	if strings.Contains(s, "-A OUTPUT -d 172.17.0.2") {
		t.Error("nobody is reached there:", s)
	}
}

// Only real containers have routes and rules.
func TestRealContainersOnACloudsNetwork(t *testing.T) {
	if os.Getenv("NIMBUS_DOCKER_TESTS") == "" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 to run against a real daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	d := &docker.CLI{}
	if err := d.Available(ctx); err != nil {
		t.Skip(err)
	}
	web, db := "nimbus-cloudnettest-web", "nimbus-cloudnettest-db"
	ips := map[string]string{"10.77.0.5": web, "10.77.0.6": db}
	wants := map[string]Want{
		web: {Open: true, IP: "10.77.0.5", Peers: ips, Names: map[string][]string{"10.77.0.6": {"db.example.internal", "db"}}, Within: []string{"10.77.0.0/16"}, Filter: true, Out: []Rule{{}}},
		db: {IP: "10.77.0.6", Peers: ips, Within: []string{"10.77.0.0/16"}, Filter: true, Out: []Rule{{}},
			In: []Rule{{Peer: "10.77.0.5", Proto: "tcp", Ports: &[2]int{80, 80}}}},
	}
	n := New(Config{NamePrefix: "nimbus-cloudnettest", Want: func(id string) Want { return wants[id] }, FilterImage: filterImage}, d)
	const serve = `for p in 80 81; do while true; do printf 'HTTP/1.0 200 OK\r\n\r\nhello' | nc -l -p $p >/dev/null; done & done; wait`
	for _, name := range []string{web, db} {
		t.Cleanup(func() { _ = d.Remove(context.Background(), name) })
		if _, err := d.Run(ctx, docker.RunOptions{Name: name, Image: RouteImage, Args: []string{"sh", "-c", serve}}); err != nil {
			t.Fatal(err)
		}
		n.Up(ctx, name, name)
	}
	get := func(from, url string) string {
		out, err := d.Exec(ctx, from, "sh", "-c", "wget -qO- -T 2 http://"+url+" 2>&1 || true")
		if err != nil {
			return strings.TrimSpace(string(out) + err.Error())
		}
		return string(out)
	}
	check := func(from, url string, want bool) {
		t.Helper()
		if got := get(from, url); (got == "hello") != want {
			t.Errorf("%s -> %s: %q, want an answer: %v", from, url, got, want)
		}
	}
	check(web, "10.77.0.6", true)
	check(web, "10.77.0.6:81", false)
	check(db, "10.77.0.5", false)
	check(web, "db.example.internal", true)
	check(web, "db", true)
	if _, err := d.Exec(ctx, web, "sh", "-c", "echo 10.77.0.6 mine >> /etc/hosts"); err != nil {
		t.Error(err)
	}
	named := wants[web]
	named.Names = map[string][]string{"10.77.0.6": {"other"}}
	wants[web] = named
	n.Settle(ctx)
	check(web, "other", true)
	check(web, "mine", true) // what an instance wrote itself stays
	check(web, "db", false)
	at, _ := d.Inspect(ctx, db)
	check(web, at.IP, false) // Docker's own address is no way round the rules
	if got := get(web, "10.77.0.99"); !strings.Contains(got, "unreachable") {
		t.Error("an address nobody has:", got)
	}
	route := func(from, to string) bool {
		_, err := d.Exec(ctx, from, "ip", "route", "get", to)
		return err == nil
	}
	if !route(web, "1.1.1.1") || route(db, "1.1.1.1") {
		t.Error("the way out")
	}
	if out, err := d.Exec(ctx, db, "ip", "route", "del", "10.77.0.5"); err == nil {
		t.Error("an instance changed its routes:", string(out))
	}

	// A network ACL remembers nothing: with the way back closed there is no
	// answer, and with it open there is.
	w := wants[db]
	w.EdgeIn, w.EdgeOut = []Rule{{}}, []Rule{{Proto: "tcp", Ports: &[2]int{443, 443}}}
	wants[db] = w
	n.Settle(ctx)
	check(web, "10.77.0.6", false)
	w.EdgeOut = []Rule{{Proto: "tcp", Ports: &[2]int{1024, 65535}}}
	wants[db] = w
	n.Settle(ctx)
	check(web, "10.77.0.6", true)

	// Of two lists that remember, both have to allow.
	w.EdgeIn, w.EdgeOut = nil, nil
	w.AlsoIn = []Rule{{Deny: true, Peer: "10.77.0.5"}, {}}
	wants[db] = w
	n.Settle(ctx)
	check(web, "10.77.0.6", false)
	w.AlsoIn = []Rule{{Proto: "tcp"}}
	wants[db] = w
	n.Settle(ctx)
	check(web, "10.77.0.6", true)

	// From another network, only at the public address, and only as the rules
	// say of the address that the caller leaves by.
	w.AlsoIn = nil
	w.IP, w.Peers, w.Within, w.Public = "10.88.0.6", nil, []string{"10.88.0.0/16"}, "198.51.100.6"
	w.In = []Rule{{Deny: true, Peer: "198.51.100.9"}, {Peer: "198.51.100.0/24", Proto: "tcp", Ports: &[2]int{80, 80}}}
	wants[db] = w
	v := wants[web]
	v.Peers, v.LeavesAs = nil, "198.51.100.5"
	wants[web] = v
	n.Settle(ctx)
	check(web, "198.51.100.6", true)
	check(web, "198.51.100.6:81", false)
	check(web, "10.88.0.6", false)
	at, _ = d.Inspect(ctx, web)
	check(db, at.IP, false)
	v.LeavesAs = "198.51.100.9"
	wants[web] = v
	n.Settle(ctx)
	check(web, "198.51.100.6", false)
	v.LeavesAs, v.Open = "198.51.100.5", false
	wants[web] = v
	n.Settle(ctx)
	check(web, "198.51.100.6", false)
	v.Open, v.Peers = true, ips
	w.IP, w.Peers, w.Within, w.Public, w.In = "10.77.0.6", ips, v.Within, "", []Rule{{Peer: "10.77.0.5", Proto: "tcp", Ports: &[2]int{80, 80}}}
	wants[web], wants[db] = v, w
	n.Settle(ctx)
	check(web, "10.77.0.6", true)

	// One that goes is forgotten, and one with a new address of Docker's found.
	n.Down(db)
	n.Settle(ctx)
	if got := get(web, "10.77.0.6"); !strings.Contains(got, "unreachable") {
		t.Error(got)
	}
	_ = d.Stop(ctx, db)
	if err := d.Start(ctx, db); err != nil {
		t.Fatal(err)
	}
	n.Up(ctx, db, db)
	check(web, "10.77.0.6", true)
	// And without rules or a way in, all as Docker made it.
	wants[web] = Want{Open: true, IP: "10.77.0.5", Peers: ips}
	w.EdgeIn, w.EdgeOut = nil, nil
	wants[db] = w
	n.Settle(ctx)
	check(db, "10.77.0.5:81", true)
	if n.Stale() != 0 {
		t.Error(n.Stale())
	}
}
