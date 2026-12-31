package gcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/core"
)

// pollOp is what a client that waits for an operation is told.
func pollOp(t *testing.T, s *Server, path string) (done bool, failure string, doc map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &doc) != nil {
		t.Fatalf("polling %s: %d %s", path, rec.Code, rec.Body)
	}
	finished, _ := doc["done"].(bool)
	raw, _ := json.Marshal(doc["error"])
	return finished || doc["status"] == "DONE", strings.TrimSuffix(string(raw), "null"), doc
}

// begun writes down what the process before this one had begun for u, gives it
// to s, and returns where a client polls.
func begun(t *testing.T, s *Server, u unfinished) string {
	t.Helper()
	dir := t.TempDir()
	before := New(Config{PublicURL: base, DataDir: dir}, s.store, core.NewBus(10))
	poll := ""
	switch u.typ {
	case TypeInstance:
		poll = strings.TrimPrefix(before.newPendingOperation("zones/us-central1-a", "insert", u.id).SelfLink, base)
	case TypeRunService:
		op := before.newLRO(u.location, metadataTypeURL, false)
		before.lros.waitsFor(op.Name, u.id, u.id, serviceTypeURL)
		poll = "/v2/" + op.Name
	case TypeFunction:
		op := before.newLRO(u.location, functionMetadataTypeURL, false)
		before.lros.waitsFor(op.Name, u.id, u.id, functionTypeURL)
		poll = "/v2/" + op.Name
	}
	s.operations.persist(filepath.Join(dir, "gcp-operations.jsonl"), s.inheritedOutcome)
	s.lros.persist(filepath.Join(dir, "gcp-lro.jsonl"), s.inheritedLRO)
	return poll
}

// Measured 2026-12-26: after a restart Google's provider asked every ten
// seconds about an operation nobody knew, and never ended.
func TestAnOperationOutlivesARestart(t *testing.T) {
	for _, u := range unfinishedKinds() {
		s, f, _ := serverStartingWithin(t, answersWithin)
		f.Answer = true
		localImages(f)
		u.put(t, s, u.body)
		poll := begun(t, s, u)
		if done, _, _ := pollOp(t, s, poll); done {
			t.Errorf("%s: over before anything was carried on", u.name)
		}
		s.reattach(context.Background())
		s.waitForStarts()
		done, failure, doc := pollOp(t, s, poll)
		if !done || failure != "" {
			t.Errorf("%s: done %v %s", u.name, done, failure)
		}
		if u.typ != TypeInstance && str(mapOf(doc["response"])["@type"]) == "" {
			t.Errorf("%s: answers with no resource: %v", u.name, doc)
		}
		f.Shut()
	}
}

func TestAnOperationOutlivesARestartAndFails(t *testing.T) {
	for _, u := range unfinishedKinds() {
		s, f, _ := interruptedServer(t)
		localImages(f)
		if u.typ == TypeInstance {
			f.FailRun = errNoChange
		}
		u.put(t, s, u.body)
		poll := begun(t, s, u)
		s.reattach(context.Background())
		s.waitForStarts()
		if done, failure, _ := pollOp(t, s, poll); !done || failure == "" {
			t.Errorf("%s: done %v, failure %q", u.name, done, failure)
		}
		// The provider forgets an instance whose insert failed, so that it is
		// not in the way of the next one.
		if u.typ == TypeInstance && s.store.Exists(u.id) {
			t.Error("the instance that was never made is still there")
		}
	}
}

// What an operation was about decides, also when that has gone.
func TestAnInheritedOperationIsWhatItsTargetSays(t *testing.T) {
	const zone = "zones/us-central1-a"
	id := base + "/compute/v1/projects/nimbus-local/" + zone + "/instances/m"
	for name, c := range map[string]struct {
		op, body string
		done     bool
		failure  string
	}{
		"an insert whose instance has gone": {"insert", "", true, "deleted"},
		"a delete that is done":             {"delete", "", true, ""},
		"a stop under way":                  {"stop", `{"status":"STOPPING"}`, false, ""},
		"a stop that is done":               {"stop", `{"status":"TERMINATED"}`, true, ""},
		"a start that failed":               {"start", `{"status":"TERMINATED"}`, true, "could not be started"},
		"a cluster going":                   {"DELETE_CLUSTER", `{"status":"STOPPING"}`, false, ""},
	} {
		s, _, store := interruptedServer(t)
		if c.body != "" {
			store.Put(&core.Resource{ID: id, Cloud: "gcp", Type: TypeInstance, Name: "m", Body: []byte(c.body)})
		}
		dir := t.TempDir()
		before := New(Config{PublicURL: base, DataDir: dir}, store, core.NewBus(10))
		link := before.newPendingOperation(zone, c.op, id).SelfLink
		s.operations.persist(filepath.Join(dir, "gcp-operations.jsonl"), s.inheritedOutcome)
		done, failure, _ := pollOp(t, s, strings.TrimPrefix(link, base))
		if done != c.done || (failure == "") != (c.failure == "") || !strings.Contains(failure, c.failure) {
			t.Errorf("%s: done %v %s", name, done, failure)
		}
	}
	// And a job's execution, which the job's own operation may wait for.
	for status, want := range map[string]string{executionRunning: "running", executionSucceeded: "", executionFailed: "it broke"} {
		s, _, store := interruptedServer(t)
		store.Put(&core.Resource{ID: "job", Cloud: "gcp", Type: TypeRunJob, Name: "job", Body: []byte(`{"name":"job"}`)})
		store.Put(&core.Resource{ID: "x", Cloud: "gcp", Type: TypeRunExecution, Name: "x",
			Body: []byte(`{"` + executionField + `":{"status":"` + status + `","reason":"` + strings.Replace(want, "running", "", 1) + `"}}`)})
		dir := t.TempDir()
		before := New(Config{PublicURL: base, DataDir: dir}, store, core.NewBus(10))
		op := before.newLRO("us-central1", jobTypeURL, false)
		before.lros.waitsFor(op.Name, "x", "job", jobTypeURL)
		s.lros.persist(filepath.Join(dir, "gcp-lro.jsonl"), s.inheritedLRO)
		done, failure, doc := pollOp(t, s, "/v2/"+op.Name)
		if done != (want != "running") || want == "it broke" && !strings.Contains(failure, want) ||
			want == "" && str(mapOf(doc["response"])["name"]) != "job" {
			t.Errorf("execution %s: %v", status, doc)
		}
	}
}

// noFilesAfter keeps the work a test leaves in the background from writing an
// operation down in a directory that is being removed.
func noFilesAfter(t *testing.T, s *Server) {
	t.Cleanup(func() {
		s.operations.mu.Lock()
		s.operations.log = nil
		s.operations.mu.Unlock()
		s.lros.mu.Lock()
		s.lros.log = nil
		s.lros.mu.Unlock()
	})
}
