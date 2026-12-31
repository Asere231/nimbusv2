package azure

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/vm"
)

// Managed disks, as the data disks of a virtual machine (Microsoft's Disks and
// Virtual Machines REST references, and what azurerm 4.x and az 2.90.0 send).
//
// Which disk is on which machine is written in the MACHINE: its
// properties.storageProfile.dataDisks, each with a LUN. Terraform's
// azurerm_virtual_machine_data_disk_attachment and `az vm disk attach` are both a
// write of the machine. What the disk says of it, managedBy and diskState, is put
// right after each such write (tieDisks), as Azure's own is.
//
// A machine that is a real one (the tag nimbus-vm) has them: at
// /dev/disk/azure/scsi1/lun0, as with Azure's agent, and at
// /dev/disk/azure/data/by-lun/0, as in newer images. To one that is a container a
// disk is attached in name only, and says so (nimbusNote).
//
// Left out: a disk made of something (creationData.createOption other than Empty)
// is stored and cannot be attached, since Nimbus has nothing to fill it with; a
// disk shared by two machines; and the disk a machine starts from, which has the
// size it says and is no resource.

const typeDisk = "Microsoft.Compute/disks"

func registerDiskHooks(s *Server) {
	s.registerHook(typeDisk, Hook{
		BeforePut: func(s *Server, t target, body, existing map[string]any) *armError {
			if existing == nil {
				s.nicMu.Lock()
				delete(s.vmPending, refKey(t.ID)) // another disk of this name was being deleted
				s.nicMu.Unlock()
			}
			return fillDisk(body, existing)
		},
		AfterPut: func(s *Server, t target, body map[string]any) {
			on := str(body["managedBy"])
			if on == "" {
				return
			}
			_ = s.store.Update(on, func(m map[string]any) error { // which says the size too
				for _, d := range dataDisks(m) {
					if refKey(diskID(d)) == refKey(t.ID) {
						d["diskSizeGB"] = objAt(body, "properties")["diskSizeGB"]
					}
				}
				return nil
			})
			if err := s.settleDisks(on); err != nil {
				log.Printf("nimbus: %v", err)
			}
		},
		BeforeDelete: func(s *Server, t target) *armError {
			s.nicMu.Lock()
			defer s.nicMu.Unlock()
			on := s.diskOwner(t.ID)
			if on == "" { // or a machine that is being written has it
				on = s.vmPending.holder(refKey(t.ID), t.ID)
			}
			if on != "" {
				return &armError{409, "OperationNotAllowed", fmt.Sprintf("Disk %s is attached to VM %s.", t.Name, on)}
			}
			s.vmPending.add(t.ID, refKey(t.ID)) // so that no machine gets it until it is gone
			return nil
		},
		AfterDelete: func(s *Server, t target, body map[string]any) {
			s.releaseHold(&s.vmPending, t.ID)
			id := str(objAt(body, "properties")["uniqueId"])
			s.provisions.Add(1)
			go func() {
				defer s.provisions.Done()
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				if err := s.vms.DeleteDisk(ctx, id); err != nil {
					log.Printf("nimbus: what was on the disk %s is still there: %v", t.Name, err)
				}
			}()
		},
		CreateStatus: 202, // azurerm 4.81.0 refuses 201
		Backing:      "real",
	})
}

