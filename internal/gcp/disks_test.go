package gcp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/vm/vmtest"
)

// diskServer has two instances, one and two, that are virtual machines or not.
func diskServer(t *testing.T, machines bool) (*Server, *docker.Fake, *atomic.Bool) {
	t.Helper()
	s, f := instanceServer(t)
	s.vms.SetMachines(vmtest.Machines(t, f))
	f.Images["ubuntu:24.04"] = true
	broken := new(atomic.Bool)
	f.ExecStreamFunc = func(_ string, cmd []string, in io.Reader, _, _ io.Writer) int {
		_, _ = io.Copy(io.Discard, in)
		if broken.Load() && strings.Contains(strings.Join(cmd, " "), "device_add") {
			return 1
		}
		return 0
	}
	makeInstanceNetwork(t, s)
	for _, name := range []string{"one", "two"} {
		must(t, s, "POST", zonePath+"/instances", diskInstance(name, machines))
		waitForInstanceStatus(t, s, name, "RUNNING")
	}
	return s, f, broken
}

func diskInstance(name string, machine bool, disks ...string) string {
	items := ""
	if machine {
		items = `{"key": "nimbus-vm", "value": "true"}`
	}
	list := append([]string{`{"boot": true, "autoDelete": true, "initializeParams": {"sourceImage": "projects/ubuntu-os-cloud/global/images/ubuntu-2404-lts", "diskType": "zones/us-central1-a/diskTypes/pd-ssd", "diskSizeGb": "20"}}`}, disks...)
	return fmt.Sprintf(`{"name": %q, "disks": [%s], "metadata": {"items": [%s]}, "networkInterfaces": [{"subnetwork": "projects/nimbus-local/regions/us-central1/subnetworks/nodes"}]}`,
		name, strings.Join(list, ","), items)
}

func refusedBy(t *testing.T, s *Server, code int, reason, method, path, body string) {
	t.Helper()
	rec, doc := call(t, s, method, path, body)
	list, _ := mapOf(doc["error"])["errors"].([]any)
	if rec.Code != code || len(list) == 0 || str(mapOf(list[0])["reason"]) != reason {
		t.Errorf("%s %s %s: %d %s, want %d %s", method, path, body, rec.Code, rec.Body, code, reason)
	}
}

