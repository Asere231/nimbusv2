package azure

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Asere231/nimbusv2/internal/journal"
)

// Async operations, for real this time.
//
// Until M3 every write in Nimbus finished before it was answered, so the
// operation endpoint could honestly report Succeeded for any ID it was handed
// and nothing had to be remembered. AKS breaks that: a k3s container takes
// around thirty seconds to become ready, and the client has to be able to
// watch it happen -- and to be told if it fails, rather than polling a
// resource that sits on "Creating" forever.
//
// ARM's contract is narrow and worth stating, because the SDK depends on all
// of it:
//
//   - A write answers 201/202 with an Azure-AsyncOperation header.
//   - GET on that URL returns {"status": "InProgress"|"Succeeded"|"Failed"}.
//   - A Failed operation carries an "error" object, which is what the client
//     turns into the message the user actually reads.
//   - The URL keeps answering after the operation finishes; clients poll it
//     at least once more.

// operationStatus is ARM's provisioning vocabulary for a long-running call.
type operationStatus string

const (
	opInProgress operationStatus = "InProgress"
	opSucceeded  operationStatus = "Succeeded"
	opFailed     operationStatus = "Failed"
)

// operation is one long-running call's state.
type operation struct {
	ID         string
	ResourceID string
	Status     operationStatus
	Err        *armError
	Started    time.Time
	Ended      time.Time
	// Want is what it was to do: "" for a write, opDelete, or the power state
	// a machine was to have.
	Want string `json:",omitempty"`

	inherited bool // begun by the process before this one
}

// opDelete is the Want of a delete.
const opDelete = "delete"

// operations is the store of them.
//
// With --persist they are written down too, since a client that was told of one
// goes on asking about it after a restart. Until 2026-12-26 they were forgotten,
// and it got a 404 every time: measured, azurerm asked 62 times in 62 seconds
// and never ended, and so did Google's provider about its own.
//
// What the last process left unfinished is inherited. No goroutine here will
// finish it, but a restart carries out again whatever a resource was in the
// middle of (restart_interrupted.go), so the resource says how it went: see
// inheritedOutcome. An operation can then not stay InProgress for ever.
type operations struct {
	mu  sync.Mutex
	m   map[string]*operation
	log *journal.Log[operation]
	// outcome says whether an inherited operation is over, and what went wrong.
	outcome func(op operation) (over bool, aerr *armError)
}

func newOperations() *operations { return &operations{m: map[string]*operation{}} }

// persist keeps the operations in a file, and takes over those in it. How the
// last ones went is worth an hour, as in memory; one that nobody has asked about
// in a day is dropped.
func (o *operations) persist(path string, outcome func(operation) (bool, *armError)) {
	o.outcome = outcome
	now := time.Now()
	log := journal.OpenLog(path, func(op operation) {
		op.inherited = op.Status == opInProgress
		if op.inherited && now.Sub(op.Started) > 24*time.Hour || !op.inherited && now.Sub(op.Ended) > time.Hour {
			delete(o.m, op.ID)
			return
		}
		o.m[op.ID] = &op
	})
	o.log = log
}

// all is every operation there is. The lock is held.
func (o *operations) all() []operation {
	out := make([]operation, 0, len(o.m))
	for _, op := range o.m {
		out = append(out, *op)
	}
	return out
}

// start registers an operation that is still running.
//
// The registry keeps its OWN copy and the caller gets another, because an
// operation is mutable: finish() writes to it from the background
// goroutine that did the work, while the caller is still serialising its
// own into a response. Sharing the pointer is a real data race -- one the
// detector reports and plain `go test` does not. The same shape turned up
// three times in GCP's two registries in Milestone 11; this is the fourth,
// and the rule is now explicit: **a registry of mutable things hands out
// copies, on the way in and on the way out.**
func (o *operations) start(resourceID string) *operation { return o.startTo("", resourceID) }

// startTo is start for something other than a write: see operation.Want.
func (o *operations) startTo(want, resourceID string) *operation {
	op := &operation{
		ID: newUUID(), ResourceID: resourceID, Want: want,
		Status: opInProgress, Started: time.Now().UTC(),
	}
	stored := *op
	o.mu.Lock()
	defer o.mu.Unlock()
	o.m[op.ID] = &stored
	o.log.Put(stored, o.all)
	return op
}

// done registers an operation that has already finished, for the synchronous
// types that make up everything before AKS.
func (o *operations) done(resourceID string) *operation {
	now := time.Now().UTC()
	op := &operation{ID: newUUID(), ResourceID: resourceID, Status: opSucceeded, Started: now, Ended: now}
	stored := *op
	o.mu.Lock()
	defer o.mu.Unlock()
	o.m[op.ID] = &stored
	o.log.Put(stored, o.all)
	return op
}

// finish moves an operation to Succeeded, or to Failed with a reason.
func (o *operations) finish(id string, aerr *armError) {
	o.mu.Lock()
	defer o.mu.Unlock()
	op, ok := o.m[id]
	if !ok {
		return
	}
	op.Ended, op.Status, op.Err = time.Now().UTC(), opSucceeded, aerr
	if aerr != nil {
		op.Status = opFailed
	}
	o.log.Put(*op, o.all)
}

