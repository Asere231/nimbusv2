package vm

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/cloudnet"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

func ranAs(f *docker.Fake) docker.RunOptions {
	return f.Runs[len(f.Runs)-1]
}

func closedNet(open *bool, d docker.Client) *cloudnet.Net {
	return cloudnet.New(cloudnet.Config{NamePrefix: "n", Want: func(string) cloudnet.Want { return cloudnet.Want{Open: *open} }}, d)
}

// An instance's network is Docker's again at each boot, and nobody's while it
// is off.
func TestAnInstanceGetsItsNetworkAtEachBoot(t *testing.T) {
	ctx := context.Background()
	open := false
	f := docker.NewFakeFor(t)
	n := closedNet(&open, f)
	e := New(Config{NamePrefix: "n", Net: n}, f)
	i := &Instance{ResourceID: "web", Name: "web", Image: "debian:12"}
	changes := func() (n int) {
		for _, o := range f.Ended {
			if o.Network == "container:"+i.Container {
				n++
			}
		}
		return n
	}
	if err := e.Start(ctx, i); err != nil {
		t.Fatal(err)
	}
	if changes() != 1 || ranAs(f).Env[envAwaitRoute] == "" || slices.Contains(ranAs(f).CapAdd, "NET_ADMIN") {
		t.Error(changes(), ranAs(f))
	}
	_ = e.Stop(ctx, i)
	open = true
	n.Settle(ctx)
	open = false
	if err := e.Resume(ctx, i); err != nil || changes() != 2 {
		t.Error(err, changes())
	}
	if err := e.Restart(ctx, i); err != nil || changes() != 3 {
		t.Error(err, changes())
	}

	// The next process adopts one that runs, and leaves one that is off.
	n = closedNet(&open, f)
	New(Config{NamePrefix: "n", Net: n}, f).Reattach(ctx, nil)
	if n.Stale() != 1 {
		t.Error("not adopted")
	}
	_ = f.Stop(ctx, i.Container)
	n = closedNet(&open, f)
	New(Config{NamePrefix: "n", Net: n}, f).Reattach(ctx, nil)
	if n.Stale() != 0 {
		t.Error("an instance that is off has no network")
	}
	_ = e.Delete(ctx, i)
	if e.cfg.Net.Stale() != 0 {
		t.Error("nor has one that is gone")
	}
}

func TestAnInstanceWithoutANetworkOfTheCloudsIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	open := true
	for _, with := range []bool{false, true} {
		f := docker.NewFakeFor(t)
		cfg := Config{NamePrefix: "n"}
		if with {
			cfg.Net = closedNet(&open, f)
		}
		e := New(cfg, f)
		i := &Instance{ResourceID: "web", Name: "web", Image: "debian:12"}
		if err := e.Start(ctx, i); err != nil {
			t.Fatal(err)
		}
		if err := e.Restart(ctx, i); err != nil {
			t.Fatal(err)
		}
		if len(f.Ended) != 0 || ranAs(f).Env[envAwaitRoute] != "" {
			t.Error(with, f.Ended)
		}
	}
}

// Only a real container has routes. Nothing here needs the internet: what is
// asked is whether there is a route to it, and whether the host is reached.
func TestARealInstanceLosesAndRegainsItsWayOut(t *testing.T) {
	if os.Getenv("NIMBUS_DOCKER_TESTS") == "" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 to run against a real daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	d := &docker.CLI{}
	if err := d.Available(ctx); err != nil {
		t.Skip(err)
	}
	open := false
	n := closedNet(&open, d)
	e := New(Config{NamePrefix: "nimbus-routetest", Net: n}, d)
	const look = `ip route get 1.1.1.1 >/dev/null 2>&1 && echo out || echo in; ` +
		`ip route get $(awk '$2 == "` + docker.HostAlias + `" && $1 !~ /:/ {print $1; exit}' /etc/hosts) >/dev/null 2>&1 && echo host`
	i := &Instance{ResourceID: "routetest", Name: "routetest", Image: cloudnet.RouteImage, UserData: look}
	t.Cleanup(func() { _ = d.Remove(context.Background(), i.Container) })
	if err := e.Start(ctx, i); err != nil {
		t.Fatal(err)
	}
	is := func(want string) {
		t.Helper()
		out, err := e.Exec(ctx, i, "sh", "-c", look)
		if got := strings.Join(strings.Fields(string(out)), " "); got != want+" host" {
			t.Errorf("%q, want %s (%v)", got, want, err)
		}
	}
	is("in")
	// Its root cannot write itself a way out for the next time.
	if _, err := e.Exec(ctx, i, "sh", "-c", "echo 0.0.0.0/1 "+docker.HostAlias+" >> /etc/hosts; echo nameserver 128.0.0.0/1 >> /etc/resolv.conf"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		out, _ := e.Logs(ctx, i, time.Time{})
		if strings.Contains(string(out), "boot script finished") {
			if !strings.Contains(string(out), "\nin\n") {
				t.Errorf("the first script ran before its way out was closed: %s", out)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the boot script did not finish: %s", out)
		}
	}
	for _, open = range []bool{true, false, true} {
		n.Settle(ctx)
		is(map[bool]string{true: "out", false: "in"}[open])
	}
	open = false
	if err := e.Restart(ctx, i); err != nil {
		t.Fatal(err)
	}
	is("in")
}

func TestARealInstanceHasTheLimitsOfItsSize(t *testing.T) {
	if os.Getenv("NIMBUS_DOCKER_TESTS") == "" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 to run against a real daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	d := &docker.CLI{}
	if err := d.Available(ctx); err != nil {
		t.Skip(err)
	}
	mib := 256
	e := New(Config{NamePrefix: "nimbus-sizetest", Size: func(string) (float64, int) { return 1, mib }}, d)
	i := &Instance{ResourceID: "sizetest", Name: "sizetest", Image: cloudnet.RouteImage}
	t.Cleanup(func() { _ = d.Remove(context.Background(), i.Container) })
	if err := e.Start(ctx, i); err != nil {
		t.Fatal(err)
	}
	has := func(want string) {
		t.Helper()
		out, err := e.Exec(ctx, i, "cat", "/sys/fs/cgroup/cpu.max", "/sys/fs/cgroup/memory.max")
		if got := strings.Join(strings.Fields(string(out)), " "); got != want {
			t.Errorf("%q, want %q (%v)", got, want, err)
		}
	}
	has("100000 100000 268435456")
	mib = 1024
	if err := e.Restart(ctx, i); err != nil {
		t.Fatal(err)
	}
	has("100000 100000 1073741824")
	mib = 512
	e.Resize(ctx, i)
	has("100000 100000 536870912")
}
