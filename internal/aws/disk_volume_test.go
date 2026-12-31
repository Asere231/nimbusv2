package aws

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
func TestEC2LeavesNoEmptyVolumeOfDisks(t *testing.T) {
	f := docker.NewFakeFor(t)
	f.ExecStreamFunc = func(string, []string, io.Reader, io.Writer, io.Writer) int { return 0 }
	machines := vmtest.Machines(t, f)
	f.Images["ubuntu:24.04"] = true
	bus, dir := core.NewBus(100), t.TempDir()
	store, err := core.NewStore(bus, "")
	if err != nil {
		t.Fatal(err)
	}
	server := func(keep bool) *Server {
		s := New(Config{PublicURL: "http://localhost:4702", DataDir: dir, KeepClusters: keep}, store, bus)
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
	s := server(true)
	volume := func(s *Server) string {
		t.Helper()
		return field(t, mustEC2(t, s, "Action=CreateVolume&Size=4&AvailabilityZone=us-east-1a"), "volumeId")
	}
	remove := func(s *Server, id string) {
		t.Helper()
		mustEC2(t, s, "Action=DeleteVolume&VolumeId="+id)
		s.waitForStarts()
	}
	remove(s, volume(s))
	there(0, "a volume that nothing had")
	volume(s)
	s.stopForReset()
	there(0, "a reset")

	sub := subnetIn(t, s, makeVPC(t, s, "10.0.0.0/16", "v"), "10.0.1.0/24")
	launch := func(s *Server) (string, string) {
		t.Helper()
		id := launched(t, s, "SubnetId="+sub+"&TagSpecification.1.ResourceType=instance&TagSpecification.1.Tag.1.Key=nimbus%3Avm&TagSpecification.1.Tag.1.Value=true")
		vol := field(t, mustEC2(t, s, "Action=CreateVolume&Size=4&AvailabilityZone="+s.liveInstance(id).Placement.AvailabilityZone), "volumeId")
		mustEC2(t, s, "Action=AttachVolume&Device=/dev/sdf&VolumeId="+vol+"&InstanceId="+id)
		s.waitForStarts()
		return id, vol
	}
	id, vol := launch(s)
	there(1, "an instance with a volume")
	s.Shutdown(context.Background())
	there(1, "stopped with --persist")

	s = server(true)
	s.reattach(context.Background())
	s.waitForStarts()
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+id)
	s.waitForStarts()
	there(1, "terminated, and its volume is left")
	remove(s, vol)
	there(0, "all deleted after a restart")
	launch(s)
	s.stopForReset()
	there(0, "a reset of an instance with a volume")

	// Docker is down while both are deleted, and answers again.
	s.leftovers.OnRedo(s.leftoversKey(), s.redoInCluster)
	id, vol = launch(s)
	f.SetUnavailable(true)
	mustEC2(t, s, "Action=TerminateInstances&InstanceId.1="+id)
	s.waitForStarts()
	remove(s, vol)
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