func TestAPersistentDiskGoesWhereItIsAttached(t *testing.T) {
	s, _, broken := diskServer(t, true)
	disks := zonePath + "/disks"
	disk := s.computeLink("zones/us-central1-a", "disks", "data")
	one, two := s.instanceLink("zones/us-central1-a", "one"), s.instanceLink("zones/us-central1-a", "two")
	do := func(path, body string) map[string]any {
		t.Helper()
		op := must(t, s, "POST", zonePath+path, body)
		s.waitForStarts()
		return must(t, s, "GET", strings.TrimPrefix(str(op["selfLink"]), s.base()), "")
	}
	says := func(size string, users ...any) string {
		t.Helper()
		d := must(t, s, "GET", disks+"/data", "")
		if d["sizeGb"] != size || fmt.Sprint(d["users"]) != fmt.Sprint(anyList(users)) || d["nimbusNote"] != nil || d["status"] != "READY" {
			t.Errorf("the disk says %v", d)
		}
		return str(d[diskIDField])
	}

	must(t, s, "POST", disks, `{"name": "data", "sizeGb": "10", "type": "projects/nimbus-local/zones/us-central1-a/diskTypes/pd-ssd", "users": ["me"], "nimbusDisk": "mine"}`)
	first := says("10")
	if first == "mine" {
		t.Error("a client says which file its disk is")
	}
	attach := `{"source": "projects/nimbus-local/zones/us-central1-a/disks/data", "deviceName": "data"}`
	do("/instances/one/attachDisk", attach)
	says("10", one)
	if d := s.disksOf(one); len(d) != 1 || d[0].ID != first || d[0].GB != 10 || d[0].ReadOnly || strings.Join(d[0].Links, " ") != "disk/by-id/google-data disk/by-id/scsi-0Google_PersistentDisk_data" {
		t.Errorf("%+v", d)
	}
	if d := disksIn(s.storedInstance(one)); len(d) != 2 || d[0]["deviceName"] != "persistent-disk-0" || d[1]["source"] != disk || d[1]["mode"] != "READ_WRITE" || d[1]["autoDelete"] != false || d[1]["index"] != float64(1) {
		t.Error(d)
	}
	refusedBy(t, s, 400, "resourceInUseByAnotherResource", "POST", zonePath+"/instances/two/attachDisk", attach)
	refusedBy(t, s, 400, "resourceInUseByAnotherResource", "POST", zonePath+"/instances", diskInstance("three", true, attach))
	refusedBy(t, s, 400, "resourceInUseByAnotherResource", "DELETE", disks+"/data", "")
	refusedBy(t, s, 400, "invalid", "POST", zonePath+"/instances/one/attachDisk", attach)

	// Larger while it is in use, and never smaller.
	do("/disks/data/resize", `{"sizeGb": "20"}`)
	if says("20", one) != first || s.disksOf(one)[0].GB != 20 || disksIn(s.storedInstance(one))[1]["diskSizeGb"] != "20" {
		t.Error("it did not grow")
	}
	for _, size := range []string{"20", "5", "0", "x"} {
		refusedBy(t, s, 400, "invalid", "POST", disks+"/data/resize", `{"sizeGb": "`+size+`"}`)
	}
	refusedBy(t, s, 400, "invalid", "PATCH", disks+"/data?paths=nimbusDisk", `{"nimbusDisk": "x"}`)
	must(t, s, "PATCH", disks+"/data?paths=provisionedIops", `{"provisionedIops": "3000", "sizeGb": "1"}`)
	for _, q := range []string{"updateMask=&updateMask=provisionedIops", "updateMask=provisionedIops&updateMask=&paths=", "updateMask=,&paths=provisionedIops", "paths=&updateMask=provisionedIops"} {
		must(t, s, "PATCH", disks+"/data?"+q, `{"provisionedIops": "3000", "nimbusDisk": "x", "status": "x", "sizeGb": "1"}`)
		if d := s.storedDisk(disk); d[diskIDField] != first || d["status"] != "READY" {
			t.Error(q, d)
		}
	}
	if d := s.storedDisk(disk); d["provisionedIops"] != "3000" || d["sizeGb"] != "20" {
		t.Error(d)
	}

	// What the machine does not do is not said to be done.
	broken.Store(true)
	if op := do("/instances/one/detachDisk?deviceName=data", ""); op["error"] == nil {
		t.Error(op)
	}
	says("20", one)
	must(t, s, "POST", disks, `{"name": "more", "sizeGb": "1"}`)
	if op := do("/instances/one/attachDisk", `{"source": "zones/us-central1-a/disks/more"}`); op["error"] == nil || len(s.disksOf(one)) != 1 {
		t.Error(op)
	}
	broken.Store(false)
	do("/instances/one/detachDisk?deviceName=data", "")
	says("20")
	refusedBy(t, s, 400, "invalid", "POST", zonePath+"/instances/one/detachDisk?deviceName=data", "")
	refusedBy(t, s, 400, "invalid", "POST", zonePath+"/instances/one/detachDisk?deviceName=persistent-disk-0", "")

	// Two may read one disk, and neither writes to it.
	reads := strings.Replace(attach, "{", `{"mode": "READ_ONLY", `, 1)
	do("/instances/one/attachDisk", reads)
	do("/instances/two/attachDisk", reads)
	says("20", one, two)
	refusedBy(t, s, 400, "invalid", "POST", disks+"/data/resize", `{"sizeGb": "30"}`) // QEMU cannot
	if !s.disksOf(two)[0].ReadOnly {
		t.Error("it can write to it")
	}
	refusedBy(t, s, 400, "invalid", "POST", zonePath+"/instances/two/setDiskAutoDelete?deviceName=data&autoDelete=true", "")
	do("/instances/two/detachDisk?deviceName=data", "")
	do("/instances/one/detachDisk?deviceName=data", "")
	do("/instances/one/attachDisk", attach)
	refusedBy(t, s, 400, "resourceInUseByAnotherResource", "POST", zonePath+"/instances/two/attachDisk", attach)

	// It goes with its instance once that is asked for.
	do("/instances/one/setDiskAutoDelete?deviceName=data&autoDelete=true", "")
	must(t, s, "DELETE", zonePath+"/instances/one", "")
	refusedBy(t, s, 404, "notFound", "GET", disks+"/data", "")
	s.waitForStarts()
	must(t, s, "POST", disks, `{"name": "data"}`)
	if says("500") == first {
		t.Error("another disk of the same name is taken for the one that was there")
	}
	must(t, s, "DELETE", disks+"/data", "")
	s.waitForStarts()
}

