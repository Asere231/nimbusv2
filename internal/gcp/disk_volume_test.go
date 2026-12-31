package gcp

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

// See TestDeletingADiskThatNoMachineHadMakesNoVolume in internal/engines/vm.
func TestComputeLeavesNoEmptyVolumeOfDisks(t *testing.T) {
	f := docker.NewFakeFor(t)
	f.ExecAny = true
	f.ExecStreamFunc = func(string, []string, io.Reader, io.Writer, io.Writer) int { return 0 }
	machines := vmtest.Machines(t, f)
	f.Images["ubuntu:24.04"] = true
	bus, dir := core.NewBus(100), t.TempDir()
	store, err := core.NewStore(bus, "")
	if err != nil {
		t.Fatal(err)
	}
	server := func(keep bool) *Server {
		s := New(Config{PublicURL: base, DataDir: dir, KeepClusters: keep}, store, bus)
		s.UseDocker(f)
		s.vms.SetMachines(machines)
		return s
	}
	there := func(want int, when string) {
		t.Helper()
		if got := f.VolumesLike("-disks-"); len(got) != want {
			t.Errorf("%s: %v, want %d", when, got, want)
		}
	}
	disk := func(s *Server) { t.Helper(); must(t, s, "POST", zonePath+"/disks", `{"name": "data", "sizeGb": "10"}`) }
	s := server(true)
	disk(s)
	must(t, s, "DELETE", zonePath+"/disks/data", "")
	s.waitForStarts()
	there(0, "a disk that nothing had")
	disk(s)
	s.stopForReset()
	there(0, "a reset")

	makeInstanceNetwork(t, s)
	launch := func(s *Server) {
		t.Helper()
		disk(s)
		must(t, s, "POST", zonePath+"/instances", diskInstance("one", true, `{"source": "projects/nimbus-local/zones/us-central1-a/disks/data", "deviceName": "data"}`))
		waitForInstanceStatus(t, s, "one", "RUNNING")
		s.waitForStarts()
	}
	launch(s)
	there(1, "an instance with a disk")
	s.Shutdown(context.Background())
	there(1, "stopped with --persist")

	s = server(true)
	s.reattach(context.Background())
	s.waitForStarts()
	must(t, s, "DELETE", zonePath+"/instances/one", "")
	s.waitForStarts()
	there(1, "deleted, and its disk is left")
	must(t, s, "DELETE", zonePath+"/disks/data", "")
	s.waitForStarts()
	there(0, "all deleted after a restart")
	launch(s)
	s.stopForReset()
	there(0, "a reset of an instance with a disk")

	// Docker is down while both are deleted, and answers again.
	s.leftovers.OnRedo("gcp", s.redoInCluster)
	launch(s)
	f.SetUnavailable(true)
	must(t, s, "DELETE", zonePath+"/instances/one", "")
	s.waitForStarts()
	must(t, s, "DELETE", zonePath+"/disks/data", "")
	s.waitForStarts()
	f.SetUnavailable(false)
	for end := time.Now().Add(20 * time.Second); len(f.VolumesLike("-disks-")) > 0 && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	there(0, "Docker was down for the delete, and answers")

	s = server(false)
	launch(s)
	there(1, "without --persist")
	s.Shutdown(context.Background())
	there(0, "a plain stop")
}
