package azure

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/authz"
	"github.com/Asere231/nimbusv2/internal/core"
)

// Deny assignments. "You can't directly create your own deny assignments"
// (learn.microsoft.com/azure/role-based-access-control/deny-assignments, read
// 2026-12-28): the deny settings of a deployment stack make them, one for each
// resource the stack manages. So none is stored. They are worked out from the
// stacks, and cannot say something else than those do.
//
// They "block users from performing specific Azure resource actions even if a
// role assignment grants them access", Owner included, so like a lock they are
// asked whether or not Nimbus enforces roles, and of the default identity too.
// Whoever denySettings.excludedPrincipals names is let through, and so is the
// stack itself.
//
// The page says what denyDelete's actions are and not what denyWriteAndDelete
// adds; */write is Nimbus's reading. Both are about the control plane only.

const typeDenyAssignment = "Microsoft.Authorization/denyAssignments"

// everybody is how a deny assignment says all principals.
const everybody = "00000000-0000-0000-0000-000000000000"

type denyAssignment struct {
	id, name, scope, stack string
	actions, notActions    []string
	children               bool // it reaches what is under the scope
	excluded               []string
}

func (s *Server) denyAssignments() []denyAssignment {
	var out []denyAssignment
	for _, res := range s.store.List(func(r *core.Resource) bool { return r.Cloud == "azure" && eq(r.Type, typeStack) }) {
		var body map[string]any
		if json.Unmarshal(res.Body, &body) != nil {
			continue
		}
		props := fieldsOf(body, "properties")
		deny := fieldsOf(props, "denySettings")
		var actions []string
		switch str(deny["mode"]) {
		case denyDelete:
			actions = []string{"*/delete"}
		case denyWriteAndDelete:
			actions = []string{"*/delete", "*/write"}
		default:
			continue
		}
		children, _ := deny["applyToChildScopes"].(bool)
		for _, id := range idsIn(props["resources"]) {
			t, ok := parseTarget(id)
			if !ok {
				continue
			}
			guid := stableGUID(res.ID + "|" + strings.ToLower(id) + "|deny")
			out = append(out, denyAssignment{
				id:   id + "/providers/" + typeDenyAssignment + "/" + guid,
				name: guid, scope: id, stack: res.ID, actions: actions,
				notActions: append([]string{"Microsoft.Authorization/locks/delete"}, stringsIn(deny["excludedActions"])...),
				// "It does not apply to resource groups the stack manages."
				children: children && t.Kind == "resource",
				excluded: stringsIn(deny["excludedPrincipals"]),
			})
		}
	}
	return out
}

func (d denyAssignment) json() map[string]any {
	excluded := []any{}
	for _, id := range d.excluded {
		excluded = append(excluded, map[string]any{"id": id, "type": "ServicePrincipal"})
	}
	return map[string]any{
		"id": d.id, "name": d.name, "type": typeDenyAssignment,
		"properties": map[string]any{
			"denyAssignmentName": "Deny assignment '" + d.name + "' created by Deployment Stack '" + d.stack + "'.",
			"description":        "Created by Deployment Stack '" + d.stack + "'.",
			"permissions": []any{map[string]any{
				"actions": d.actions, "notActions": d.notActions, "dataActions": []any{}, "notDataActions": []any{},
			}},
			"scope": d.scope, "doNotApplyToChildScopes": !d.children,
			"principals":        []any{map[string]any{"id": everybody, "type": "SystemDefined"}},
			"excludePrincipals": excluded, "isSystemProtected": true,
		},
	}
}

// identities are the ids a principal may be excluded by.
func (s *Server) identities(p authz.Principal) []string {
	if p.Unrestricted {
		return []string{p.ID, principalFromClientID(s.cfg.ClientID)}
	}
	return []string{p.ID}
}

// explainDenial is denyRefusal for a question about a principal: the reason,
// or "". A delete reaches what is inside only when it is the resource's own.
func (s *Server) explainDenial(p authz.Principal, action, resource string) string {
	deleting := false
	if t, ok := parseTarget(resource); ok {
		own, _ := armAction(t, http.MethodDelete)
		deleting = eq(own, action)
	}
	if strings.HasSuffix(strings.ToLower(action), "/read") {
		return ""
	}
	d := s.denialOf(s.identities(p), "", action, resource, deleting)
	if d == nil {
		return ""
	}
	return "deny assignment '" + d.name + "' of deployment stack " + d.stack + " at " + d.scope + ", whatever roles are held"
}

