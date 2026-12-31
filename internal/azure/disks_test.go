package azure

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

func TestAManagedDiskGoesWhereItIsAttached(t *testing.T) {
	srv, az, f := vmTestServer(t)
	az.vms.SetMachines(vmtest.Machines(t, f))
	var broken atomic.Bool
	f.ExecStreamFunc = func(_ string, cmd []string, in io.Reader, _, _ io.Writer) int {
		_, _ = io.Copy(io.Discard, in)
		if broken.Load() && strings.Contains(strings.Join(cmd, " "), "device_add") {
			return 1
		}
		return 0
	}
	first, read := putVM(t, srv, az, "")
	do(t, srv, "DELETE", first, nil)
	eventuallyGone(t, az, first)
	group := strings.Split(first, "/providers/")[0]
	second := strings.Replace(first, "vm-nimbus", "second", 1)
	read["tags"] = map[string]any{"nimbus-vm": "true"}
	delete(objAt(read, "properties"), "networkProfile")
	write := func(id, state string, disks ...any) map[string]any {
		t.Helper()
		objAt(read, "properties", "storageProfile")["dataDisks"] = disks
		if code, got := do(t, srv, "PUT", id, read); code >= 300 {
			t.Fatal(code, got)
		}
		waitForProvisioning(t, srv, id, state)
		_, got := do(t, srv, "GET", id, nil)
		return got
	}
	refused := func(id, code string, status int, disks ...any) {
		t.Helper()
		objAt(read, "properties", "storageProfile")["dataDisks"] = disks
		if got, body := do(t, srv, "PUT", id, read); got != status || str(objAt(body, "error")["code"]) != code {
			t.Errorf("%v: %d %v, want %s", disks, got, body, code)
		}
	}
	write(first, "Succeeded")
	write(second, "Succeeded")

	disk := group + "/providers/Microsoft.Compute/disks/data"
	diskBody := func(size int, from string) map[string]any {
		return map[string]any{"location": "eastus", "sku": map[string]any{"name": "Standard_LRS"},
			"properties": map[string]any{"creationData": map[string]any{"createOption": from}, "diskSizeGB": size, "diskState": "Attached"}, "managedBy": second}
	}
	at := func(size int, state, on string) string {
		t.Helper()
		_, d := do(t, srv, "GET", disk, nil)
		p := objAt(d, "properties")
		if gigabytes(p["diskSizeGB"]) != size || p["diskState"] != state || !eq(str(d["managedBy"]), on) || d["nimbusNote"] != nil {
			t.Errorf("the disk says %v", d)
		}
		return str(p["uniqueId"])
	}
	do(t, srv, "PUT", disk, diskBody(10, "Empty"))
	unique := at(10, "Unattached", "")

	attach := map[string]any{"lun": 3, "createOption": "Attach", "managedDisk": map[string]any{"id": strings.ToUpper(disk[:40]) + disk[40:]}}
	got := write(first, "Succeeded", attach)
	at(10, "Attached", first)
	if d := dataDisks(got); len(d) != 1 || d[0]["name"] != "data" || d[0]["caching"] != "None" || gigabytes(d[0]["diskSizeGB"]) != 10 || diskID(d[0]) != disk {
		t.Error(d)
	}
	if d := az.disksOf(first); len(d) != 1 || d[0].ID != unique || d[0].GB != 10 || strings.Join(d[0].Links, " ") != "disk/azure/scsi1/lun3 disk/azure/data/by-lun/3" {
		t.Errorf("%+v", d)
	}
	refused(second, "ConflictingUserInput", 409, attach)
	if code, _ := do(t, srv, "DELETE", disk, nil); code != 409 {
		t.Error("deleted while it is attached:", code)
	}

	// Larger while it is in use, and never smaller.
	do(t, srv, "PUT", disk, diskBody(20, "Empty"))
	if at(20, "Attached", first) != unique || az.disksOf(first)[0].GB != 20 || gigabytes(dataDisks(az.storedBody(first))[0]["diskSizeGB"]) != 20 {
		t.Error("it did not grow")
	}
	if code, _ := do(t, srv, "PUT", disk, diskBody(5, "Empty")); code != 409 {
		t.Error("made smaller:", code)
	}

	// az's other way, which on a failure leaves both as they were.
	move := func(id, how string) int {
		code, _ := do(t, srv, "POST", id+"/attachDetachDataDisks", map[string]any{how: []any{map[string]any{"diskId": disk}}})
		return code
	}
	broken.Store(true)
	if code := move(first, "dataDisksToDetach"); code != 500 {
		t.Error(code)
	}
	at(20, "Attached", first)
	broken.Store(false)
	if a, b, c := move(first, "dataDisksToDetach"), move(first, "dataDisksToDetach"), move(second, "dataDisksToAttach"); a != 200 || b != 404 || c != 200 {
		t.Error(a, b, c)
	}
	at(20, "Attached", second)
	if d := dataDisks(az.storedBody(second)); gigabytes(d[0]["lun"]) != 0 {
		t.Error(d)
	}
	az.testVerb(t, second, "deallocate")
	at(20, "Reserved", second)

	// One made by the machine that asks for it, which goes with it.
	mine := map[string]any{"lun": 0, "createOption": "Empty", "name": "mine", "diskSizeGB": 4, "deleteOption": "Delete"}
	got = write(first, "Succeeded", mine)
	id := diskID(dataDisks(got)[0])
	if b := az.storedBody(id); gigabytes(objAt(b, "properties")["diskSizeGB"]) != 4 || !eq(str(b["managedBy"]), first) {
		t.Error(b)
	}
	write(first, "Succeeded", dataDisks(got)[0]) // as it was read
	write(first, "Succeeded", mine)              // as it was written
	refused(second, "ConflictingUserInput", 409, mine)
	for _, bad := range [][]any{
		{map[string]any{"createOption": "Empty", "diskSizeGB": 4}},
		{map[string]any{"lun": 64, "createOption": "Empty", "diskSizeGB": 4}},
		{map[string]any{"lun": 0, "createOption": "Copy", "diskSizeGB": 4}},
		{map[string]any{"lun": 0, "createOption": "Empty"}},
		{map[string]any{"lun": 0, "createOption": "Empty", "name": "../x", "diskSizeGB": 4}},
		{map[string]any{"lun": 0, "createOption": "Empty", "diskSizeGB": 4}, map[string]any{"lun": 0, "createOption": "Empty", "diskSizeGB": 4}},
	} {
		refused(second, "InvalidParameter", 400, bad...)
	}
	do(t, srv, "PUT", group+"/providers/Microsoft.Compute/disks/copied", diskBody(5, "Copy"))
	refused(second, "OperationNotAllowed", 400, map[string]any{"lun": 0, "createOption": "Attach", "managedDisk": map[string]any{"id": group + "/providers/Microsoft.Compute/disks/copied"}})
	refused(second, "ResourceNotFound", 404, map[string]any{"lun": 0, "createOption": "Attach", "managedDisk": map[string]any{"id": group + "/providers/Microsoft.Compute/disks/none"}})

	for _, vm := range []string{first, second} {
		do(t, srv, "DELETE", vm, nil)
		eventuallyGone(t, az, vm)
	}
	at(20, "Unattached", "")
	if az.storedBody(id) != nil {
		t.Error("the disk that was to go with its machine is there")
	}
	do(t, srv, "DELETE", disk, nil)
	do(t, srv, "PUT", disk, diskBody(10, "Empty"))
	if at(10, "Unattached", "") == unique {
		t.Error("another disk of the same name is taken for the one that was there")
	}

	// A container has it in name, and the disk says so.
	delete(read, "tags")
	write(first, "Succeeded", attach)
	if note := str(az.storedBody(disk)["nimbusNote"]); !strings.Contains(note, "in name only") {
		t.Error(note)
	}
	az.waitForProvisions()
}

