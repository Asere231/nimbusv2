package aws

import (
	"context"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/vm"
	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

func TestAnInstanceWithTheTagIsAVirtualMachine(t *testing.T) {
	s, f := instanceServer(t)
	s.vms.SetMachines(vmtest.Machines(t, f))
	f.Images["ubuntu:24.04"], f.Images["ubuntu:22.04"], f.Images["debian:12"] = true, true, true
	f.Images["ubuntu:26.04"], f.Images["debian:13"] = true, true
	importKey(t, s, "measure-key", testPubKey)
	subnet := makeSubnet(t, s, makeVPC(t, s, "10.0.0.0/16", "main"), "10.0.1.0/24")
	run := func(more string) *instance {
		out := string(mustEC2(t, s, "Action=RunInstances&ImageId=ami-1&InstanceType=t3.micro&MinCount=1&MaxCount=1&KeyName=measure-key&SubnetId="+subnet+
			"&TagSpecification.1.ResourceType=instance&TagSpecification.1.Tag.1.Key=nimbus%3Avm&TagSpecification.1.Tag.1.Value="+more))
		if strings.Contains(out, "nimbusMachine") {
			t.Error("a client sees a field that EC2 has not")
		}
		_, rest, _ := strings.Cut(out, "<instanceId>")
		id, _, _ := strings.Cut(rest, "<")
		waitForState(t, s, id, stateRunning)
		return s.liveInstance(id)
	}
	stays, goes := run("true"), run("ubuntu-24.04&InstanceInitiatedShutdownBehavior=terminate")
	for _, i := range []*instance{stays, goes} {
		if i.Machine == nil || *i.Machine != (vm.MachineState{Kind: "virtual machine", System: "ubuntu-24.04"}) || i.SSHUser != "ubuntu" && i.SSHPort != 0 {
			t.Errorf("%+v, user %s", i.Machine, i.SSHUser)
		}
		if err := f.Stop(context.Background(), i.Container); err != nil { // as when somebody runs poweroff in it
			t.Fatal(err)
		}
		s.machineOff(i.InstanceID)
	}
	if got := describeOneInstance(t, s, stays.InstanceID); got.State.Name != stateStopped {
		t.Error("switched off from inside:", got.State.Name)
	}
	if got := describeOneInstance(t, s, goes.InstanceID); got.State.Name != stateTerminated {
		t.Error("and one that is to terminate then:", got.State.Name)
	}

	for _, c := range [][2]string{{"debian-12", "admin"}, {"ubuntu-22.04", "ubuntu"}, {"debian-13", "admin"}, {"ubuntu-26.04", "ubuntu"}} { // who their own AMIs have
		i := run(c[0])
		if i.Machine == nil || i.Machine.System != c[0] || i.SSHPort != 0 && i.SSHUser != c[1] || len(s.machineLogins(i.InstanceID)) == 0 || s.machineLogins(i.InstanceID)[0].User != c[1] {
			t.Errorf("%s: %+v, user %s", c[0], i.Machine, i.SSHUser)
		}
	}
	if i := run("beos"); i.Machine == nil || i.Machine.Kind != "container" || !strings.Contains(i.Machine.Note, "beos") {
		t.Errorf("%+v", i.Machine)
	}
	if i := run("false"); i.Machine != nil {
		t.Errorf("%+v", i.Machine)
	}
}

// An instance is something that runs, and its network is what is modelled.
func TestAnInstanceIsBackedByAnEngine(t *testing.T) {
	s, _ := instanceServer(t)
	vpcID := makeVPC(t, s, "10.0.0.0/16", "v")
	for id, want := range map[string]string{launched(t, s, ""): "real", vpcID: "modelled"} {
		if r, err := s.store.Get(id); err != nil || r.Backing != want {
			t.Error(id, r, err)
		}
	}
}
