package gcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/vm"
)

// Persistent disks, as the data disks of an instance (Compute's REST pages for
// disks, diskTypes and instances, read 2026-12-29, and gcloud's generated client).
//
// Which disk is on which instance is written in the INSTANCE, in its disks[], each
// with a device name. What a disk says of it, users, is worked out as it is read.
//
// An instance that is a virtual machine (the metadata key nimbus-vm) has them, at
// /dev/disk/by-id/google-{device name} as in Google's images. To one that is a
// container a disk is attached in name only, and says so (nimbusNote).
//
// Left out: snapshots, and so a disk made from one or from another disk; regional
// disks; any difference that a type or its IOPS would make; and what a local SSD
// holds. The disk an instance starts from is a record only where somebody made it
// with disks.insert: it then says which system and how large, and what is written
// to it stays with the instance.

const TypeDisk = "compute.googleapis.com/Disk"

// diskIDField is what the engine knows a disk by. A name can be used again, and
// the next disk of that name is another one.
const diskIDField = "nimbusDisk"

// diskTypes are the default sizes in GB, which gcloud has for most of them.
var diskTypes = map[string]int{
	"pd-standard": 500, "pd-balanced": 100, "pd-ssd": 100, "pd-extreme": 1000,
	"hyperdisk-balanced": 100, "hyperdisk-balanced-high-availability": 100, "hyperdisk-extreme": 1000,
	"hyperdisk-ml": 100, "hyperdisk-throughput": 2048, "local-ssd": 375,
}

// deviceName is what the name of a disk in an instance may be: it becomes a file
// under /dev.
var deviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)

// wholeGB is a size as a client sends it: a decimal string, or a number.
func wholeGB(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		gb, _ := strconv.Atoi(n)
		return gb
	}
	return 0
}

// fillDisk is a disk's create. The caller holds addrMu.
func (s *Server) fillDisk(scope string, body map[string]any) *apiError {
	link := str(body["selfLink"])
	for _, from := range []string{"sourceSnapshot", "sourceDisk", "sourceInstantSnapshot", "sourceStorageObject", "sourceMachineImage"} {
		if str(body[from]) != "" {
			return badRequest("Nimbus has no snapshots and copies no disks, so %s cannot be used. A disk is empty, or made of an image to start an instance from.", from)
		}
	}
	typ := lastSegment(str(body["type"]))
	if typ == "" {
		typ = "pd-standard"
	}
	size, known := diskTypes[typ]
	if !known || typ == "local-ssd" {
		return badRequest("Invalid value for field 'resource.type': '%s'. There is no such type of disk.", str(body["type"]))
	}
	if img := str(body["sourceImage"]); img != "" {
		body["sourceImage"], size = s.linkFor(img), 10
	}
	if body["sizeGb"] != nil {
		size = wholeGB(body["sizeGb"])
	}
	if size < 1 || size > 65536 {
		return badRequest("Invalid value for field 'resource.sizeGb': '%v'. It must be from 1 to 65536.", body["sizeGb"])
	}
	if len(s.diskUsers(link)) > 0 { // the one an instance of that name starts from
		return alreadyExists("disks/"+str(body["name"]), s.cfg.ProjectID)
	}
	for _, k := range []string{"users", "lastAttachTimestamp", "lastDetachTimestamp", "nimbusNote"} {
		delete(body, k)
	}
	body["sizeGb"], body["status"] = strconv.Itoa(size), "READY"
	body["type"] = s.computeLink(scope, "diskTypes", typ)
	body["zone"] = s.computeProjectLink() + "/" + scope
	body["physicalBlockSizeBytes"] = orDefault(body["physicalBlockSizeBytes"], "4096")
	body["labelFingerprint"] = labelsFingerprint(link, mapOf(body["labels"]))
	body[diskIDField] = rand.Text()
	return nil
}

// disksIn are the disks an instance's body names.
func disksIn(body map[string]any) (out []map[string]any) {
	list, _ := body["disks"].([]any)
	for _, raw := range list {
		if d := mapOf(raw); d != nil {
			out = append(out, d)
		}
	}
	return out
}