// denialOf is the deny assignment that stops an action at a scope, or nil. A
// delete also removes what is under its scope, so it is asked about that too.
func (s *Server) denialOf(ids []string, stack, action, scope string, deleting bool) *denyAssignment {
	for _, d := range s.denyAssignments() {
		if stack != "" && eq(d.stack, stack) || slices.ContainsFunc(ids, func(id string) bool { return hasFold(d.excluded, id) }) {
			continue
		}
		asked := ""
		switch {
		case eq(scope, d.scope), d.children && scopeCovers(d.scope, scope):
			asked = action
		case deleting && scopeCovers(scope, d.scope):
			if t, ok := parseTarget(d.scope); ok {
				asked, _ = armAction(t, http.MethodDelete)
			}
		}
		if asked != "" && grantsAction(lowerAll(d.actions), lowerAll(d.notActions), asked) {
			return &d
		}
	}
	return nil
}

// denyRefusal says why a deny assignment stops this request, or nil.
//
// Azure's error, as its users quote it: no Microsoft page read has the text.
func (s *Server) denyRefusal(t target, method string) *armError {
	action, scope := armAction(t, method)
	if action == "" || strings.HasSuffix(action, "/read") {
		return nil
	}
	ids := s.identities(s.resolvePrincipal(&http.Request{Header: http.Header{"Authorization": {t.caller}}}))
	d := s.denialOf(ids, t.stack, action, scope, method == http.MethodDelete)
	if d == nil {
		return nil
	}
	return &armError{http.StatusForbidden, "DenyAssignmentAuthorizationFailed",
		"The client '" + ids[0] + "' with object id '" + ids[0] + "' has permission to perform action '" + action + "' on scope '" + scope +
			"'; however, the access is denied because of the deny assignment with name 'Deny assignment '" + d.name +
			"' created by Deployment Stack '" + d.stack + "'.' and Id '" + d.name + "' at scope '" + d.scope + "'."}
}

// serveDenyAssignments reads them. The filters are those of the page; one that
// is not known is ignored.
func (s *Server) serveDenyAssignments(w http.ResponseWriter, r *http.Request, t target) string {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "MethodNotAllowed",
			"A deny assignment cannot be created, changed or deleted directly. The deny settings of a deployment stack make them.")
		return "write on a deny assignment"
	}
	out := []any{}
	filter := strings.ToLower(r.URL.Query().Get("$filter"))
	quoted := func(after string) string {
		_, rest, ok := strings.Cut(filter, after)
		if !ok {
			return ""
		}
		rest, _, _ = strings.Cut(rest, "'")
		return rest
	}
	principal, assigned, named := quoted("principalid eq '"), quoted("assignedto('"), quoted("denyassignmentname eq '")
	for _, d := range s.denyAssignments() {
		if t.Kind == "resource" {
			if eq(d.id, t.ID) || eq(d.name, t.Name) && scopeCovers(t.ParentID, d.scope) {
				writeJSON(w, 200, d.json())
				return ""
			}
			continue
		}
		above := eq(d.scope, t.ID) || d.children && scopeCovers(d.scope, t.ID)
		doc := d.json()
		switch {
		case !above && (strings.Contains(filter, "atscope()") || !scopeCovers(t.ID, d.scope)):
		case principal != "" && principal != everybody:
		case assigned != "" && hasFold(d.excluded, assigned):
		case named != "" && !strings.Contains(strings.ToLower(str(fieldsOf(doc, "properties")["denyAssignmentName"])), named):
		default:
			out = append(out, doc)
		}
	}
	if t.Kind == "resource" {
		writeError(w, 404, "DenyAssignmentNotFound", "The deny assignment '%s' is not found.", t.Name)
		return ""
	}
	writeJSON(w, 200, map[string]any{"value": out})
	return ""
}
