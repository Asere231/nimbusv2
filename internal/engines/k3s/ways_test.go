package k3s_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/k3s"
)

func TestPodsOfAPrivateNodeHaveNoWayOut(t *testing.T) {
	store, err := core.NewStore(core.NewBus(10), "")
	if err != nil {
		t.Fatal(err)
	}
	f := docker.NewFakeFor(t)
	f.ExecAny = true
	private := map[string]bool{"c-agent-1": true}
	cfg := k3s.Config{NoWayOut: func(id, node string) bool { return id == "id" && private[node] }}
	e := k3s.New(cfg, f, store, "test")
	cl := &k3s.Cluster{ResourceID: "id", Name: "c", Container: "c", Agents: []string{"c-agent-1"}}
	for _, name := range []string{"c", "c-agent-1"} {
		if _, err := f.Run(t.Context(), docker.RunOptions{Name: name, Image: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	e.Put(cl)
	before := 0
	settled := func(want ...string) []string {
		t.Helper()
		e.SettleWays(context.Background())
		all := execs(f)[before:]
		before += len(all)
		if len(all) != len(want) {
			t.Fatalf("%q", all)
		}
		for i := range want {
			who, what, _ := strings.Cut(want[i], " ")
			if closed := strings.Contains(all[i], "-j DROP"); !strings.HasPrefix(all[i], who) || closed != (what == "closed") {
				t.Errorf("%q, want %s", all[i], want[i])
			}
		}
		if e.StaleWays() != 0 {
			t.Error("still stale")
		}
		return all
	}
	// Another process left both, and nobody knows how.
	if e.StaleWays() != 2 {
		t.Error(e.StaleWays())
	}
	all := settled("s open", "a closed")
	for _, part := range []string{"-d $IP/32 -j RETURN", "-d $NET -j RETURN", "-i cni0 -o eth0"} {
		if !strings.Contains(all[1], part) {
			t.Error("not in it:", part)
		}
	}
	settled()
	private["c"], private["c-agent-1"] = true, false
	settled("s closed", "a open")
	f.ExecAny = false
	private["c"] = false
	e.SettleWays(context.Background())
	if e.StaleWays() != 1 {
		t.Error("one that failed is tried again")
	}
	if k3s.New(k3s.Config{}, f, store, "test").StaleWays() != 0 {
		t.Error("a cloud where every node has a way out")
	}
}

func TestANodeThatWasStartedAgainIsClosedAgain(t *testing.T) {
	store, _ := core.NewStore(core.NewBus(10), "")
	f := docker.NewFakeFor(t)
	f.ExecAny = true
	e := k3s.New(k3s.Config{NoWayOut: func(string, string) bool { return true }}, f, store, "test")
	for _, name := range []string{"c", "c-agent-1"} {
		if _, err := f.Run(t.Context(), docker.RunOptions{Name: name, Image: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	e.Put(&k3s.Cluster{ResourceID: "id", Name: "c", Container: "c", Agents: []string{"c-agent-1"}})
	e.SettleWays(t.Context())
	before := len(execs(f))
	if err := e.RestartAgent(t.Context(), "id", "c-agent-1", func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	if got := execs(f)[before:]; len(got) != 1 || !strings.HasPrefix(got[0], "a ") || !strings.Contains(got[0], "-j DROP") {
		t.Errorf("%q", got)
	}
}