// gigabytes is a size in a body, which is a float64 once it has been read.
func gigabytes(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

func fillDisk(body, existing map[string]any) *armError {
	props, had := objAt(body, "properties"), objAt(existing, "properties")
	size, was := gigabytes(props["diskSizeGB"]), gigabytes(had["diskSizeGB"])
	switch {
	case size == 0 && was != 0:
		size = was
	case size == 0 && !eq(str(objAt(props, "creationData")["createOption"]), "Empty") && existing == nil:
		size = 30 // of what it is made of, which Nimbus does not look at
	case size < 1 || size > 65536:
		return &armError{400, "InvalidParameter", "The value of parameter diskSizeGB is invalid: it must be from 1 to 65536."}
	case size < was:
		return &armError{409, "OperationNotAllowed", fmt.Sprintf("The new size of the disk, %d GB, is smaller than its size, %d GB. A disk cannot be made smaller.", size, was)}
	}
	props["diskSizeGB"], props["diskSizeBytes"] = size, int64(size)<<30
	// What Azure says of a disk and nobody else may.
	for k, first := range map[string]any{"uniqueId": strings.ToLower(rand.Text()), "timeCreated": time.Now().UTC().Format(time.RFC3339), "diskState": "Unattached"} {
		props[k] = first
		if had[k] != nil {
			props[k] = had[k]
		}
	}
	for _, k := range []string{"managedBy", "nimbusNote"} {
		delete(body, k)
		if existing[k] != nil {
			body[k] = existing[k]
		}
	}
	return nil
}

// dataDisks are those a machine's body names.
func dataDisks(body map[string]any) (out []map[string]any) {
	for _, raw := range asList(objAt(body, "properties", "storageProfile")["dataDisks"]) {
		if d, ok := raw.(map[string]any); ok {
			out = append(out, d)
		}
	}
	return out
}

func diskID(d map[string]any) string { return str(objAt(d, "managedDisk")["id"]) }

// fillDataDisks checks the disks of a machine that is written, makes those that it
// asks for by size, and says of each what Azure says. The disks are held in
// vmPending, which has an entry for this write already, until it is stored.
func (s *Server) fillDataDisks(t target, body, existing map[string]any) *armError {
	storage, _ := objAt(body, "properties")["storageProfile"].(map[string]any)
	if storage == nil {
		return nil
	}
	had := dataDisks(existing)
	luns, seen, kept, fresh := map[int]bool{}, map[string]bool{}, []any{}, []*core.Resource{}
	s.nicMu.Lock()
	defer s.nicMu.Unlock()
	for _, d := range dataDisks(body) {
		if d["toBeDetached"] == true {
			continue
		}
		lun, ok := d["lun"].(float64)
		if !ok || lun < 0 || lun > 63 || lun != float64(int(lun)) || luns[int(lun)] {
			return &armError{400, "InvalidParameter", fmt.Sprintf("The value '%v' of parameter dataDisk.lun is invalid: each disk of a machine has a LUN of its own, from 0 to 63.", d["lun"])}
		}
		luns[int(lun)] = true
		id := diskID(d)
		var was map[string]any
		for _, h := range had {
			if refKey(diskID(h)) == refKey(id) || id == "" && str(d["name"]) != "" && eq(str(h["name"]), str(d["name"])) {
				was, id = h, diskID(h)
			}
		}
		how := str(d["createOption"])
		if was != nil {
			how = str(was["createOption"])
		} else if eq(how, "Empty") && id == "" {
			name := str(d["name"])
			if name == "" {
				name = fmt.Sprintf("%s_disk%d_%s", t.Name, int(lun)+1, strings.ToLower(rand.Text()))
				d["name"] = name
			}
			r, aerr := s.newDataDisk(t, name, d, body)
			if aerr != nil {
				return aerr
			}
			if aerr := s.mayUse(t, typeDisk+"/write", r.ID); aerr != nil {
				return aerr
			}
			fresh, id = append(fresh, r), r.ID
		} else if !eq(how, "Attach") {
			return &armError{400, "InvalidParameter", fmt.Sprintf("Nimbus attaches a disk that is there (Attach) or makes an empty one (Empty), and does not do '%s'.", how)}
		}
		if seen[refKey(id)] {
			return &armError{400, "InvalidParameter", fmt.Sprintf("The disk %s is named twice.", id)}
		}
		seen[refKey(id)] = true
		// One that is to go with the machine is deleted by whoever deletes that.
		if eq(str(d["deleteOption"]), "Delete") && !eq(str(was["deleteOption"]), "Delete") {
			if aerr := s.mayUse(t, typeDisk+"/delete", id); aerr != nil {
				return aerr
			}
		}
		size := gigabytes(d["diskSizeGB"])
		if len(fresh) == 0 || fresh[len(fresh)-1].ID != id {
			disk, err := s.store.Get(id)
			if err != nil || !eq(disk.Type, typeDisk) || disk.Deleting {
				return &armError{404, "ResourceNotFound", fmt.Sprintf("The Resource '%s' was not found.", id)}
			}
			id = disk.ID
			db := s.storedBody(id)
			if from := str(objAt(db, "properties", "creationData")["createOption"]); was == nil && from != "" && !eq(from, "Empty") {
				return &armError{400, "OperationNotAllowed", fmt.Sprintf("The disk %s was made with createOption %s, and Nimbus has nothing to fill it with. Only an Empty one can be attached.", disk.Name, from)}
			}
			owner := s.diskOwner(id)
			if owner == "" {
				owner = s.vmPending.holder(refKey(id), t.ID)
			}
			if owner == refKey(id) { // it is being deleted
				return &armError{404, "ResourceNotFound", fmt.Sprintf("The Resource '%s' was not found.", id)}
			}
			if owner != "" && !eq(owner, t.ID) {
				return &armError{409, "ConflictingUserInput", fmt.Sprintf("Disk '%s' cannot be attached as the disk is already owned by VM '%s'.", id, owner)}
			}
			if was == nil && !eq(disk.Location, str(body["location"])) && str(body["location"]) != "" {
				return &armError{400, "BadRequest", fmt.Sprintf("Disk %s is in %s, and the virtual machine is not.", id, disk.Location)}
			}
			size = gigabytes(objAt(db, "properties")["diskSizeGB"])
			d["name"] = disk.Name
			d["managedDisk"] = map[string]any{"id": id, "storageAccountType": objAt(db, "sku")["name"]}
		}
		d["diskSizeGB"], d["createOption"], d["toBeDetached"] = size, how, false
		for k, v := range map[string]any{"caching": "None", "deleteOption": "Detach"} {
			if d[k] == nil {
				d[k] = v
			}
		}
		kept = append(kept, d)
	}
	for id := range seen {
		s.vmPending[refKey(t.ID)].what = append(s.vmPending[refKey(t.ID)].what, id)
	}
	for _, r := range fresh {
		s.store.Put(r)
	}
	storage["dataDisks"] = kept
	return nil
}

// newDataDisk is a disk that a machine's write asks for by its size alone.
func (s *Server) newDataDisk(t target, name string, d, machine map[string]any) (*core.Resource, *armError) {
	group := t.ID[:strings.Index(strings.ToLower(t.ID), "/providers/")]
	id := group + "/providers/" + typeDisk + "/" + name
	if made, ok := parseTarget(id); !ok || made.Name != name || !eq(made.Type, typeDisk) {
		return nil, &armError{400, "InvalidParameter", fmt.Sprintf("'%s' cannot be the name of a disk.", name)}
	}
	if s.store.Exists(id) {
		return nil, &armError{409, "ConflictingUserInput", fmt.Sprintf("Disk %s already exists in the resource group. Attach it, or give another name.", name)}
	}
	sku := str(objAt(d, "managedDisk")["storageAccountType"])
	if sku == "" {
		sku = "Premium_LRS"
	}
	body := map[string]any{"id": id, "name": name, "type": typeDisk, "location": str(machine["location"]), "sku": map[string]any{"name": sku},
		"properties": map[string]any{"creationData": map[string]any{"createOption": "Empty"}, "diskSizeGB": d["diskSizeGB"], "provisioningState": "Succeeded"}}
	if aerr := fillDisk(body, nil); aerr != nil {
		return nil, aerr
	}
	d["managedDisk"] = map[string]any{"id": id, "storageAccountType": sku}
	raw, _ := json.Marshal(body)
	return &core.Resource{Cloud: "azure", ID: id, Type: typeDisk, Name: name, ParentID: group, Location: str(body["location"]),
		Backing: "real", Body: raw}, nil
}

// diskOwner is the machine that a disk is on, or "".
func (s *Server) diskOwner(id string) string {
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeVirtualMachine) }) {
		for _, d := range dataDisks(s.storedBody(r.ID)) {
			if refKey(diskID(d)) == refKey(id) {
				return r.ID
			}
		}
	}
	return ""
}

