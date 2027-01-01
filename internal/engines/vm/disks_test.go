package vm_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/vm"
	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

// hasMu is for the lists of disks, which an engine reads while a test changes them.
var hasMu sync.Mutex

func disksIn(has map[string][]vm.Disk) func(string) []vm.Disk {
	return func(id string) []vm.Disk {
		hasMu.Lock()
		defer hasMu.Unlock()
		return has[id]
	}
}

func noDisks(has map[string][]vm.Disk, id string) {
	hasMu.Lock()
	defer hasMu.Unlock()
	delete(has, id)
}

const diskVolume = "nimbus-t-disks-1"

// diskEngine is an engine whose machines have the disks in has.
func diskEngine(t *testing.T, keep bool, has map[string][]vm.Disk) (*vm.Engine, *docker.Fake) {
	t.Helper()
	f := docker.NewFakeFor(t)
	f.ExecStreamFunc = func(_ string, _ []string, in io.Reader, _, _ io.Writer) int {
		_, _ = io.Copy(io.Discard, in)
		return 0
	}
	f.Images["ubuntu:24.04"] = true
	return vm.New(vm.Config{NamePrefix: "nimbus-t", Machines: vmtest.Machines(t, f), KeepRunning: keep, DiskVolume: diskVolume,
		Disks: disksIn(has)}, f), f
}

func startMachine(t *testing.T, e *vm.Engine, id string) *vm.Instance {
	t.Helper()
	i := &vm.Instance{ResourceID: id, Name: id, Image: "ubuntu:24.04", Machine: "true"}
	if err := e.Start(context.Background(), i); err != nil {
		t.Fatal(err)
	}
	return i
}

func volumeIs(t *testing.T, f *docker.Fake, there bool, when string) {
	t.Helper()
	if got := len(f.VolumesLike(diskVolume)) == 1; got != there {
		t.Errorf("%s: the volume of the disks is there: %v, want %v", when, got, there)
	}
}

// Docker makes a volume that a container is run with. So removing what was on a
// disk made the volume it was to be removed from, and nothing took that away: one
// for each cloud, empty, for good (found 2026-12-31).
func TestDeletingADiskThatNoMachineHadMakesNoVolume(t *testing.T) {
	e, f := diskEngine(t, true, nil)
	if err := e.DeleteDisk(context.Background(), "d"); err != nil {
		t.Error(err)
	}
	if err := e.DeleteFor(context.Background(), "i-0", "never"); err != nil {
		t.Error(err)
	}
	volumeIs(t, f, false, "nothing was ever on a disk")
	if len(f.AllEnded()) != 0 {
		t.Error("something was run for it")
	}
}

func TestTheVolumeOfTheDisksGoesWithTheLastOfThem(t *testing.T) {
	ctx := context.Background()
	has := map[string][]vm.Disk{"a": {{ID: "one", GB: 1}, {ID: "two", GB: 1}}}
	e, f := diskEngine(t, true, has)
	a, b := startMachine(t, e, "a"), startMachine(t, e, "b")
	volumeIs(t, f, true, "two machines")
	_ = e.Delete(ctx, a)
	_ = e.Delete(ctx, b)
	volumeIs(t, f, true, "no machine, and two disks")
	_ = e.DeleteDisk(ctx, "one")
	volumeIs(t, f, true, "one disk")
	_ = e.DeleteDisk(ctx, "two")
	volumeIs(t, f, false, "nothing")

	// The other way round, and a machine without disks has a place there too.
	noDisks(has, "a")
	a = startMachine(t, e, "a")
	_ = e.DeleteDisk(ctx, "two")
	volumeIs(t, f, true, "a machine without disks")
	_ = e.Delete(ctx, a)
	volumeIs(t, f, false, "nothing again")
}

// What is kept over a restart is found by an engine that did not make it.
func TestAStopKeepsTheVolumeOnlyForWhatIsKept(t *testing.T) {
	ctx := context.Background()
	has := map[string][]vm.Disk{"a": {{ID: "one", GB: 1}}}
	e, f := diskEngine(t, true, has)
	startMachine(t, e, "a")
	e.Shutdown(ctx)
	volumeIs(t, f, true, "stopped with --persist")
	knows := f.OnEnd
	machines := vmtest.Machines(t, f)
	f.OnEnd = knows // what is in the volume
	next := vm.New(vm.Config{NamePrefix: "nimbus-t", Machines: machines, KeepRunning: true, DiskVolume: diskVolume, Disks: disksIn(has)}, f)
	next.Reattach(ctx, nil)
	if err := next.DeleteFor(ctx, "a", "a"); err != nil {
		t.Error(err)
	}
	volumeIs(t, f, true, "its disk is left")
	_ = next.DeleteDisk(ctx, "one")
	volumeIs(t, f, false, "after the restart it was all deleted")

	// One that a killed Nimbus was making is known to nobody.
	noDisks(has, "a")
	startMachine(t, next, "b")
	next = vm.New(vm.Config{NamePrefix: "nimbus-t", KeepRunning: true, DiskVolume: diskVolume}, f)
	_ = next.DeleteFor(ctx, "b", "b")
	volumeIs(t, f, false, "one that is not known was deleted")

	e, f = diskEngine(t, false, has)
	startMachine(t, e, "a")
	e.Shutdown(ctx)
	volumeIs(t, f, false, "stopped without --persist")
}