// storedDisk is a disk's record, or nil.
func (s *Server) storedDisk(link string) map[string]any {
	r, err := s.store.Get(link)
	if err != nil || r.Type != TypeDisk {
		return nil
	}
	return bodyOf(r)
}

// diskUse is an instance that has a disk.
type diskUse struct {
	instance string
	readOnly bool
}

func (s *Server) diskUsers(link string) []diskUse {
	return usersOfDisk(link, s.store.List(func(r *core.Resource) bool { return r.Type == TypeInstance }))
}

func usersOfDisk(link string, all []*core.Resource) (out []diskUse) {
	for _, r := range all {
		if r.Type != TypeInstance {
			continue
		}
		for _, d := range disksIn(bodyOf(r)) {
			if strings.EqualFold(str(d["source"]), link) {
				out = append(out, diskUse{r.ID, str(d["mode"]) == "READ_ONLY"})
			}
		}
	}
	return out
}

// viewDisk adds what a disk says of the instances that have it.
func (s *Server) viewDisk(link string, body map[string]any) {
	users := []any{}
	for _, u := range s.diskUsers(link) {
		users = append(users, u.instance)
		if note := s.vms.DiskNote(u.instance); note != "" {
			body["nimbusNote"] = note
		}
	}
	if len(users) > 0 {
		body["users"] = users
	}
}

// fillAttached says of one disk of an instance what Compute says. Others are the
// instance's other disks.
func fillAttached(d map[string]any, others []map[string]any) *apiError {
	d["kind"] = "compute#attachedDisk"
	d["type"], d["interface"] = orDefault(d["type"], "PERSISTENT"), orDefault(d["interface"], "SCSI")
	d["mode"], d["autoDelete"] = orDefault(d["mode"], "READ_WRITE"), orDefault(d["autoDelete"], false)
	if m := str(d["mode"]); m != "READ_WRITE" && m != "READ_ONLY" {
		return badRequest("Invalid value for field 'mode': '%s'. It is READ_WRITE or READ_ONLY.", m)
	}
	if typ := str(d["type"]); typ != "PERSISTENT" && typ != "SCRATCH" {
		return badRequest("Invalid value for field 'type': '%s'. It is PERSISTENT or SCRATCH.", typ)
	}
	if aerr := mayGoWithIt(d, d["autoDelete"] == true); aerr != nil {
		return aerr
	}
	taken, index := map[string]bool{}, 0
	for _, o := range others {
		taken[str(o["deviceName"])] = true
		index = max(index, wholeGB(o["index"])+1)
	}
	d["index"] = index
	if str(d["deviceName"]) == "" {
		n := index
		for taken[fmt.Sprintf("persistent-disk-%d", n)] {
			n++
		}
		d["deviceName"] = fmt.Sprintf("persistent-disk-%d", n)
	}
	if name := str(d["deviceName"]); taken[name] || !deviceName.MatchString(name) {
		return badRequest("Invalid value for field 'deviceName': '%s'. Each disk of an instance has a name of its own, of letters, digits, '_', '.' and '-'.", name)
	}
	return nil
}

// mayGoWithIt refuses to delete a disk with an instance that may only read it: the
// right to read one (compute.disks.useReadOnly) is not one to delete it.
func mayGoWithIt(d map[string]any, autoDelete bool) *apiError {
	if autoDelete && str(d["mode"]) == "READ_ONLY" {
		return badRequest("A disk that is attached READ_ONLY cannot be deleted with its instance. (Nimbus's wording.)")
	}
	return nil
}

// useDisk checks that an instance can have the disk that is d's source. The caller
// holds addrMu until the instance is stored, so that two do not get one disk.
func (s *Server) useDisk(d map[string]any, scope, instance string, others []map[string]any) *apiError {
	link := s.linkFor(str(d["source"]))
	disk := s.storedDisk(link)
	if disk == nil {
		return notFound("The resource '%s' was not found", relativeName(link))
	}
	if !strings.HasSuffix(str(disk["zone"]), "/"+scope) {
		return badRequest("The disk '%s' is not in %s, where the instance is.", relativeName(link), scope)
	}
	for _, o := range others {
		if strings.EqualFold(str(o["source"]), link) {
			return badRequest("The disk '%s' is attached to the instance already.", relativeName(link))
		}
	}
	for _, u := range s.diskUsers(link) {
		if u.instance != instance && !(u.readOnly && str(d["mode"]) == "READ_ONLY") {
			return errorf(http.StatusBadRequest, "resourceInUseByAnotherResource", "FAILED_PRECONDITION",
				"The disk resource '%s' is already being used by '%s'", relativeName(link), relativeName(u.instance))
		}
	}
	d["source"], d["diskSizeGb"] = link, disk["sizeGb"]
	return nil
}

