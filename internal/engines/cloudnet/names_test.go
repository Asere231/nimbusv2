package cloudnet

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func TestNamesComeBeforeTheRoutesAndFollowTheCloud(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	names := map[string][]string{"10.0.0.1": {"A.example", "a"}, "10.0.0.2": {"b"}}
	f := docker.NewFakeFor(t)
	told, scripts, code := map[string]string{}, map[string]string{}, 0
	f.ExecStreamFunc = func(c string, cmd []string, in io.Reader, _, _ io.Writer) int {
		raw, _ := io.ReadAll(in)
		mu.Lock()
		defer mu.Unlock()
		if code == 0 {
			told[c], scripts[c] = string(raw), cmd[2]
		}
		return code
	}
	n := New(Config{NamePrefix: "n", Want: func(id string) Want {
		mu.Lock()
		defer mu.Unlock()
		return Want{Open: true, IP: map[string]string{"a": "10.0.0.1", "b": "10.0.0.2"}[id], Names: names}
	}}, f)
	up(t, n, f, "a")
	first := slices.IndexFunc(f.Calls, func(c string) bool { return strings.HasPrefix(c, "exec-stream a sh") })
	routes := slices.IndexFunc(f.Calls, func(c string) bool {
		return strings.Contains(c, "run-to-end") && strings.Contains(c, "network=container:a")
	})
	if first < 0 || routes < first {
		t.Error("a boot script that waits for the routes may not find the names:", f.Calls)
	}
	if told["a"] != "10.0.0.1 a.example a\n10.0.0.2 b\n" || strings.Contains(scripts["a"], "guest") {
		t.Errorf("%q", told["a"])
	}
	up(t, n, f, "b")

	set := func(with map[string][]string, exit int) {
		mu.Lock()
		names, code = with, exit
		mu.Unlock()
		n.Settle(ctx)
	}
	// What a client may have written is no line of its own, nor an address.
	set(map[string][]string{"10.0.0.2": {"b", "x\n10.0.0.9 y", "sp ace", "-", "#", "b"}, "10.0.0.3 z": {"q"}, "::1": {"six"}, "10.0.0.4": {""}}, 0)
	if told["a"] != "10.0.0.2 b\n" || !strings.Contains(scripts["a"], "guest sh") {
		t.Errorf("%q", told["a"])
	}
	// One that cannot be told is tried again, and has its routes meanwhile.
	set(map[string][]string{"10.0.0.2": {"c"}}, 1)
	up(t, n, f, "c") // never told any
	if c := n.stale(); len(c) != 0 || told["a"] != "10.0.0.2 b\n" {
		t.Error("it is tried over and over", n.Stale())
	}
	defer func(was time.Duration) { retry = was }(retry)
	retry = 0
	for _, c := range n.stale() {
		if !c.onlyNames() {
			t.Error("one that cannot be told is tried again with everybody's rules waiting:", c.m.container)
		}
	}
	set(map[string][]string{"10.0.0.2": {"c"}}, 0)
	if told["a"] != "10.0.0.2 c\n" || told["b"] != told["a"] {
		t.Errorf("%q", told)
	}
	// What stands for something else in every instance.
	set(map[string][]string{"10.0.0.2": {"localhost", "x.localhost", "host.docker.internal", "metadata.google.internal", "metadata"}}, 0)
	if told["a"] != "10.0.0.2 metadata\n" {
		t.Errorf("%q", told["a"])
	}
	set(nil, 0)
	if told["a"] != "" || n.Stale() != 0 {
		t.Errorf("%q", told["a"])
	}
}
