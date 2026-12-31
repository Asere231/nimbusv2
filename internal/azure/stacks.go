package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
)

// Deployment stacks: a template that goes on owning what it made. Deployed
// again without a resource, the stack deletes that resource or lets go of it;
// deleted, it does so with all of them; and its deny settings keep others from
// deleting or changing them, with deny assignments (denyassignments.go).
//
// Shapes, paths and statuses are those of azure-mgmt-resource's
// deploymentstacks, 2025-07-01, inside az 2.92.0 (read 2026-12-28); the rules
// are of learn.microsoft.com/azure/azure-resource-manager/bicep/deployment-
// stacks, read the same day. What a stack does it does as whoever sent it, so
// each delete is authorized like one sent directly.
//
// Not followed: keeping a stack from running while its list of resources is out
// of date, which bypassStackOutOfSyncError is for, and what-if, which is refused.

const (
	typeStack       = "Microsoft.Resources/deploymentStacks"
	typeStackWhatIf = "Microsoft.Resources/deploymentStacksWhatIfResults"

	// stackTemplate is where a stack's template is kept. A read does not have
	// it on Azure: exportTemplate does.
	stackTemplate = "nimbusTemplate"

	stackDeploying = "deploying"
	stackDeleting  = "deleting"

	unmanageDelete = "delete"
	unmanageDetach = "detach"
)

const (
	denyNone           = "none"
	denyDelete         = "denyDelete"
	denyWriteAndDelete = "denyWriteAndDelete"
)

func registerStackHooks(s *Server) {
	s.registerHook(typeStack, Hook{
		BeforePut:    beforeStackPut,
		Provision:    func(s *Server, t target, body map[string]any) error { return s.runStack(t, body) },
		RunningState: stackDeploying,
	})
}

// stackChoice gives value the spelling of the one it is, or says it is none.
func stackChoice(props map[string]any, field string, required bool, allowed ...string) *armError {
	have := str(props[field])
	if have == "" && !required {
		return nil
	}
	for _, a := range allowed {
		if eq(have, a) {
			props[field] = a
			return nil
		}
	}
	return &armError{400, "InvalidDeploymentStack", fmt.Sprintf("%s must be one of %s; got %q.", field, strings.Join(allowed, ", "), have)}
}

func beforeStackPut(s *Server, t target, body, existing map[string]any) *armError {
	props := fieldsOf(body, "properties")
	had := fieldsOf(existing, "properties")
	if len(props) == 0 {
		return &armError{400, "InvalidDeploymentStack", "A deployment stack needs a properties section."}
	}
	if state := str(had["provisioningState"]); state == stackDeploying || state == stackDeleting {
		return &armError{409, "DeploymentStackInNonTerminalState", "The deployment stack '" + t.ID + "' is " + state + ". Try again when it is done."}
	}
	if aerr := checkStack(s, t, body, props); aerr != nil {
		return aerr
	}
	was := str(fieldsOf(had, "denySettings")["mode"])
	if now := str(fieldsOf(props, "denySettings")["mode"]); now != denyNone || was != "" && was != denyNone {
		if aerr := s.mayManageDenySettings(t); aerr != nil {
			return aerr
		}
	}
	// What only the service writes: a client's is not taken, and the last
	// run's is what this one is compared with.
	for _, field := range []string{"error", "resources", "detachedResources", "deletedResources", "failedResources", "deploymentId", "outputs", "duration", "correlationId"} {
		delete(props, field)
	}
	for _, field := range []string{"resources", "deploymentId", "outputs"} {
		if v, ok := had[field]; ok {
			props[field] = v
		}
	}
	props["correlationId"] = stableGUID(t.ID + "/correlation")
	body[stackTemplate] = props["template"]
	delete(props, "template")
	return nil
}

