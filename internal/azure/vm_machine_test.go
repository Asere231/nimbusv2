package azure

import (
	"context"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

func TestAVMWithTheTagIsAVirtualMachine(t *testing.T) {
	srv, az, f := vmTestServer(t)
	az.vms.SetMachines(vmtest.Machines(t, f))
	id, read := putVM(t, srv, az, "#cloud-config\n{}\n")
	if read["nimbusMachine"] != nil {
		t.Error("nobody asked:", read["nimbusMachine"])
	}
	do(t, srv, "DELETE", id, nil)
	eventuallyGone(t, az, id)

	read["tags"] = map[string]any{"Nimbus-VM": "true"}
	for range 2 { // and writing it again does not boot it again
		do(t, srv, "PUT", id, read)
		waitForProvisioning(t, srv, id, "Succeeded")
	}
	_, read = do(t, srv, "GET", id, nil)
	if objAt(read, "nimbusMachine")["system"] != "ubuntu-24.04" {
		t.Fatal(read["nimbusMachine"])
	}
	boots := 0
	for _, r := range f.Runs {
		if r.Labels["nimbus.machine"] == "ubuntu-24.04" {
			boots++
		}
	}
	if boots != 1 {
		t.Error("it was booted", boots, "times")
	}
	if az.machineOff(id); vmPower(az.storedBody(id)) != powerRunning {
		t.Error("one that is on was taken for off")
	}
	_ = f.Stop(context.Background(), str(read["nimbusContainer"]))
	if az.machineOff(id); vmPower(az.storedBody(id)) != powerStopped {
		t.Error(vmPower(az.storedBody(id)))
	}
}
