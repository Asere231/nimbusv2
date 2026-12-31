package azure

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

// See TestDeletingADiskThatNoMachineHadMakesNoVolume in internal/engines/vm.
func TestAzureLeavesNoEmptyVolumeOfDisks(t *testing.T) {
	f := docker.NewFakeFor(t)
	f.ExecAny = true
	f.ExecStreamFunc = func(string, []string, io.Reader, io.Writer, io.Writer) int { return 0 }
	machines := vmtest.Machines(t, f)
	f.Images["ubuntu:24.04"], f.Images[DefaultVMImage] = true, true
	bus, dir := core.NewBus(100), t.TempDir()
	store, err := core.NewStore(bus, "")
	if err != nil {
		t.Fatal(err)
	}
	var az *Server
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { az.ServeHTTP(w, r) }))
	defer srv.Close()
	start := func(keep bool) {
		az = New(Config{PublicURL: srv.URL, DataDir: dir, KeepClusters: keep}, store, bus)
		az.useDocker(f)
		az.vms.SetMachines(machines)
	}
	there := func(want int, when string) {
		t.Helper()
		if got := f.VolumesLike("-disks-"); len(got) != want {
			t.Errorf("%s: %v, want %d", when, got, want)
		}
	}
	reset := func() { t.Helper(); store.Reset(); az.waitForProvisions() }
	group := sub + "/resourceGroups/rg-vm"
	disk := group + "/providers/Microsoft.Compute/disks/data"
	makeDisk := func() {
		t.Helper()
		do(t, srv, "PUT", group, map[string]any{"location": "eastus"})
		if code, got := do(t, srv, "PUT", disk, map[string]any{"location": "eastus", "properties": map[string]any{"creationData": map[string]any{"createOption": "Empty"}, "diskSizeGB": 4}}); code >= 300 {
			t.Fatal(code, got)
		}
	}
	remove := func(id string) {
		t.Helper()
		if code, got := do(t, srv, "DELETE", id, nil); code >= 300 {
			t.Fatal(code, got)
		}
		eventuallyGone(t, az, id)
		az.waitForProvisions()
	}
	start(true)
	makeDisk()
	remove(disk)
	there(0, "a disk that nothing had")
	makeDisk()
	reset()
	there(0, "a reset")

	id, read := putVM(t, srv, az, "")
	remove(id)
	read["tags"] = map[string]any{"nimbus-vm": "true"}
	delete(objAt(read, "properties"), "networkProfile")
	objAt(read, "properties", "storageProfile")["dataDisks"] = []any{map[string]any{"lun": 0, "createOption": "Attach", "managedDisk": map[string]any{"id": disk}}}
	launch := func() {
		t.Helper()
		makeDisk()
		if code, got := do(t, srv, "PUT", id, read); code >= 300 {
			t.Fatal(code, got)
		}
		waitForProvisioning(t, srv, id, "Succeeded")
		az.waitForProvisions()
	}
	launch()
	there(1, "a machine with a disk")
	az.Shutdown(context.Background())
	there(1, "stopped with --persist")

	start(true)
	az.reattach(context.Background())
	az.waitForProvisions()
	remove(id)
	there(1, "deleted, and its disk is left")
	remove(disk)
	there(0, "all deleted after a restart")
	launch()
	reset()
	there(0, "a reset of a machine with a disk")

	// Docker is down while both are deleted, and answers again.
	az.leftovers.OnRedo("azure", az.redoInCluster)
	launch()
	f.SetUnavailable(true)
	remove(id)
	remove(disk)
	f.SetUnavailable(false)
	for end := time.Now().Add(20 * time.Second); len(f.VolumesLike("-disks-")) > 0 && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	there(0, "Docker was down for the delete, and answers")

	start(false)
	launch()
	there(1, "without --persist")
	az.Shutdown(context.Background())
	there(0, "a plain stop")
	if left := strings.Join(f.VolumesLike("nimbus-"), " "); left != "" {
		t.Error("left:", left)
	}
}