// checkStack is what creating one and validating one refuse.
func checkStack(s *Server, t target, body, props map[string]any) *armError {
	unmanage, deny := fieldsOf(props, "actionOnUnmanage"), fieldsOf(props, "denySettings")
	for _, aerr := range []*armError{
		stackChoice(unmanage, "resources", true, unmanageDelete, unmanageDetach),
		stackChoice(unmanage, "resourceGroups", false, unmanageDelete, unmanageDetach),
		stackChoice(unmanage, "managementGroups", false, unmanageDelete, unmanageDetach),
		stackChoice(deny, "mode", true, denyNone, denyDelete, denyWriteAndDelete),
	} {
		if aerr != nil {
			return aerr
		}
	}
	if n := len(stringsIn(deny["excludedActions"])); n > 200 {
		return &armError{400, "InvalidDeploymentStack", fmt.Sprintf("denySettings.excludedActions has at most 200 actions; got %d.", n)}
	}
	dt, aerr := stackDeployment(t, props, "check")
	if aerr != nil {
		return aerr
	}
	template, aerr := templateOf(props)
	if aerr != nil {
		return aerr
	}
	plan, err := s.expand(dt, body, template, props)
	if err != nil {
		return &armError{400, "InvalidTemplate", err.Error()}
	}
	if aerr := s.authorizeTemplate(dt, plan); aerr != nil {
		return aerr
	}
	dt.stack = t.ID
	return s.lockedTemplate(dt, plan)
}

// stackDeployment is the deployment that a stack makes, at its own scope or at
// the narrower one it names.
func stackDeployment(t target, props map[string]any, name string) (target, *armError) {
	scope := t.ParentID
	if at := strings.TrimSuffix(str(props["deploymentScope"]), "/"); at != "" {
		if !scopeCovers(scope, at) && t.ManagementGroup == "" {
			return target{}, &armError{400, "InvalidDeploymentStack", "deploymentScope '" + at + "' is not inside the stack's own scope '" + scope + "'."}
		}
		scope = at
	}
	dt, ok := parseTarget(scope + "/providers/" + typeDeployment + "/" + name)
	if !ok || dt.Kind != "resource" {
		return target{}, &armError{400, "InvalidDeploymentStack", "deploymentScope '" + scope + "' is not a scope."}
	}
	dt.caller, dt.stack = t.caller, t.ID
	return dt, nil
}

// mayManageDenySettings asks for the permission that Contributor lacks.
func (s *Server) mayManageDenySettings(t target) *armError {
	if !s.cfg.EnforceIAM {
		return nil
	}
	req, err := http.NewRequest(http.MethodPost, s.cfg.PublicURL+t.ID+"/manageDenySetting", nil)
	if err != nil {
		return &armError{400, "InvalidDeploymentStack", err.Error()}
	}
	req.Header.Set("Authorization", t.caller)
	denial, _ := s.authorize(req)
	return denial
}

// runStack deploys the template and then settles what is no longer in it.
func (s *Server) runStack(t target, body map[string]any) error {
	props := fieldsOf(body, "properties")
	begun := time.Now()
	dt, aerr := stackDeployment(t, props, t.Name+"-"+begun.UTC().Format("060102150405")+stableGUID(t.ID)[:3])
	if aerr != nil {
		return errors.New(aerr.Message)
	}
	deployment := map[string]any{"properties": map[string]any{
		"mode": "Incremental", "template": body[stackTemplate], "parameters": orEmpty(props["parameters"]),
	}}
	if dt.groupName() == "" {
		deployment["location"] = body["location"]
	}
	status, raw, err := s.putInternal(dt, dt.ID, "2025-04-01", deployment)
	if err == nil && status >= 400 {
		err = errors.New(armMessage(raw))
	}
	if err == nil {
		err = s.awaitProvisioned(dt.ID)
	}

	before := idsIn(props["resources"])
	now, failedIDs := s.deployedBy(dt.ID)
	var deleted, detached []string
	failed := []any{}
	if err != nil {
		// What it had it keeps, and what it got as far as making is its own.
		for _, id := range before {
			if !hasFold(now, id) {
				now = append(now, id)
			}
		}
		for _, id := range failedIDs {
			failed = append(failed, map[string]any{"id": id, "error": map[string]any{"code": "ResourceDeploymentFailure", "message": err.Error()}})
		}
	} else {
		var gone []string
		for _, id := range before {
			if !hasFold(now, id) {
				gone = append(gone, id)
			}
		}
		var why map[string]error
		deleted, detached, why = s.unmanage(t, gone, fieldsOf(props, "actionOnUnmanage"))
		for _, id := range gone {
			if e := why[id]; e != nil {
				now = append(now, id)
				failed = append(failed, map[string]any{"id": id, "error": map[string]any{"code": "ResourceDeleteFailed", "message": e.Error()}})
				err = fmt.Errorf("the stack could not delete %s: %w", id, e)
			}
		}
	}
	mode := str(fieldsOf(props, "denySettings")["mode"])
	managed := []any{}
	for _, id := range now {
		r := map[string]any{"id": id, "status": "managed", "denyStatus": mode}
		if slices.ContainsFunc(failed, func(f any) bool { return eq(str(f.(map[string]any)["id"]), id) }) && err != nil && len(before) > 0 && hasFold(before, id) {
			r["status"] = "deleteFailed"
		}
		managed = append(managed, r)
	}
	var outputs any // read before the update, which holds the store
	if res, gerr := s.store.Get(dt.ID); gerr == nil && err == nil {
		var dep map[string]any
		_ = json.Unmarshal(res.Body, &dep)
		outputs = orEmpty(fieldsOf(dep, "properties")["outputs"])
	}
	uerr := s.store.Update(t.ID, func(stored map[string]any) error {
		p := fieldsOf(stored, "properties")
		p["resources"], p["failedResources"] = managed, failed
		p["deletedResources"], p["detachedResources"] = refs(deleted), refs(detached)
		p["deploymentId"] = dt.ID
		p["duration"] = fmt.Sprintf("PT%.1fS", time.Since(begun).Seconds())
		delete(p, "error")
		if outputs != nil {
			p["outputs"] = outputs
		}
		stored["properties"] = p
		return nil
	})
	return errors.Join(err, uerr)
}