// bootDisk is which of a new instance's disks it starts from: the one that says so,
// or the first. What a create needs permission for is asked by it as well.
func bootDisk(disks []map[string]any) int {
	return max(0, slices.IndexFunc(disks, func(d map[string]any) bool { return d["boot"] == true }))
}

// fillInstanceDisks is for an instance's create. It makes the disks that the
// create asks for, but for the one to start from. The caller holds addrMu and
// stores the instance next.
func (s *Server) fillInstanceDisks(body map[string]any, scope, name, link string) *apiError {
	disks, fresh := disksIn(body), map[string]map[string]any{}
	boot := bootDisk(disks)
	for i, d := range disks {
		if d["boot"] == true && i != boot {
			return badRequest("Invalid value for field 'resource.disks': an instance starts from one disk, and more than one has boot set.")
		}
		d["boot"] = i == boot
		if aerr := fillAttached(d, disks[:i]); aerr != nil {
			return aerr
		}
		params := mapOf(d["initializeParams"])
		switch {
		case str(d["type"]) == "SCRATCH" && (i == boot || str(d["source"]) != ""):
			return badRequest("Invalid value for field 'resource.disks[%d]': a SCRATCH disk has no source and nothing starts from it.", i)
		case str(d["type"]) == "SCRATCH":
			continue // a local SSD
		case params != nil && str(d["source"]) != "":
			return badRequest("A disk has a source or initializeParams, and not both.")
		case params == nil && (i != boot || str(d["source"]) != ""):
			if aerr := s.useDisk(d, scope, link, disks[:i]); aerr != nil {
				return aerr
			}
			if img := s.storedDisk(str(d["source"]))["sourceImage"]; i == boot && img != nil {
				d["sourceImage"] = img // which says what it runs
			}
			continue
		case params == nil:
			params = map[string]any{}
		}

		diskName := str(params["diskName"])
		if diskName == "" && i == boot {
			diskName = name
		} else if diskName == "" {
			diskName = fmt.Sprintf("%s-%d", name, i)
		}
		source := s.computeLink(scope, "disks", diskName)
		if s.store.Exists(source) || fresh[source] != nil || len(s.diskUsers(source)) > 0 {
			return alreadyExists("disks/"+diskName, s.cfg.ProjectID)
		}
		if img := str(params["sourceImage"]); img != "" && i != boot {
			return badRequest("Nimbus has nothing to fill a data disk with: only the disk an instance starts from can be made of an image. (Nimbus's wording.)")
		} else if img != "" {
			params["sourceImage"] = s.linkFor(img)
		}
		typ := lastSegment(str(params["diskType"]))
		if typ == "" {
			typ = map[bool]string{true: "pd-balanced", false: "pd-standard"}[i == boot]
		}
		params["diskType"] = s.computeLink(scope, "diskTypes", typ)
		params["diskSizeGb"] = orDefault(params["diskSizeGb"], d["diskSizeGb"])
		if i == boot {
			params["diskSizeGb"] = orDefault(params["diskSizeGb"], "10")
		} else {
			made := map[string]any{"kind": "compute#disk", "name": diskName, "selfLink": source, "id": numericID(source), "creationTimestamp": timestamp()}
			for as, from := range map[string]string{"type": "diskType", "sizeGb": "diskSizeGb", "labels": "labels", "description": "description", "sourceSnapshot": "sourceSnapshot"} {
				if v := params[from]; v != nil {
					made[as] = v
				}
			}
			if aerr := s.fillDisk(scope, made); aerr != nil {
				return aerr
			}
			fresh[source], params["diskSizeGb"] = made, made["sizeGb"]
		}
		d["source"], d["diskSizeGb"] = source, params["diskSizeGb"]
	}
	for source, made := range fresh {
		if aerr := s.putCompute(kindFor("disks"), source, str(made["name"]), scope, made); aerr != nil {
			return aerr
		}
	}
	return nil
}