// get returns a COPY of an operation, or nil. See start for why.
func (o *operations) get(id string) *operation {
	op := o.peek(id)
	if op == nil || !op.inherited || op.Status != opInProgress {
		return op
	}
	if over, aerr := o.outcome(*op); over {
		o.finish(id, aerr)
		op = o.peek(id)
	}
	return op
}

func (o *operations) peek(id string) *operation {
	o.mu.Lock()
	defer o.mu.Unlock()
	op, ok := o.m[id]
	if !ok {
		return nil
	}
	copied := *op
	return &copied
}

// forget drops operations that finished long ago, so a long-lived Nimbus does
// not accumulate them. Clients poll for seconds, not hours.
func (o *operations) forget(olderThan time.Duration) {
	cutoff := time.Now().UTC().Add(-olderThan)
	o.mu.Lock()
	defer o.mu.Unlock()
	for id, op := range o.m {
		if op.Status != opInProgress && !op.Ended.IsZero() && op.Ended.Before(cutoff) {
			delete(o.m, id)
		}
	}
}

// inheritedOutcome is how an operation of the last process went, by what its
// resource says now that this one has carried it on.
func (s *Server) inheritedOutcome(op operation) (over bool, aerr *armError) {
	res, err := s.store.Get(op.ResourceID)
	if op.Want == opDelete {
		// Whatever has the name and is not on its way out was made since.
		return err != nil || !beingDeleted(res), nil
	}
	if err != nil || beingDeleted(res) {
		return true, &armError{Status: 404, Code: "ResourceNotFound",
			Message: "The resource '" + op.ResourceID + "' was deleted before this operation finished."}
	}
	var body map[string]any
	if json.Unmarshal(res.Body, &body) != nil {
		return true, nil
	}
	if op.Want != "" {
		word, what, code, after := vmPower(body), "virtual machine", "VMPowerOperationFailed", powerAfter
		if eq(res.Type, typePostgresFlexibleServer) {
			word, what, code, after = str(objAt(body, "properties")["state"]), "server", "ServerOperationFailed", postgresAfter
		}
		if after(word) != word {
			return false, nil
		}
		if word != op.Want {
			aerr = &armError{Status: 500, Code: code,
				Message: "Nimbus was restarted meanwhile, and the " + what + " is " + word + "."}
		}
		return true, aerr
	}
	props := objAt(body, "properties")
	hook, state := s.hookFor(res.Type), str(props["provisioningState"])
	switch {
	case hook.Provision != nil && state != "" && (state == stateCreating || state == hook.RunningState):
		return false, nil
	case state == "Failed":
		why := objAt(props, "error")
		return true, &armError{Status: 500, Code: cmp.Or(str(why["code"]), "ProvisioningFailed"),
			Message: cmp.Or(str(why["message"]), "The resource could not be provisioned.")}
	}
	return true, nil
}

// operationIDFromPath pulls the ID out of an operation URL path.
func operationIDFromPath(p string) string {
	i := strings.LastIndex(strings.ToLower(p), strings.ToLower(operationsPath))
	if i < 0 {
		return ""
	}
	return p[i+len(operationsPath):]
}

// operationByStatus is the query parameter on the URL a Location header gives:
// a poll there is answered by its status code, not in a body.
const operationByStatus = "byStatus"

// handleOperation answers a poll for an operation's state.
func (s *Server) handleOperation(w http.ResponseWriter, r *http.Request) string {
	// Opportunistic cleanup: no timer, and cheap at this scale.
	s.ops.forget(time.Hour)

	id := operationIDFromPath(r.URL.Path)
	op := s.ops.get(id)
	if op == nil {
		// 404, as real ARM does.
		//
		// Measured against azurerm 4.81.0: a 404 here is NOT mistaken for
		// success, so a client polling a stale URL will not believe work it
		// never started had finished -- which is the failure that matters.
		//
		// With --persist an operation outlives a restart. azurerm still fails
		// an apply if a poll meets the CLOSED PORT while Nimbus is away:
		//
		//	polling after CreateOrUpdate: unimplemented polling status "Unknown"
		//
		// and nothing that is returned here can change that.
		writeError(w, 404, "OperationNotFound",
			"No operation with ID '%s'. Without --persist, operations do not survive a restart of Nimbus.", id)
		return "unknown operation"
	}

	if r.URL.Query().Has(operationByStatus) {
		switch {
		case op.Status == opInProgress:
			w.Header().Set("Location", s.cfg.PublicURL+r.URL.RequestURI())
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(202)
		case op.Err != nil:
			writeError(w, max(op.Err.Status, 400), op.Err.Code, "%s", op.Err.Message)
		default:
			w.WriteHeader(204)
		}
		return ""
	}

	body := map[string]any{
		"id":        r.URL.Path,
		"name":      op.ID,
		"status":    string(op.Status),
		"startTime": op.Started.Format(time.RFC3339),
	}
	if !op.Ended.IsZero() {
		body["endTime"] = op.Ended.Format(time.RFC3339)
	}
	if op.Err != nil {
		body["error"] = map[string]any{"code": op.Err.Code, "message": op.Err.Message}
	}
	writeJSON(w, 200, body)
	if op.Status == opInProgress {
		return ""
	}
	return ""
}