// deployedBy are the resources that a deployment made, those of the deployments
// inside it among them, and those it could not make.
func (s *Server) deployedBy(deploymentID string) (made, failed []string) {
	res, err := s.store.Get(deploymentID)
	if err != nil {
		return nil, nil
	}
	var body map[string]any
	_ = json.Unmarshal(res.Body, &body)
	ops, _ := body[deploymentOps].([]any)
	for _, o := range ops {
		op := fieldsOf(asMap(o), "properties")
		about := fieldsOf(op, "targetResource")
		id := str(about["id"])
		switch {
		case id == "":
		case eq(str(about["resourceType"]), typeDeployment):
			m, f := s.deployedBy(id)
			made, failed = append(made, m...), append(failed, f...)
		case str(op["provisioningState"]) != "Succeeded":
			failed = append(failed, id)
		case !hasFold(made, id):
			made = append(made, id)
		}
	}
	return made, failed
}

// unmanage lets go of resources, or deletes them: the last made first, and
// resource groups after everything in them. One that cannot be deleted yet
// because another uses it is tried again.
func (s *Server) unmanage(t target, ids []string, how map[string]any) (deleted, detached []string, failed map[string]error) {
	failed = map[string]error{}
	var groups, rest []string
	for i := len(ids) - 1; i >= 0; i-- {
		rt, ok := parseTarget(ids[i])
		field, list := "resources", &rest
		switch {
		case !ok:
			continue
		case rt.Kind == "resourceGroup":
			field, list = "resourceGroups", &groups
		case eq(rt.Type, typeManagementGroup):
			field = "managementGroups"
		}
		if !eq(str(how[field]), unmanageDelete) {
			detached = append(detached, ids[i])
			continue
		}
		*list = append(*list, ids[i])
	}
	left := append(rest, groups...)
	for try := 0; len(left) > 0 && try < 3; try++ {
		var again []string
		for _, id := range left {
			if err := s.deleteAs(t, id); err != nil {
				failed[id] = err
				again = append(again, id)
				continue
			}
			delete(failed, id)
			deleted = append(deleted, id)
		}
		if len(again) == len(left) {
			break
		}
		left = again
	}
	return deleted, detached, failed
}

// deleteAs deletes one resource for a stack, as the stack's caller.
func (s *Server) deleteAs(t target, id string) error {
	if !s.store.Exists(id) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), deleteTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(context.WithValue(ctx, stackKey{}, t.ID), http.MethodDelete, s.cfg.PublicURL+id+"?api-version=2021-04-01", nil)
	if err != nil {
		return err
	}
	if t.caller != "" {
		req.Header.Set("Authorization", t.caller)
	}
	if s.cfg.EnforceIAM {
		if denial, _ := s.authorize(req); denial != nil {
			return errors.New(denial.Message)
		}
	}
	rec := &capture{header: http.Header{}, status: 200}
	s.handleARM(rec, req)
	s.resourceEvent(req, rec.status)
	if rec.status >= 400 {
		return errors.New(armMessage(rec.body.Bytes()))
	}
	for s.store.Exists(id) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("it was still there after %s", deleteTimeout)
		case <-time.After(20 * time.Millisecond):
		}
	}
	return nil
}