func anyList(v []any) any {
	if len(v) == 0 {
		return nil
	}
	return v
}

func TestAnInstanceIsMadeWithItsDisks(t *testing.T) {
	s, _, _ := diskServer(t, true)
	zone := "zones/us-central1-a"
	three := s.instanceLink(zone, "three")
	must(t, s, "POST", zonePath+"/disks", `{"name": "kept", "sizeGb": 7}`)
	made := `{"autoDelete": true, "initializeParams": {"diskName": "made", "diskSizeGb": "4", "labels": {"a": "b"}}}`
	must(t, s, "POST", zonePath+"/instances", diskInstance("three", true, `{"source": "zones/us-central1-a/disks/kept"}`, made, `{"type": "SCRATCH", "initializeParams": {"diskType": "zones/us-central1-a/diskTypes/local-ssd"}}`))
	waitForInstanceStatus(t, s, "three", "RUNNING")
	got := disksIn(s.storedInstance(three))
	if params := mapOf(got[0]["initializeParams"]); lastSegment(str(params["diskType"])) != "pd-ssd" || got[0]["diskSizeGb"] != "20" || rootGBOf(s.storedInstance(three)) != 20 {
		t.Error("the disk it starts from:", got[0])
	}
	if d := s.storedDisk(s.computeLink(zone, "disks", "made")); d["sizeGb"] != "4" || mapOf(d["labels"])["a"] != "b" || lastSegment(str(d["type"])) != "pd-standard" {
		t.Error(d)
	}
	if d := s.disksOf(three); len(d) != 2 || d[0].GB != 7 || d[1].GB != 4 {
		t.Errorf("%+v", d)
	}

	for body, reason := range map[string]string{
		`{"source": "zones/us-central1-a/disks/none"}`:                                                                           "notFound",
		`{"source": "zones/us-central1-b/disks/kept"}`:                                                                           "notFound",
		`{"initializeParams": {"diskName": "made"}}`:                                                                             "alreadyExists",
		`{"initializeParams": {"diskName": "three"}}`:                                                                            "alreadyExists", // another's to start from
		`{"initializeParams": {"sourceImage": "x/y"}}`:                                                                           "invalid",
		`{"initializeParams": {"sourceSnapshot": "global/snapshots/x"}}`:                                                         "invalid",
		`{"initializeParams": {}, "source": "zones/us-central1-a/disks/kept"}`:                                                   "invalid",
		`{"initializeParams": {}, "deviceName": "../x"}`:                                                                         "invalid",
		`{"initializeParams": {}, "deviceName": "a b"}`:                                                                          "invalid",
		`{"boot": true, "initializeParams": {"diskName": "a"}}`:                                                                  "invalid",
		`{"type": "SCRATCH", "source": "zones/us-central1-a/disks/made", "autoDelete": true}`:                                    "invalid",
		`{"type": "Scratch", "initializeParams": {}}`:                                                                            "invalid",
		`{"source": "zones/us-central1-a/disks/kept", "mode": "READ_ONLY", "autoDelete": true}`:                                  "invalid",
		`{"initializeParams": {}, "mode": "WRITE"}`:                                                                              "invalid",
		`{"initializeParams": {"diskName": "a"}, "deviceName": "a"}, {"initializeParams": {"diskName": "b"}, "deviceName": "a"}`: "invalid",
		`{"initializeParams": {"diskName": "a"}}, {"initializeParams": {"diskName": "a"}}`:                                       "alreadyExists",
		`{"initializeParams": {"diskName": "a", "diskType": "zones/us-central1-a/diskTypes/none"}}`:                              "invalid",
	} {
		code := map[string]int{"notFound": 404, "alreadyExists": 409, "invalid": 400}[reason]
		refusedBy(t, s, code, reason, "POST", zonePath+"/instances", diskInstance("four", true, body))
	}
	if s.storedDisk(s.computeLink(zone, "disks", "a")) != nil {
		t.Error("a refused instance made a disk")
	}
	refusedBy(t, s, 409, "alreadyExists", "POST", zonePath+"/disks", `{"name": "one"}`) // what one starts from

	must(t, s, "DELETE", zonePath+"/instances/three", "")
	if s.storedDisk(s.computeLink(zone, "disks", "made")) != nil || s.storedDisk(s.computeLink(zone, "disks", "kept")) == nil {
		t.Error("the one that was to go is there, or the other is gone")
	}

	// A disk made of an image says what its instance runs, and how large it is.
	must(t, s, "POST", zonePath+"/disks", `{"name": "root", "sizeGb": "30", "sourceImage": "projects/ubuntu-os-cloud/global/images/ubuntu-2404-lts"}`)
	must(t, s, "POST", zonePath+"/instances", strings.Replace(insertInstanceBody, `"initializeParams"`, `"source": "zones/us-central1-a/disks/root", "ignored"`, 1))
	waitForInstanceStatus(t, s, "web", "RUNNING")
	web := s.storedInstance(s.instanceLink(zone, "web"))
	if wantedImage(web) != "ubuntu:24.04" || rootGBOf(web) != 30 || len(s.disksOf(s.instanceLink(zone, "web"))) != 0 {
		t.Error(web["disks"])
	}
	s.waitForStarts()
}