// tieDisks makes each disk say what the machines say.
func (s *Server) tieDisks() {
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeDisk) }) {
		owner, state, note := s.diskOwner(r.ID), "Unattached", ""
		if owner != "" {
			state, note = "Attached", s.vms.DiskNote(owner)
			if vmPower(s.storedBody(owner)) == powerDeallocated {
				state = "Reserved"
			}
		}
		_ = s.store.Update(r.ID, func(body map[string]any) error {
			props := objAt(body, "properties")
			if str(body["managedBy"]) == owner && str(props["diskState"]) == state && str(body["nimbusNote"]) == note {
				return errNoChange
			}
			props["diskState"] = state
			for k, v := range map[string]string{"managedBy": owner, "nimbusNote": note} {
				if delete(body, k); v != "" {
					body[k] = v
				}
			}
			return nil
		})
	}
}

// deleteDisksWith removes the disks that were to go with their machine, but for one
// that a lock or a deny assignment keeps. Who asked is not known here, as a machine may
// go in the background or after a restart, so nobody counts as let through.
func (s *Server) deleteDisksWith(machine map[string]any) {
	for _, d := range dataDisks(machine) {
		t, ok := parseTarget(diskID(d))
		body := s.storedBody(diskID(d))
		if !ok || body == nil || !eq(str(d["deleteOption"]), "Delete") {
			continue
		}
		if s.lockRefusal(t, http.MethodDelete) != nil || s.denialOf(nil, "", typeDisk+"/delete", t.ID, true) != nil {
			continue
		}
		if _, err := s.store.Delete(t.ID); err == nil {
			s.hookFor(typeDisk).AfterDelete(s, t, body)
		}
	}
}