// stackKey is where a request that a stack makes says which one it is of.
type stackKey struct{}

// deleteStack is DELETE on a stack: what it manages is deleted or let go of as
// the query says, and then the stack goes. The answer waits for it.
func (s *Server) deleteStack(w http.ResponseWriter, r *http.Request, t target) string {
	res, err := s.store.Get(t.ID)
	if err != nil {
		w.WriteHeader(204)
		return "already absent"
	}
	var body map[string]any
	_ = json.Unmarshal(res.Body, &body)
	props := fieldsOf(body, "properties")
	if state := str(props["provisioningState"]); state == stackDeploying {
		writeError(w, 409, "DeploymentStackInNonTerminalState", "The deployment stack '%s' is %s. Try again when it is done.", t.ID, state)
		return ""
	}
	if mode := str(fieldsOf(props, "denySettings")["mode"]); mode != denyNone {
		if aerr := s.mayManageDenySettings(t); aerr != nil {
			writeError(w, aerr.Status, aerr.Code, "%s", aerr.Message)
			return ""
		}
	}
	how := map[string]any{"resources": unmanageDetach, "resourceGroups": unmanageDetach, "managementGroups": unmanageDetach}
	for key, values := range r.URL.Query() {
		for field := range how {
			if eq(key, "unmanageAction."+field) && len(values) > 0 {
				how[field] = values[0]
			}
		}
	}
	for field := range how {
		if aerr := stackChoice(how, field, true, unmanageDelete, unmanageDetach); aerr != nil {
			writeError(w, aerr.Status, aerr.Code, "unmanageAction.%s", aerr.Message)
			return ""
		}
	}
	// Recorded first, so that a restart goes on with it.
	_ = s.store.Update(t.ID, func(stored map[string]any) error {
		p := fieldsOf(stored, "properties")
		p["provisioningState"], p["actionOnUnmanage"] = stackDeleting, how
		stored["properties"] = p
		return nil
	})
	if err := s.finishStackDelete(t); err != nil {
		writeError(w, 409, "DeploymentStackDeleteResourcesFailed", "One or more resources could not be deleted. %v", err)
		return ""
	}
	w.WriteHeader(200)
	return ""
}

func (s *Server) finishStackDelete(t target) error {
	res, err := s.store.Get(t.ID)
	if err != nil {
		return nil
	}
	var body map[string]any
	_ = json.Unmarshal(res.Body, &body)
	props := fieldsOf(body, "properties")
	ids := idsIn(props["resources"])
	_, _, failed := s.unmanage(t, ids, fieldsOf(props, "actionOnUnmanage"))
	if len(failed) == 0 {
		s.removeResource(t.ID)
		return nil
	}
	var errs []error
	kept, said := []any{}, []any{}
	for _, id := range ids {
		if e := failed[id]; e != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, e))
			kept = append(kept, map[string]any{"id": id, "status": "deleteFailed", "denyStatus": fieldsOf(props, "denySettings")["mode"]})
			said = append(said, map[string]any{"id": id, "error": map[string]any{"code": "ResourceDeleteFailed", "message": e.Error()}})
		}
	}
	err = errors.Join(errs...)
	_ = s.store.Update(t.ID, func(stored map[string]any) error {
		p := fieldsOf(stored, "properties")
		p["provisioningState"], p["resources"], p["failedResources"] = "failed", kept, said
		p["error"] = map[string]any{"code": "DeploymentStackDeleteResourcesFailed", "message": err.Error()}
		stored["properties"] = p
		return nil
	})
	return err
}