// A machine may not have the disk that was asked for just before Nimbus stopped.
func TestARestartGivesAVirtualMachineItsDisks(t *testing.T) {
	srv, az, f := vmTestServer(t)
	az.vms.SetMachines(vmtest.Machines(t, f))
	id, read := putVM(t, srv, az, "")
	group := strings.Split(id, "/providers/")[0]
	disk := group + "/providers/Microsoft.Compute/disks/data"
	do(t, srv, "PUT", disk, map[string]any{"location": "eastus", "properties": map[string]any{"creationData": map[string]any{"createOption": "Empty"}, "diskSizeGB": 4}})
	do(t, srv, "DELETE", id, nil)
	eventuallyGone(t, az, id)
	read["tags"] = map[string]any{"nimbus-vm": "true"}
	delete(objAt(read, "properties"), "networkProfile")
	do(t, srv, "PUT", id, read)
	waitForProvisioning(t, srv, id, "Succeeded")
	if err := az.store.Update(id, func(m map[string]any) error {
		objAt(m, "properties", "storageProfile")["dataDisks"] = []any{map[string]any{"lun": 0, "createOption": "Attach", "managedDisk": map[string]any{"id": disk}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := vmtest.Laid(f, id)
	az.reattach(context.Background())
	az.waitForProvisions()
	if vmtest.Laid(f, id) == before || str(az.storedBody(disk)["managedBy"]) != id {
		t.Error("it does not have it:", az.storedBody(disk))
	}
	unique := str(objAt(az.storedBody(disk), "properties")["uniqueId"])
	az.store.Reset()
	az.waitForProvisions()
	if !vmtest.Emptied(f, unique) {
		t.Error("a reset left what was on the disk")
	}
}

// Whether a disk is in use is asked of the machines, those being written too, and not
// of what the disk says, which is written after them.
func TestADiskThatAMachineIsGettingIsNotDeleted(t *testing.T) {
	srv, store := newTestServer(t)
	s := testServers[srv]
	g := rgPath("rg")
	do(t, srv, "PUT", g, map[string]any{"location": "eastus"})
	disk, vm := g+"/providers/Microsoft.Compute/disks/d", g+"/providers/Microsoft.Compute/virtualMachines/m"
	body := map[string]any{"location": "eastus", "properties": map[string]any{"diskSizeGB": 4, "creationData": map[string]any{"createOption": "Empty"}}}
	machine := map[string]any{"location": "eastus", "properties": map[string]any{"storageProfile": map[string]any{"dataDisks": []any{
		map[string]any{"lun": 0, "createOption": "Attach", "managedDisk": map[string]any{"id": disk}}}}}}
	refused := func(when string) {
		t.Helper()
		if code, got := do(t, srv, "DELETE", disk, nil); code != 409 {
			t.Error(when, code, got)
		}
	}
	do(t, srv, "PUT", disk, body)
	s.nicMu.Lock()
	s.vmPending.add(vm, refKey(disk))
	s.nicMu.Unlock()
	refused("while a machine is written")
	s.releaseHold(&s.vmPending, vm)

	do(t, srv, "PUT", vm, machine)
	s.waitForProvisions()
	_ = store.Update(disk, func(m map[string]any) error { delete(m, "managedBy"); return nil })
	refused("while the disk does not say so yet")
	do(t, srv, "DELETE", vm, nil)
	eventuallyGone(t, s, vm)
	s.waitForProvisions()

	// And one that is being deleted is nobody's to take, until there is another.
	target, _ := parseTarget(disk)
	if aerr := s.hookFor(typeDisk).BeforeDelete(s, target); aerr != nil {
		t.Fatal(aerr)
	}
	if code, got := do(t, srv, "PUT", vm, machine); code != 404 {
		t.Error(code, got)
	}
	do(t, srv, "DELETE", disk, nil)
	do(t, srv, "PUT", disk, body)
	if code, got := do(t, srv, "PUT", vm, machine); code >= 300 {
		t.Error("another disk of that name:", code, got)
	}
	s.waitForProvisions()
}