// disksOf is what the engine is to give a machine.
func (s *Server) disksOf(id string) (out []vm.Disk) {
	for _, d := range dataDisks(s.storedBody(id)) {
		props := objAt(s.storedBody(diskID(d)), "properties")
		lun := gigabytes(d["lun"])
		if str(props["uniqueId"]) == "" {
			continue // a machine saved by an older Nimbus, whose disk was only a name
		}
		out = append(out, vm.Disk{ID: str(props["uniqueId"]), GB: gigabytes(props["diskSizeGB"]),
			Links: []string{fmt.Sprintf("disk/azure/scsi1/lun%d", lun), fmt.Sprintf("disk/azure/data/by-lun/%d", lun)}})
	}
	return out
}

func (s *Server) settleDisks(vmID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return s.vms.SettleDisks(ctx, vmID)
}

// finishDisks is for a restart: a machine may not have what was asked for just
// before Nimbus stopped. One that is unfinished gets them as it is finished.
func (s *Server) finishDisks(w work) {
	unfinished := map[string]bool{}
	for _, id := range w.unfinished {
		unfinished[strings.ToLower(id)] = true
	}
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typeVirtualMachine) && w.mine(r.ID) }) {
		if r.Deleting || unfinished[strings.ToLower(r.ID)] {
			continue
		}
		s.provisions.Add(1)
		go func() {
			defer s.provisions.Done()
			s.vmMu.Lock()
			defer s.vmMu.Unlock()
			if err := s.settleDisks(r.ID); err != nil {
				log.Printf("nimbus: %v", err)
			}
		}()
	}
	s.tieDisks()
}

// attachDetachDisks is POST .../virtualMachines/{n}/attachDetachDataDisks, which
// `az vm disk attach --disk-ids` and `detach --disk-ids` send.
func (s *Server) attachDetachDisks(w http.ResponseWriter, t target, asked map[string]any) bool {
	if !eq(t.Type, typeVirtualMachine+"/attachDetachDataDisks") {
		return false
	}
	r, err := s.store.Get(t.ID)
	if err != nil {
		return false
	}
	t.ID, t.Name = r.ID, r.Name
	refuse := func(aerr *armError) bool {
		writeError(w, aerr.Status, aerr.Code, "%s", aerr.Message)
		return true
	}
	if aerr := s.refuseWhileDeleting(t); aerr != nil {
		return refuse(aerr)
	}
	s.vmMu.Lock()
	defer s.vmMu.Unlock()
	existing, body := s.storedBody(t.ID), s.storedBody(t.ID)
	storage, _ := objAt(body, "properties")["storageProfile"].(map[string]any)
	if storage == nil {
		return refuse(&armError{409, "OperationNotAllowed", "The virtual machine has no storage profile."})
	}
	used := map[int]bool{}
	list := []any{}
	gone := map[string]bool{}
	for _, raw := range asList(asked["dataDisksToDetach"]) {
		d, _ := raw.(map[string]any)
		gone[refKey(str(d["diskId"]))] = true
	}
	for _, d := range dataDisks(body) {
		if gone[refKey(diskID(d))] {
			delete(gone, refKey(diskID(d)))
			continue
		}
		used[gigabytes(d["lun"])] = true
		list = append(list, d)
	}
	for id := range gone {
		return refuse(&armError{404, "ResourceNotFound", fmt.Sprintf("The disk %s is not attached to %s.", id, t.Name)})
	}
	for _, raw := range asList(asked["dataDisksToAttach"]) {
		d, _ := raw.(map[string]any)
		lun, said := d["lun"].(float64)
		for n := 0; !said; n++ {
			if !used[n] {
				lun, said = float64(n), true
			}
		}
		used[int(lun)] = true
		list = append(list, map[string]any{"lun": lun, "createOption": "Attach", "caching": d["caching"], "deleteOption": d["deleteOption"],
			"managedDisk": map[string]any{"id": str(d["diskId"])}})
	}
	storage["dataDisks"] = list
	if aerr := s.linkedRefusal(t, body, existing); aerr != nil {
		return refuse(aerr)
	}
	s.nicMu.Lock()
	s.vmPending.add(t.ID)
	s.nicMu.Unlock()
	defer s.releaseHold(&s.vmPending, t.ID)
	if aerr := s.fillDataDisks(t, body, existing); aerr != nil {
		return refuse(aerr)
	}
	_ = s.store.Update(t.ID, func(m map[string]any) error {
		objAt(m, "properties", "storageProfile")["dataDisks"] = storage["dataDisks"]
		return nil
	})
	err = s.settleDisks(t.ID)
	if err != nil { // the machine has what it had
		_ = s.store.Update(t.ID, func(m map[string]any) error {
			objAt(m, "properties", "storageProfile")["dataDisks"] = objAt(existing, "properties", "storageProfile")["dataDisks"]
			return nil
		})
		_ = s.settleDisks(t.ID)
	}
	s.tieDisks()
	if err != nil {
		return refuse(&armError{500, "InternalOperationError", err.Error()})
	}
	writeJSON(w, 200, storage)
	return true
}