// rootGBOf is the size of the disk that an instance starts from.
func rootGBOf(body map[string]any) int {
	for _, d := range disksIn(body) {
		if d["boot"] == true {
			return wholeGB(d["diskSizeGb"])
		}
	}
	return 0
}

// disksOf is what the engine is to give an instance.
func (s *Server) disksOf(link string) (out []vm.Disk) {
	for _, d := range disksIn(s.storedInstance(link)) {
		disk := s.storedDisk(str(d["source"]))
		if id := str(disk[diskIDField]); id != "" && d["boot"] != true {
			name := str(d["deviceName"])
			out = append(out, vm.Disk{ID: id, GB: wholeGB(disk["sizeGb"]), ReadOnly: str(d["mode"]) == "READ_ONLY",
				Links: []string{"disk/by-id/google-" + name, "disk/by-id/scsi-0Google_PersistentDisk_" + name}})
		}
	}
	return out
}

func (s *Server) settleDisks(instance string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return s.vms.SettleDisks(ctx, instance)
}

// changeDisks is attachDisk, detachDisk and setDiskAutoDelete. The first two are
// written down at once and carried out in the background, one instance at a time;
// where the machine does not take it, the instance has what it had.
func (s *Server) changeDisks(w http.ResponseWriter, r *http.Request, scope, name, verb string) string {
	link := s.instanceLink(scope, name)
	q := r.URL.Query()
	device := q.Get("deviceName")
	var asked map[string]any
	if verb == "attachDisk" {
		if err := readJSON(r, &asked); err != nil || asked == nil {
			writeError(w, badRequest("reading the disk: %v", err))
			return "bad attachDisk"
		}
		exactNames(asked)
		if asked["boot"] == true || asked["initializeParams"] != nil || str(asked["type"]) == "SCRATCH" {
			writeError(w, badRequest("Nimbus attaches a disk that there is, as a data disk. (Nimbus's wording.)"))
			return "attachDisk refused"
		}
	}
	s.addrMu.Lock()
	aerr := func() *apiError {
		defer s.addrMu.Unlock()
		body := s.storedInstance(link)
		if body == nil || !s.store.Wanted(link) {
			return notFound("The resource '%s' was not found", link)
		}
		disks := disksIn(body)
		if verb == "attachDisk" {
			if aerr := fillAttached(asked, disks); aerr != nil {
				return aerr
			}
			if aerr := s.useDisk(asked, scope, link, disks); aerr != nil {
				return aerr
			}
			return s.updateDisks(link, func(list []any) []any { return append(list, asked) })
		}
		for _, d := range disks {
			if str(d["deviceName"]) != device || device == "" {
				continue
			}
			if verb == "setDiskAutoDelete" {
				on, err := strconv.ParseBool(q.Get("autoDelete"))
				if err != nil {
					return badRequest("Invalid value for 'autoDelete': '%s'.", q.Get("autoDelete"))
				}
				if aerr := mayGoWithIt(d, on); aerr != nil {
					return aerr
				}
				return s.updateDisks(link, func(list []any) []any {
					for _, raw := range list {
						if o := mapOf(raw); str(o["deviceName"]) == device {
							o["autoDelete"] = on
						}
					}
					return list
				})
			}
			if d["boot"] == true {
				return badRequest("Nimbus cannot take the disk that %s starts from out of it. (Nimbus's wording.)", name)
			}
			asked = d
			return s.updateDisks(link, func(list []any) []any { return withoutDevice(list, device) })
		}
		return badRequest("No attached disk found with device name '%s'.", device)
	}()
	if aerr != nil {
		writeError(w, aerr)
		return "instance " + name + " " + verb + ": " + aerr.Message
	}
	if verb == "setDiskAutoDelete" {
		writeJSON(w, http.StatusOK, s.newOperation(scope, verb, link))
		return "instance " + name + " " + verb
	}
	op := s.newPendingOperation(scope, verb, link)
	s.background(func() {
		s.vmMu.Lock()
		defer s.vmMu.Unlock()
		err := s.settleDisks(link)
		if err != nil {
			s.undoDisk(scope, link, verb, asked)
		}
		s.operations.finish(op.SelfLink, err)
	})
	writeJSON(w, http.StatusOK, op)
	return "instance " + name + " " + verb
}