func TestADiskOnAContainerSaysSo(t *testing.T) {
	s, _, _ := diskServer(t, false)
	must(t, s, "POST", zonePath+"/disks", `{"name": "data", "sizeGb": "10"}`)
	must(t, s, "POST", zonePath+"/instances/one/attachDisk", `{"source": "zones/us-central1-a/disks/data"}`)
	s.waitForStarts()
	d := must(t, s, "GET", zonePath+"/disks/data", "")
	if !strings.Contains(str(d["nimbusNote"]), "in name only") {
		t.Error(d)
	}
	list := must(t, s, "GET", "/compute/v1/projects/nimbus-local/aggregated/disks", "")
	in, _ := mapOf(mapOf(list["items"])["zones/us-central1-a"])["disks"].([]any)
	if len(in) != 1 || mapOf(in[0])["users"] == nil {
		t.Error(list)
	}
	if one := must(t, s, "GET", zonePath+"/diskTypes/pd-ssd", ""); one["defaultDiskSizeGb"] != "100" {
		t.Error(one)
	}
	all, _ := must(t, s, "GET", zonePath+"/diskTypes?filter=name%20eq%20pd-.*", "")["items"].([]any)
	if len(all) != 4 {
		t.Error(all)
	}
	every := must(t, s, "GET", "/compute/v1/projects/nimbus-local/aggregated/diskTypes", "")
	if in, _ := mapOf(mapOf(every["items"])["zones/us-central1-a"])["diskTypes"].([]any); len(in) != len(diskTypes) {
		t.Error(every)
	}
	if _, gone := call(t, s, "DELETE", zonePath+"/disks/none", ""); !strings.Contains(str(mapOf(gone["error"])["message"]), "zones/us-central1-a/disks/none") {
		t.Error(gone)
	}
	for _, bad := range []string{`{"name": "a", "sourceSnapshot": "global/snapshots/x"}`, `{"name": "a", "type": "zones/z/diskTypes/fast"}`, `{"name": "a", "sizeGb": "0"}`, `{"name": "a", "sizeGb": "65537"}`} {
		refusedBy(t, s, 400, "invalid", "POST", zonePath+"/disks", bad)
	}
	refusedBy(t, s, 400, "invalid", "POST", "/compute/v1/projects/nimbus-local/regions/us-central1/disks", `{"name": "a"}`)
}

