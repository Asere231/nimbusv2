package gcp

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
)

// saidRules is a list of rules in short: "+tcp:80-80<10.0.0.5".
func saidRules(rules []cloudnet.Rule) string {
	var out []string
	for _, r := range rules {
		s := "+"
		if r.Deny {
			s = "-"
		}
		s += r.Proto
		if r.Ports != nil {
			s += fmt.Sprintf(":%d-%d", r.Ports[0], r.Ports[1])
		}
		out = append(out, s+"<"+r.Peer)
	}
	return strings.Join(out, " ")
}

func TestFirewallRulesDecideWhatGetsIn(t *testing.T) {
	s, _ := natServer(t)
	firewalls := computeBase + "global/firewalls"
	rule := func(name, more string) {
		t.Helper()
		settled(t, s, "POST", firewalls, `{"name":"`+name+`","network":"global/networks/n",`+more+`}`)
	}
	guest := func(name, ip, more string) {
		t.Helper()
		settled(t, s, "POST", natZone, `{"name":"`+name+`","networkInterfaces":[{`+onA+`,"networkIP":"`+ip+`"}]`+more+`}`)
	}
	guest("web", "10.0.0.10", `,"tags":{"items":["web"]}`)
	guest("db", "10.0.0.20", `,"tags":{"items":["db"]},"serviceAccounts":[{"email":"db@x"}]`)
	guest("job", "10.0.0.30", `,"serviceAccounts":[{"email":"job@x"}]`)
	settled(t, s, "POST", natZone, anInstance("elsewhere", `"network":"global/networks/other"`))
	check := func(name, in, out string) {
		t.Helper()
		w := s.networkOf(s.instanceLink("zones/us-central1-a", name))
		if got := saidRules(w.In); got != in || saidRules(w.Out) != out || !w.Filter {
			t.Errorf("%s: in %q out %q, want %q %q", name, got, saidRules(w.Out), in, out)
		}
	}
	check("web", "", "+<") // nothing gets in until a rule says so
	rule("http", `"allowed":[{"IPProtocol":"tcp","ports":["80","8000-8080"]}],"targetTags":["web"]`)
	rule("pg", `"allowed":[{"IPProtocol":"TCP","ports":["5432"]}],"sourceTags":["web"],"sourceServiceAccounts":["job@x"],"sourceRanges":["192.0.2.0/24"],"targetServiceAccounts":["db@x"]`)
	rule("no-ssh", `"priority":10,"denied":[{"IPProtocol":"tcp","ports":["22"]}]`)
	rule("ssh", `"priority":10,"allowed":[{"IPProtocol":"tcp","ports":["22"]}]`)
	rule("off", `"disabled":true,"allowed":[{"IPProtocol":"all"}]`)
	rule("out", `"direction":"EGRESS","priority":5,"denied":[{"IPProtocol":"all"}],"destinationRanges":["10.9.0.0/16"],"targetTags":["db"]`)
	const ssh = "-tcp:22-22< +tcp:22-22<"
	check("web", ssh+" +tcp:80-80< +tcp:8000-8080<", "+<")
	check("db", ssh+" +tcp:5432-5432<10.0.0.10 +tcp:5432-5432<10.0.0.30 +tcp:5432-5432<192.0.2.0/24", "-<10.9.0.0/16 +<")
	check("job", ssh, "+<")
	check("elsewhere", "", "+<")
	if w := s.networkOf(s.instanceLink("zones/us-central1-a", "web")); w.IP != "10.0.0.10" || len(w.Peers) != 2 || len(w.Within) == 0 {
		t.Error(w)
	}

	// A changed tag and a changed rule reach the containers.
	print := str(mapOf(must(t, s, "GET", natZone+"/job", "")["tags"])["fingerprint"])
	settled(t, s, "POST", natZone+"/job/setTags", `{"items":["web"],"fingerprint":"`+print+`"}`)
	settled(t, s, "PATCH", firewalls+"/http", `{"allowed":[{"IPProtocol":"tcp"}]}`)
	settled(t, s, "DELETE", firewalls+"/no-ssh", "")
	settled(t, s, "DELETE", firewalls+"/ssh", "")
	check("job", "+tcp<", "+<")
	if n := s.net.Stale(); n != 0 {
		t.Error(n, "containers do not have it")
	}
	// A port that cannot be read opens nothing.
	rule("odd", `"allowed":[{"IPProtocol":"tcp","ports":["x"]}],"targetTags":["db"],"priority":1`)
	if got := saidRules(s.networkOf(s.instanceLink("zones/us-central1-a", "db")).In); !strings.HasPrefix(got, "+tcp:-1--1<") {
		t.Error(got)
	}
	// The default network, which nobody made, has the rules Google makes.
	settled(t, s, "POST", natZone, `{"name":"plain","networkInterfaces":[{}]}`)
	check("plain", "+tcp<10.128.0.0/9 +udp<10.128.0.0/9 +icmp<10.128.0.0/9 +tcp:22-22< +tcp:3389-3389< +icmp<", "+<")
}

func TestAnInstanceFindsTheOthersByName(t *testing.T) {
	s, _ := instanceServer(t)
	makeInstanceNetwork(t, s)
	for _, at := range []string{"us-central1-a/a", "us-central1-a/b", "us-central1-b/c"} {
		zone, name, _ := strings.Cut(at, "/")
		must(t, s, "POST", "/compute/v1/projects/nimbus-local/zones/"+zone+"/instances", diskInstance(name, false))
	}
	s.waitForStarts()
	var got []string
	for _, names := range s.networkOf(s.instanceLink("zones/us-central1-a", "a")).Names {
		got = append(got, strings.Join(names, " "))
	}
	slices.Sort(got)
	want := []string{"a.us-central1-a.c.nimbus-local.internal a", "b.us-central1-a.c.nimbus-local.internal b", "c.us-central1-b.c.nimbus-local.internal"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}