// undoDisk gives an instance back the disks it had. vmMu is held.
func (s *Server) undoDisk(scope, link, verb string, d map[string]any) {
	device := str(d["deviceName"])
	s.addrMu.Lock()
	if verb == "attachDisk" {
		_ = s.updateDisks(link, func(list []any) []any { return withoutDevice(list, device) })
	} else if s.useDisk(d, scope, link, disksIn(s.storedInstance(link))) == nil { // unless another has it by now
		_ = s.updateDisks(link, func(list []any) []any { return append(list, d) })
	}
	s.addrMu.Unlock()
	if err := s.settleDisks(link); err != nil {
		log.Printf("nimbus: %v", err)
	}
}

func withoutDevice(list []any, device string) []any {
	kept := []any{}
	for _, raw := range list {
		if str(mapOf(raw)["deviceName"]) != device {
			kept = append(kept, raw)
		}
	}
	return kept
}

func (s *Server) updateDisks(link string, change func([]any) []any) *apiError {
	if err := s.store.Update(link, func(body map[string]any) error {
		list, _ := body["disks"].([]any)
		body["disks"] = change(list)
		return nil
	}); err != nil {
		return internalError(err)
	}
	return nil
}

// resizeDisk is POST .../disks/{d}/resize, and a PATCH that says sizeGb.
func (s *Server) resizeDisk(w http.ResponseWriter, scope, name string, to int) string {
	link := s.computeLink(scope, "disks", name)
	for _, u := range s.diskUsers(link) {
		if m := s.vms.Get(u.instance); u.readOnly && m != nil && m.System != "" {
			writeError(w, badRequest("Nimbus cannot make a disk larger while a virtual machine has it READ_ONLY: detach it from '%s' first. (Nimbus's wording.)", relativeName(u.instance)))
			return "disk " + name + " resize refused"
		}
	}
	var refused *apiError
	err := s.store.Update(link, func(body map[string]any) error {
		if was := wholeGB(body["sizeGb"]); to <= was || to > 65536 {
			refused = badRequest("Invalid value for field 'sizeGb': '%d'. A disk can only be made larger: this one has %d GB, and 65536 is the most.", to, was)
			return errors.New("refused")
		}
		body["sizeGb"] = strconv.Itoa(to)
		return nil
	})
	if refused == nil && err != nil {
		refused = notFound("The resource '%s' was not found", relativeName(link))
	}
	if refused != nil {
		writeError(w, refused)
		return "disk " + name + " resize: " + refused.Message
	}
	op := s.newPendingOperation(scope, "resizeDisk", link)
	s.background(func() {
		s.vmMu.Lock()
		defer s.vmMu.Unlock()
		var failed error
		for _, u := range s.diskUsers(link) {
			_ = s.updateDisks(u.instance, func(list []any) []any {
				for _, raw := range list {
					if d := mapOf(raw); strings.EqualFold(str(d["source"]), link) {
						d["diskSizeGb"] = strconv.Itoa(to)
					}
				}
				return list
			})
			if err := s.settleDisks(u.instance); err != nil {
				failed = err
			}
		}
		s.operations.finish(op.SelfLink, failed)
	})
	writeJSON(w, http.StatusOK, op)
	return "disk " + name + " resize"
}

