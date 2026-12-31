package azure

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
)

// inherit gives s the operations a process before it wrote down, and returns
// what that process called them.
func inherit(t *testing.T, s *Server, begin func(o *operations) []string) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ops.jsonl")
	before := newOperations()
	before.persist(path, nil)
	ids := begin(before)
	s.ops.persist(path, s.inheritedOutcome)
	return ids
}

func statusOf(t *testing.T, s *Server, id string) (status, message string) {
	t.Helper()
	rec := doReq(t, s, "GET", operationsPath+id, "")
	code, body := rec.Code, rec.Body.String()
	var doc struct {
		Status string
		Error  struct{ Message string }
	}
	if code != 200 || json.Unmarshal([]byte(body), &doc) != nil {
		t.Fatalf("polling %s: %d %s", id, code, body)
	}
	return doc.Status, doc.Error.Message
}

// Measured 2026-12-26: after a restart azurerm asked 62 times in 62 seconds
// about an operation nobody knew, and never ended.
func TestAnOperationOutlivesARestart(t *testing.T) {
	for _, answers := range []bool{true, false} {
		for _, u := range unfinishedKinds() {
			if !answers && (u.typ == typeRegistry || u.typ == typeVirtualMachine) {
				continue // one waits 90 s for an answer, the other for none
			}
			s, f := unfinishedServer(t, u)
			f.Answer = answers
			var write, old string
			inherit(t, s, func(o *operations) []string {
				write, old = o.start(u.id()).ID, o.done(delRG).ID
				return nil
			})
			if got, _ := statusOf(t, s, write); got != string(opInProgress) {
				t.Errorf("%s: reads %s before anything was carried on", u.name, got)
			}
			if got, _ := statusOf(t, s, old); got != string(opSucceeded) {
				t.Errorf("one that had ended reads %s", got)
			}
			s.reattach(context.Background())
			s.waitForProvisions()
			got, why := statusOf(t, s, write)
			if answers && got != string(opSucceeded) || !answers && (got != string(opFailed) || why == "") {
				t.Errorf("%s, answering %v: reads %s %q", u.name, answers, got, why)
			}
			f.Shut()
		}
	}
}

// What the resource says decides, for each thing an operation can want.
func TestAnInheritedOperationIsWhatItsResourceSays(t *testing.T) {
	const vm = delRG + "/providers/" + typeVirtualMachine + "/m"
	for name, c := range map[string]struct {
		want, id, body string
		deleting       bool
		status, says   string
	}{
		"a write whose resource has gone":     {"", vm, "", false, "Failed", "was deleted"},
		"a write overtaken by a delete":       {"", vm, `{"properties":{"provisioningState":"Creating"}}`, true, "Failed", "was deleted"},
		"a delete under way":                  {opDelete, vm, `{"properties":{}}`, true, "InProgress", ""},
		"a delete that is done":               {opDelete, vm, "", false, "Succeeded", ""},
		"a delete, and the name used again":   {opDelete, vm, `{"properties":{"provisioningState":"Creating"}}`, false, "Succeeded", ""},
		"a machine starting":                  {powerRunning, vm, `{"nimbusPower":"starting"}`, false, "InProgress", ""},
		"a machine started":                   {powerRunning, vm, `{"nimbusPower":"running"}`, false, "Succeeded", ""},
		"a machine that did not start":        {powerRunning, vm, `{"nimbusPower":"stopped"}`, false, "Failed", "is stopped"},
		"a type with nothing to carry on":     {"", delRG + "/providers/Microsoft.Network/virtualNetworks/n", `{"properties":{"provisioningState":"Creating"}}`, false, "Succeeded", ""},
		"a type that says nothing of a state": {"", vm, `{"properties":{}}`, false, "Succeeded", ""},
	} {
		_, s, _ := newAKSTestServer(t)
		if c.body != "" {
			tgt, _ := parseTarget(c.id)
			s.store.Put(&core.Resource{ID: c.id, Cloud: "azure", Type: tgt.Type, Name: tgt.Name, Body: []byte(c.body)})
			if c.deleting {
				s.store.MarkDeleting(c.id)
			}
		}
		id := inherit(t, s, func(o *operations) []string { return []string{o.startTo(c.want, c.id).ID} })[0]
		if got, why := statusOf(t, s, id); got != c.status || !strings.Contains(why, c.says) {
			t.Errorf("%s: %s %q, want %s", name, got, why, c.status)
		}
	}
}

// The file keeps an hour of what has ended, and does not grow for ever.
func TestTheOperationsFileStaysSmall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.jsonl")
	o := newOperations()
	o.persist(path, nil)
	for range 1500 {
		o.done("/x")
		o.mu.Lock()
		for _, op := range o.m {
			op.Ended = op.Ended.Add(-2 * time.Hour)
		}
		o.mu.Unlock()
		o.forget(time.Hour)
	}
	kept := o.start("/y").ID
	again := newOperations()
	again.persist(path, func(operation) (bool, *armError) { return false, nil })
	if again.get(kept) == nil {
		t.Error("the unfinished one is lost")
	}
	if n := len(again.m); n > 1100 {
		t.Errorf("%d operations in the file", n)
	}
}

// A server with a data directory does write them down.
func TestAServerKeepsItsOperations(t *testing.T) {
	dir := t.TempDir()
	make := func() *Server {
		bus := core.NewBus(10)
		store, err := core.NewStore(bus, "")
		if err != nil {
			t.Fatal(err)
		}
		return New(Config{PublicURL: "https://localhost:4701", DataDir: dir}, store, bus)
	}
	id := make().ops.done("/x").ID
	if got, _ := statusOf(t, make(), id); got != string(opSucceeded) {
		t.Errorf("after a restart it reads %s", got)
	}
}

// noFilesAfter keeps the work a test leaves in the background from writing an
// operation down in a directory that is being removed.
func noFilesAfter(t *testing.T, s *Server) {
	t.Cleanup(func() {
		s.ops.mu.Lock()
		defer s.ops.mu.Unlock()
		s.ops.log = nil
	})
}