// Whoever may change an instance may not thereby read a disk they were not given.
func TestAttachingADiskAsksForTheDisk(t *testing.T) {
	s := newEnforcingServer(t, "")
	for method, body := range map[string]string{"/instances/i/attachDisk": `{"source": "zones/z/disks/data"}`, "/instances": `{"disks": [{"boot": true, "source": "zones/z/disks/data"}, {"type": "SCRATCH"}, {"source": "zones/z/disks/data"}]}`} {
		r, _ := http.NewRequest("POST", zonePath+method, strings.NewReader(body))
		needs := s.alsoNeeds(r, pathParts(r.URL.Path))
		if len(needs) == 0 || needs[len(needs)-1].Resource != "data" || needs[0].Action != "compute.disks.use" || needs[0].Resource != "data" {
			t.Errorf("%s: %+v", method, needs)
		}
	}
}

func TestARestartGivesAMachineItsDisks(t *testing.T) {
	s, f, _ := diskServer(t, true)
	must(t, s, "POST", zonePath+"/disks", `{"name": "data", "sizeGb": "10"}`)
	one := s.instanceLink("zones/us-central1-a", "one")
	// Written down, and Nimbus stopped before it did it.
	if aerr := s.updateDisks(one, func(list []any) []any {
		return append(list, map[string]any{"source": s.computeLink("zones/us-central1-a", "disks", "data"), "deviceName": "data"})
	}); aerr != nil {
		t.Fatal(aerr)
	}
	before := vmtest.Laid(f, one)
	s.reattach(context.Background())
	s.waitForStarts()
	if vmtest.Laid(f, one) == before {
		t.Error("nothing was done")
	}
	id := str(s.storedDisk(s.computeLink("zones/us-central1-a", "disks", "data"))[diskIDField])
	s.stopForReset()
	if left := s.store.List(func(r *core.Resource) bool { return r.Type == TypeDisk }); len(left) != 0 {
		t.Error(left)
	}
	if !vmtest.Emptied(f, id) {
		t.Error("what was on the disk is left")
	}
}

// What the handler makes needs the right to make a disk, the one to start from too.
func TestEveryDiskThatIsMadeIsAskedAbout(t *testing.T) {
	s := newEnforcingServer(t, "")
	for body, want := range map[string]int{
		`{"disks": [{"initializeParams": {}}]}`:                                      1,
		`{"disks": [{"source": "zones/z/disks/d"}, {"type": "SCRATCH"}]}`:            0,
		`{"disks": [{"initializeParams": {}}, {"initializeParams": {}}]}`:            1,
		`{"disks": [{"boot": true}, {"boot": true, "initializeParams": {}}]}`:        1,
		`{"disks": [{"initializeParams": {}}, {"boot": true}, {"type": "SCRATCH"}]}`: 1,
	} {
		r, _ := http.NewRequest("POST", zonePath+"/instances", strings.NewReader(body))
		if needs := s.alsoNeeds(r, pathParts(r.URL.Path)); len(needs) != max(want, strings.Count(body, "source")) || want == 1 && needs[0].Action != "compute.disks.create" {
			t.Errorf("%s: %+v", body, needs)
		}
	}
}