// patchDisk is disks.update: "The update is performed only on selected fields
// included as part of update-mask", which a client may also call paths.
func (s *Server) patchDisk(w http.ResponseWriter, r *http.Request, kind *computeKind, scope, name string) string {
	var patch map[string]any
	if err := json.Unmarshal(peekBody(r), &patch); err != nil {
		writeError(w, badRequest("%v", err))
		return "disk patch: bad body"
	}
	exactNames(patch)
	q := r.URL.Query()
	fields := strings.Trim(strings.Join(append(q["paths"], q["updateMask"]...), ","), ",")
	mask := maskFields(fields)
	size := patch["sizeGb"] != nil && mask.allows("sizeGb")
	for field := range patch {
		if !mask.allows(field) || field == "name" {
			continue
		}
		if field != "provisionedIops" && field != "provisionedThroughput" && field != "sizeGb" || size && field != "sizeGb" {
			writeError(w, badRequest("Nimbus updates a disk's provisionedIops and provisionedThroughput, or its sizeGb alone, and not %s. (Nimbus's wording.)", field))
			return "disk patch: " + field
		}
	}
	if size {
		return s.resizeDisk(w, scope, name, wholeGB(patch["sizeGb"]))
	}
	// What was checked is what is written, however often the mask was given.
	for field := range patch {
		if !mask.allows(field) || field == "name" {
			delete(patch, field)
		}
	}
	raw, _ := json.Marshal(patch)
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
	q.Del("paths")
	q.Del("updateMask")
	if fields != "" {
		q.Set("updateMask", fields)
	}
	r.URL.RawQuery = q.Encode()
	return s.patchCompute(w, r, kind, scope, name)
}

// dropDisks removes what was written to disks whose records are gone.
func (s *Server) dropDisks(ids ...string) {
	s.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := s.vms.DeleteDisk(ctx, ids...); err != nil {
			log.Printf("nimbus: what was on a deleted disk is still there: %v", err)
		}
	})
}

// deleteDisksWith removes the disks that were to go with their instance, unless
// another has them too.
func (s *Server) deleteDisksWith(link string, instance map[string]any) {
	s.addrMu.Lock()
	defer s.addrMu.Unlock()
	for _, d := range disksIn(instance) {
		source := str(d["source"])
		disk := s.storedDisk(source)
		if disk == nil || d["autoDelete"] != true || str(d["mode"]) == "READ_ONLY" {
			continue
		}
		shared := false
		for _, u := range s.diskUsers(source) {
			shared = shared || u.instance != link
		}
		if !shared {
			_, _ = s.store.Delete(source)
			s.dropDisks(str(disk[diskIDField]))
		}
	}
}

// finishDisks is for a restart: a machine may not have what was asked for just
// before Nimbus stopped. One that is unfinished gets them as it is finished.
func (s *Server) finishDisks(w work) {
	for _, r := range s.store.List(func(r *core.Resource) bool { return r.Type == TypeInstance && w.mine(r.ID) && !r.Deleting }) {
		if w.instances[r.ID] != "" {
			continue
		}
		s.background(func() {
			s.vmMu.Lock()
			defer s.vmMu.Unlock()
			if err := s.settleDisks(r.ID); err != nil {
				log.Printf("nimbus: %v", err)
			}
		})
	}
}

// serveDiskTypes is the catalogue. rest is what follows `diskTypes`.
func (s *Server) serveDiskTypes(w http.ResponseWriter, r *http.Request, scope string, rest []string) string {
	if r.Method != http.MethodGet || len(rest) > 1 || !strings.HasPrefix(scope, "zones/") {
		writeError(w, notFound("Nimbus does not implement %s %s yet", r.Method, r.URL.Path))
		return "compute diskTypes"
	}
	if len(rest) == 1 {
		if diskTypes[rest[0]] == 0 {
			writeError(w, notFound("The resource 'projects/%s/%s/diskTypes/%s' was not found", s.cfg.ProjectID, scope, rest[0]))
			return "no such disk type"
		}
		writeJSON(w, http.StatusOK, s.diskType(scope, rest[0]))
		return ""
	}
	at := "projects/" + s.cfg.ProjectID + "/" + scope + "/diskTypes"
	return s.answerList(w, r, s.diskTypeRows(scope), "compute#diskType", at, s.base()+"/compute/v1/"+at)
}

func (s *Server) diskType(scope, name string) map[string]any {
	link := s.computeLink(scope, "diskTypes", name)
	return map[string]any{"kind": "compute#diskType", "id": numericID(link), "name": name, "description": name, "selfLink": link,
		"defaultDiskSizeGb": strconv.Itoa(diskTypes[name]), "zone": s.computeProjectLink() + "/" + scope}
}

func (s *Server) diskTypeRows(scope string) (rows []listRow) {
	for name := range diskTypes {
		raw, _ := json.Marshal(s.diskType(scope, name))
		rows = append(rows, listRow{scope: scope, name: name, body: raw})
	}
	return rows
}