// settleInterruptedStacks is for those a restart caught, which it fails, for
// failInterruptedDeployments' reason. Sent again, the request finishes. A delete
// is not taken up again either: what is left of it has to be authorized as its
// caller, and nobody knows that any more.
func (s *Server) settleInterruptedStacks() {
	for _, r := range s.store.List(func(r *core.Resource) bool { return r.Cloud == "azure" && eq(r.Type, typeStack) }) {
		was := provisioningStateOf(r)
		if was != stackDeploying && was != stackDeleting {
			continue
		}
		_ = s.store.Update(r.ID, func(body map[string]any) error {
			p := fieldsOf(body, "properties")
			p["provisioningState"] = "failed"
			p["error"] = map[string]any{"code": "DeploymentInterrupted", "message": "Nimbus restarted while this stack was " + was +
				". What it had is kept; send the same request again to finish (Nimbus's wording)."}
			body["properties"] = p
			return nil
		})
	}
}

// stacksInside refuses a delete that would take a stack along whose deny
// settings the caller may not manage: with it they would go.
func (s *Server) stacksInside(t target, method string) *armError {
	if method != http.MethodDelete || !s.cfg.EnforceIAM {
		return nil
	}
	for _, r := range s.store.List(func(r *core.Resource) bool {
		return r.Cloud == "azure" && eq(r.Type, typeStack) && !eq(r.ID, t.ID) && scopeCovers(t.ID, r.ID)
	}) {
		var body map[string]any
		_ = json.Unmarshal(r.Body, &body)
		if mode := str(fieldsOf(fieldsOf(body, "properties"), "denySettings")["mode"]); mode == "" || mode == denyNone {
			continue
		}
		if st, ok := parseTarget(r.ID); ok {
			st.caller = t.caller
			if ref := s.mayManageDenySettings(st); ref != nil {
				return ref
			}
		}
	}
	return nil
}

// stackAction is validate, which creates nothing, and exportTemplate.
func (s *Server) stackAction(w http.ResponseWriter, t target, body map[string]any) bool {
	if !eq(t.Type, typeStack+"/"+t.Action) {
		return false
	}
	id := t.ID[:strings.LastIndex(t.ID, "/")]
	if !eq(t.ID[len(id)+1:], t.Action) {
		id = t.ID
	}
	switch strings.ToLower(t.Action) {
	case "validate":
		st, ok := parseTarget(id)
		if !ok {
			return false
		}
		st.caller = t.caller
		props := fieldsOf(body, "properties")
		if aerr := checkStack(s, st, body, props); aerr != nil {
			writeError(w, aerr.Status, aerr.Code, "%s", aerr.Message)
			return true
		}
		dt, _ := stackDeployment(st, props, "check")
		template, _ := templateOf(props)
		plan, _ := s.expand(dt, body, template, props)
		out := map[string]any{"validatedResources": outputResources(plan), "parameters": wrapParameters(plan.Parameters)}
		for _, field := range []string{"actionOnUnmanage", "denySettings", "deploymentScope", "description"} {
			if v, ok := props[field]; ok {
				out[field] = v
			}
		}
		writeJSON(w, 200, map[string]any{"id": id, "name": st.Name, "type": typeStack, "properties": out})
	case "exporttemplate":
		res, err := s.store.Get(id)
		if err != nil {
			writeError(w, 404, "DeploymentStackNotFound", "The deployment stack '%s' could not be found.", id)
			return true
		}
		var stored map[string]any
		_ = json.Unmarshal(res.Body, &stored)
		writeJSON(w, 200, map[string]any{"template": stored[stackTemplate]})
	default:
		return false
	}
	return true
}

func refs(ids []string) []any {
	out := []any{}
	for _, id := range ids {
		out = append(out, map[string]any{"id": id})
	}
	return out
}

func idsIn(list any) []string {
	var out []string
	items, _ := list.([]any)
	for _, i := range items {
		if id := str(asMap(i)["id"]); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func hasFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return eq(x, s) })
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func orEmpty(v any) any {
	if v == nil {
		return map[string]any{}
	}
	return v
}

// fieldsOf is the object in a field, and an empty one that is not stored where
// there is none.
func fieldsOf(m map[string]any, field string) map[string]any {
	if in, ok := m[field].(map[string]any); ok {
		return in
	}
	return map[string]any{}
}

func stringsIn(v any) []string {
	var out []string
	items, _ := v.([]any)
	for _, i := range items {
		if s, ok := i.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// groupName is the resource group a target is in, or "".
func (t target) groupName() string { return t.ResourceGroup }