// A machine that did not start leaves no place of its own, which nobody would take away.
func TestAMachineThatDidNotStartLeavesNothingInTheVolume(t *testing.T) {
	e, f := diskEngine(t, true, nil)
	f.FailRunNext = []error{errors.New("no")}
	if err := e.Start(context.Background(), &vm.Instance{ResourceID: "a", Name: "a", Image: "ubuntu:24.04", Machine: "true"}); err == nil {
		t.Fatal("it started")
	}
	volumeIs(t, f, false, "it did not start")
	f.FailEndWhen = func(o docker.RunOptions) bool { _, laid := o.Env["NIMBUS_DISKS"]; return laid }
	if err := e.Start(context.Background(), &vm.Instance{ResourceID: "a", Name: "a", Image: "ubuntu:24.04", Machine: "true"}); err == nil {
		t.Fatal("it started")
	}
	volumeIs(t, f, false, "its disks could not be made")
	f.FailEndWhen = nil
	f.LogOnRun = func(string) string { return "" }
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := e.Start(ctx, &vm.Instance{ResourceID: "a", Name: "a", Image: "ubuntu:24.04", Machine: "true"}); err == nil {
		t.Fatal("it started")
	}
	volumeIs(t, f, false, "it began and said nothing")
}

// With Docker down a delete goes ahead. What it left is removed when Docker answers.
func TestWhatADeleteLeftInTheVolumeGoesWhenDockerAnswers(t *testing.T) {
	ctx := context.Background()
	e, f := diskEngine(t, true, map[string][]vm.Disk{"a": {{ID: "one", GB: 1}}})
	l := docker.NewLeftovers("")
	l.Tell = func(_, resource, note string, _ bool) {
		if resource == "one" || note[:7] != "deleted" && note[:6] != "Docker" {
			t.Errorf("told of %s: %s", resource, note)
		}
	}
	e.SetDocker(l.Client(f, "aws"))
	l.OnRedo("aws", func(ctx context.Context, resource, what string) error {
		if !docker.IsDiskRedo(what) {
			t.Errorf("asked to do %q", what)
		}
		return e.RedoDisks(ctx, resource, what)
	})
	a := startMachine(t, e, "a")
	f.SetUnavailable(true)
	if e.Delete(ctx, a) == nil || e.DeleteDisk(ctx, "one") == nil {
		t.Error("no error with Docker down")
	}
	f.SetUnavailable(false)
	for end := time.Now().Add(20 * time.Second); len(l.Owed()) > 0 && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	volumeIs(t, f, false, "Docker answered again")

	// Not from a machine that is there again under that name.
	a = startMachine(t, e, "a")
	ran := len(f.AllEnded())
	if err := e.RedoDisks(ctx, "a", docker.RedoMachineDisks); err != nil || len(f.AllEnded()) != ran {
		t.Error("its place was taken from the machine that was made again", err)
	}
	_ = e.Delete(ctx, a)

	// Nor while one is being made, which may be that one.
	f.BlockRun, ran = make(chan struct{}), len(f.AllEnded())
	done := make(chan error)
	go func() {
		done <- e.Start(ctx, &vm.Instance{ResourceID: "a", Name: "a", Image: "ubuntu:24.04", Machine: "true"})
	}()
	for end := time.Now().Add(20 * time.Second); len(f.AllEnded()) == ran && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if e.RedoDisks(ctx, "a", docker.RedoMachineDisks) == nil {
		t.Error("done to a machine that is starting")
	}
	close(f.BlockRun)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// A machine that is deleted while its disks are looked up gets no place again.
func TestAMachineThatWasDeletedGetsNoDisks(t *testing.T) {
	ctx := context.Background()
	f := docker.NewFakeFor(t)
	f.Images["ubuntu:24.04"] = true
	var e *vm.Engine
	var a *vm.Instance
	var gone atomic.Bool
	e = vm.New(vm.Config{NamePrefix: "nimbus-t", Machines: vmtest.Machines(t, f), KeepRunning: true, DiskVolume: diskVolume,
		Disks: func(string) []vm.Disk {
			if gone.CompareAndSwap(true, false) {
				_ = e.Delete(ctx, a)
				return []vm.Disk{{ID: "late", GB: 1}}
			}
			return nil
		}}, f)
	a = startMachine(t, e, "a")
	gone.Store(true)
	_ = e.SettleDisks(ctx, "a")
	// What names the disks in the machine asks for them too, and may be the one in
	// whose turn it is deleted: then that is still going on.
	for end := time.Now().Add(5 * time.Second); len(f.VolumesLike(diskVolume)) > 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	volumeIs(t, f, false, "deleted while its disks were settled")
}

// Deletes wait for each other, and each has its time from when it is its turn.
func TestADeleteThatWaitedLongForItsTurnIsDone(t *testing.T) {
	e, f := diskEngine(t, true, map[string][]vm.Disk{"a": {{ID: "one", GB: 1}}})
	_ = e.Delete(context.Background(), startMachine(t, e, "a"))
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if err := e.DeleteDisk(ctx, "one"); err != nil {
		t.Error(err)
	}
	volumeIs(t, f, false, "its time was up before its turn")
}
