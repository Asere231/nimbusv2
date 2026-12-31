package azure

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	somebody   = "33333333-3333-3333-3333-333333333333"
	letThrough = "44444444-4444-4444-4444-444444444444"
)

func stackPath(group, name string) string {
	return rgPath(group) + "/providers/Microsoft.Resources/deploymentStacks/" + name
}

func groupNSG(group, name string) string {
	return rgPath(group) + "/providers/Microsoft.Network/networkSecurityGroups/" + name
}

func nsgIn(name string, extra ...map[string]any) map[string]any {
	r := map[string]any{
		"type": "Microsoft.Network/networkSecurityGroups", "apiVersion": "2023-09-01", "name": name,
		"location": "eastus", "properties": map[string]any{},
	}
	for _, e := range extra {
		for k, v := range e {
			r[k] = v
		}
	}
	return r
}

func stackTemplateOf(resources ...any) map[string]any {
	return map[string]any{
		"$schema":        "https://schema.management.azure.com/schemas/2019-04-01/deploymentTemplate.json#",
		"contentVersion": "1.0.0.0", "resources": resources,
	}
}

func stackBody(unmanage string, deny map[string]any, resources ...any) map[string]any {
	if deny == nil {
		deny = map[string]any{"mode": "none"}
	}
	return map[string]any{"properties": map[string]any{
		"template": stackTemplateOf(resources...), "denySettings": deny,
		"actionOnUnmanage": map[string]any{"resources": unmanage, "resourceGroups": unmanage, "managementGroups": unmanage},
	}}
}

// putStack creates or updates a stack as somebody and waits for its end.
func putStack(t *testing.T, srv *httptest.Server, as, id string, body map[string]any) map[string]any {
	t.Helper()
	code, got := asPrincipal(t, srv, as, http.MethodPut, id, body)
	if code != 200 && code != 201 {
		t.Fatalf("PUT stack = %d %v", code, got)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		_, got = do(t, srv, http.MethodGet, id, nil)
		if state := str(fieldsOf(got, "properties")["provisioningState"]); state == "succeeded" || state == "failed" {
			return fieldsOf(got, "properties")
		}
	}
	t.Fatalf("the stack did not finish: %v", got)
	return nil
}

func group(t *testing.T, srv *httptest.Server, names ...string) {
	t.Helper()
	for _, n := range names {
		if code, b := do(t, srv, http.MethodPut, rgPath(n), map[string]any{"location": "eastus"}); code >= 300 {
			t.Fatalf("group %s = %d %v", n, code, b)
		}
	}
}

func there(t *testing.T, srv *httptest.Server, id string) bool {
	t.Helper()
	code, _ := do(t, srv, http.MethodGet, id, nil)
	return code == 200
}

func TestAStackDeletesOrLetsGoOfWhatItsTemplateNoLongerHas(t *testing.T) {
	for how, stays := range map[string]bool{"delete": false, "detach": true} {
		srv, _ := newTestServer(t)
		group(t, srv, "rg")
		id := stackPath("rg", "st")
		p := putStack(t, srv, "", id, stackBody(how, nil, nsgIn("a"), nsgIn("b")))
		if p["provisioningState"] != "succeeded" || len(idsIn(p["resources"])) != 2 {
			t.Fatalf("%s: first = %v", how, p)
		}
		if r := asMap(p["resources"].([]any)[0]); r["status"] != "managed" || r["denyStatus"] != "none" {
			t.Errorf("resource = %v", r)
		}
		p = putStack(t, srv, "", id, stackBody(how, nil, nsgIn("a")))
		if got := idsIn(p["resources"]); len(got) != 1 || !eq(got[0], groupNSG("rg", "a")) {
			t.Errorf("%s: resources = %v", how, got)
		}
		gone, field := groupNSG("rg", "b"), "deletedResources"
		if stays {
			field = "detachedResources"
		}
		if got := idsIn(p[field]); len(got) != 1 || !eq(got[0], gone) {
			t.Errorf("%s: %s = %v", how, field, got)
		}
		if there(t, srv, gone) != stays {
			t.Errorf("%s: b is there = %v", how, !stays)
		}
	}
}

// The query of az stack group delete --action-on-unmanage decides, not what the
// stack was made with, and nothing said is detach.
func TestDeletingAStack(t *testing.T) {
	for query, stays := range map[string]bool{
		"": true, "&unmanageAction.Resources=detach": true, "&unmanageAction.Resources=delete": false,
	} {
		srv, _ := newTestServer(t)
		group(t, srv, "rg")
		id := stackPath("rg", "st")
		putStack(t, srv, "", id, stackBody("delete", nil, nsgIn("a")))
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+id+"?api-version=2025-07-01"+query, nil)
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 || there(t, srv, id) || there(t, srv, groupNSG("rg", "a")) != stays {
			t.Errorf("%q: status %d, stack there %v, resource there %v", query, res.StatusCode, there(t, srv, id), there(t, srv, groupNSG("rg", "a")))
		}
	}
}

func TestDenySettingsDecide(t *testing.T) {
	child := map[string]any{"properties": map[string]any{"access": "Allow", "protocol": "*", "direction": "Inbound", "priority": 100,
		"sourceAddressPrefix": "*", "destinationAddressPrefix": "*", "sourcePortRange": "*", "destinationPortRange": "*"}}
	body := map[string]any{"location": "eastus", "tags": map[string]any{"a": "b"}}
	for _, c := range []struct {
		name            string
		deny            map[string]any
		as, method, on  string
		wantsStatus     int
		mustNotBeDenied bool
	}{
		{"delete under denyDelete", map[string]any{"mode": "denyDelete"}, somebody, "DELETE", "", 403, false},
		{"the default identity too", map[string]any{"mode": "denyDelete"}, "", "DELETE", "", 403, false},
		{"write under denyDelete", map[string]any{"mode": "denyDelete"}, somebody, "PUT", "", 0, true},
		{"write under denyWriteAndDelete", map[string]any{"mode": "denyWriteAndDelete"}, somebody, "PUT", "", 403, false},
		{"read", map[string]any{"mode": "denyWriteAndDelete"}, somebody, "GET", "", 0, true},
		{"nobody is stopped by none", map[string]any{"mode": "none"}, somebody, "DELETE", "", 0, true},
		{"an excluded principal", map[string]any{"mode": "denyDelete", "excludedPrincipals": []any{letThrough}}, letThrough, "DELETE", "", 0, true},
		{"not excluded", map[string]any{"mode": "denyDelete", "excludedPrincipals": []any{letThrough}}, somebody, "DELETE", "", 403, false},
		{"an excluded action", map[string]any{"mode": "denyDelete", "excludedActions": []any{"Microsoft.Network/networkSecurityGroups/delete"}}, somebody, "DELETE", "", 0, true},
		{"another action excluded", map[string]any{"mode": "denyDelete", "excludedActions": []any{"Microsoft.Network/virtualNetworks/delete"}}, somebody, "DELETE", "", 403, false},
		{"a child", map[string]any{"mode": "denyWriteAndDelete"}, somebody, "PUT", "/securityRules/r", 0, true},
		{"a child with applyToChildScopes", map[string]any{"mode": "denyWriteAndDelete", "applyToChildScopes": true}, somebody, "PUT", "/securityRules/r", 403, false},
		{"the whole group", map[string]any{"mode": "denyDelete"}, somebody, "DELETE", "group", 403, false},
	} {
		srv, _ := newTestServer(t)
		group(t, srv, "rg")
		putStack(t, srv, "", stackPath("rg", "st"), stackBody("detach", c.deny, nsgIn("a")))
		path, send := groupNSG("rg", "a")+c.on, any(body)
		if c.on == "group" {
			path = rgPath("rg")
		} else if c.on != "" {
			send = child
		}
		if c.method != "PUT" {
			send = nil
		}
		code, got := asPrincipal(t, srv, c.as, c.method, path, send)
		if c.mustNotBeDenied && code >= 400 || c.wantsStatus != 0 && (code != c.wantsStatus || errorCode(got) != "DenyAssignmentAuthorizationFailed") {
			t.Errorf("%s: %d %v", c.name, code, got)
		}
	}
}

// A template is no way round a deny assignment, and the stack's own is none in
// its own way.
func TestDenySettingsAndTemplates(t *testing.T) {
	srv, _ := newTestServer(t)
	group(t, srv, "rg")
	id := stackPath("rg", "st")
	deny := map[string]any{"mode": "denyWriteAndDelete"}
	putStack(t, srv, "", id, stackBody("delete", deny, nsgIn("a"), nsgIn("b")))
	code, got := asPrincipal(t, srv, somebody, http.MethodPut, deploymentID("rg", "d"),
		map[string]any{"properties": map[string]any{"mode": "Incremental", "template": stackTemplateOf(nsgIn("a"))}})
	if code != 403 || errorCode(got) != "DenyAssignmentAuthorizationFailed" {
		t.Errorf("a deployment over it = %d %v", code, got)
	}
	if p := putStack(t, srv, somebody, stackPath("rg", "two"), stackBody("delete", nil, nsgIn("c"))); p["provisioningState"] != "succeeded" {
		t.Errorf("another stack = %v", p)
	}
	code, got = asPrincipal(t, srv, somebody, http.MethodPut, stackPath("rg", "two"), stackBody("delete", nil, nsgIn("a")))
	if code != 403 {
		t.Errorf("another stack over it = %d %v", code, got)
	}
	if p := putStack(t, srv, "", id, stackBody("delete", deny, nsgIn("a"))); p["provisioningState"] != "succeeded" || there(t, srv, groupNSG("rg", "b")) {
		t.Errorf("the stack itself = %v", p)
	}
}

func TestAContributorMayNotManageDenySettings(t *testing.T) {
	srv, _ := newEnforcingTestServer(t, "")
	group(t, srv, "rg")
	assign(t, srv, rgPath("rg"), roleContrib, appPrincipal)
	id := stackPath("rg", "st")
	deny := map[string]any{"mode": "denyDelete"}
	if code, got := asPrincipal(t, srv, appPrincipal, http.MethodPut, id, stackBody("delete", deny, nsgIn("a"))); code != 403 ||
		!strings.Contains(errorMessage(got), "manageDenySetting") {
		t.Errorf("with deny settings = %d %v", code, got)
	}
	putStack(t, srv, appPrincipal, id, stackBody("delete", nil, nsgIn("a")))
	putStack(t, srv, "", id, stackBody("delete", deny, nsgIn("a")))
	if code, got := asPrincipal(t, srv, appPrincipal, http.MethodPut, id, stackBody("delete", nil, nsgIn("a"))); code != 403 {
		t.Errorf("taking them off = %d %v", code, got)
	}
	if code, got := asPrincipal(t, srv, appPrincipal, http.MethodDelete, id, nil); code != 403 {
		t.Errorf("deleting the stack = %d %v", code, got)
	}
}

// What a stack deletes it deletes as whoever sent it.
func TestAStackDeletesOnlyWhatItsCallerMay(t *testing.T) {
	srv, _ := newEnforcingTestServer(t, "")
	group(t, srv, "rg", "far")
	assign(t, srv, rgPath("rg"), roleContrib, appPrincipal)
	id := stackPath("rg", "st")
	inner := map[string]any{"type": "Microsoft.Resources/deployments", "apiVersion": "2022-09-01", "name": "inner", "resourceGroup": "far",
		"properties": map[string]any{"mode": "Incremental", "template": stackTemplateOf(nsgIn("a"))}}
	if p := putStack(t, srv, "", id, stackBody("delete", nil, nsgIn("b"), inner)); len(idsIn(p["resources"])) != 2 {
		t.Fatalf("resources = %v", p["resources"])
	}
	p := putStack(t, srv, appPrincipal, id, stackBody("delete", nil, nsgIn("b")))
	if p["provisioningState"] != "failed" || !there(t, srv, groupNSG("far", "a")) {
		t.Errorf("the stack = %v", p)
	}
	if got := idsIn(p["failedResources"]); len(got) != 1 || len(idsIn(p["resources"])) != 2 {
		t.Errorf("failed %v, resources %v", got, p["resources"])
	}
}

func TestDenyAssignmentsAreRead(t *testing.T) {
	srv, _ := newTestServer(t)
	group(t, srv, "rg", "other")
	id := stackPath("rg", "st")
	putStack(t, srv, "", id, stackBody("detach", map[string]any{"mode": "denyDelete", "excludedPrincipals": []any{letThrough},
		"excludedActions": []any{"Microsoft.Network/x/delete"}}, nsgIn("a")))
	list := func(scope, filter string) []any {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+scope+"/providers/Microsoft.Authorization/denyAssignments?api-version=2022-04-01"+filter, nil)
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var got map[string]any
		_ = json.NewDecoder(res.Body).Decode(&got)
		out, ok := got["value"].([]any)
		if !ok {
			t.Fatalf("%s %s = %v", scope, filter, got)
		}
		return out
	}
	all := list(groupNSG("rg", "a"), "")
	if len(all) != 1 {
		t.Fatalf("at the resource = %v", all)
	}
	d := asMap(all[0])
	p := fieldsOf(d, "properties")
	perm := asMap(p["permissions"].([]any)[0])
	if !eq(str(p["scope"]), groupNSG("rg", "a")) || p["isSystemProtected"] != true || p["doNotApplyToChildScopes"] != true ||
		!slices.Equal(stringsIn(perm["actions"]), []string{"*/delete"}) ||
		!slices.Equal(stringsIn(perm["notActions"]), []string{"Microsoft.Authorization/locks/delete", "Microsoft.Network/x/delete"}) ||
		idsIn(p["principals"])[0] != everybody || idsIn(p["excludePrincipals"])[0] != letThrough {
		t.Errorf("the assignment = %v", d)
	}
	for _, c := range []struct {
		scope, filter string
		want          int
	}{
		{rgPath("rg"), "", 1}, {rgPath("other"), "", 0}, {sub, "", 1},
		{rgPath("rg"), "&$filter=atScope()", 0}, {groupNSG("rg", "a"), "&$filter=atScope()", 1},
		{rgPath("rg"), "&$filter=assignedTo('" + letThrough + "')", 0}, {rgPath("rg"), "&$filter=assignedTo('" + somebody + "')", 1},
	} {
		if got := list(c.scope, c.filter); len(got) != c.want {
			t.Errorf("%s %s = %d, want %d", c.scope, c.filter, len(got), c.want)
		}
	}
	one := str(d["id"])
	if code, got := do(t, srv, "GET", one, nil); code != 200 || got["id"] != one {
		t.Errorf("read by id = %d %v", code, got)
	}
	for _, method := range []string{"PUT", "DELETE"} {
		if code, got := do(t, srv, method, one, map[string]any{}); code != 405 {
			t.Errorf("%s = %d %v", method, code, got)
		}
	}
	putStack(t, srv, "", id, stackBody("detach", nil, nsgIn("a")))
	if got := list(sub, ""); len(got) != 0 {
		t.Errorf("after none = %v", got)
	}
}

func TestStacksAreListedAtTheirScopeAndExported(t *testing.T) {
	srv, _ := newTestServer(t)
	group(t, srv, "rg")
	putStack(t, srv, "", stackPath("rg", "st"), stackBody("detach", nil, nsgIn("a")))
	atSub := stackBody("delete", nil, map[string]any{"type": "Microsoft.Resources/resourceGroups", "apiVersion": "2022-09-01", "name": "made", "location": "eastus"})
	atSub["location"] = "eastus"
	subStack := sub + "/providers/Microsoft.Resources/deploymentStacks/top"
	if p := putStack(t, srv, "", subStack, atSub); p["provisioningState"] != "succeeded" || !there(t, srv, rgPath("made")) {
		t.Fatalf("at the subscription = %v", p)
	}
	for scope, name := range map[string]string{rgPath("rg"): "st", sub: "top"} {
		_, got := do(t, srv, "GET", scope+"/providers/Microsoft.Resources/deploymentStacks", nil)
		v, _ := got["value"].([]any)
		if len(v) != 1 || asMap(v[0])["name"] != name {
			t.Errorf("%s lists %v", scope, v)
		}
	}
	code, got := do(t, srv, "POST", stackPath("rg", "st")+"/exportTemplate", nil)
	if code != 200 || len(fieldsOf(got, "template")["resources"].([]any)) != 1 {
		t.Errorf("export = %d %v", code, got)
	}
	code, got = do(t, srv, "POST", stackPath("rg", "not-there")+"/validate", stackBody("detach", nil, nsgIn("z")))
	if code != 200 || len(idsIn(fieldsOf(got, "properties")["validatedResources"])) != 1 || there(t, srv, groupNSG("rg", "z")) {
		t.Errorf("validate = %d %v", code, got)
	}
}

func TestAStackThatSaysNothingUsefulIsRefused(t *testing.T) {
	srv, _ := newTestServer(t)
	group(t, srv, "rg")
	for name, change := range map[string]func(p map[string]any){
		"no deny settings":   func(p map[string]any) { delete(p, "denySettings") },
		"an unknown mode":    func(p map[string]any) { p["denySettings"] = map[string]any{"mode": "denyAll"} },
		"no unmanage action": func(p map[string]any) { delete(p, "actionOnUnmanage") },
		"another scope":      func(p map[string]any) { p["deploymentScope"] = rgPath("other") },
		"no template":        func(p map[string]any) { delete(p, "template") },
	} {
		body := stackBody("detach", nil, nsgIn("a"))
		change(body["properties"].(map[string]any))
		if code, got := do(t, srv, "PUT", stackPath("rg", "st"), body); code != 400 || there(t, srv, stackPath("rg", "st")) {
			t.Errorf("%s = %d %v", name, code, got)
		}
	}
}

// Neither is taken up again: a delete would then be done as nobody, whatever
// its caller may delete.
func TestARestartSettlesStacks(t *testing.T) {
	srv, store := newTestServer(t)
	group(t, srv, "rg")
	for name, state := range map[string]string{"up": stackDeploying, "down": stackDeleting} {
		id := stackPath("rg", name)
		putStack(t, srv, "", id, stackBody("delete", nil, nsgIn(name)))
		_ = store.Update(id, func(b map[string]any) error {
			fieldsOf(b, "properties")["provisioningState"] = state
			return nil
		})
	}
	testServers[srv].settleInterruptedStacks()
	testServers[srv].waitForProvisions()
	for _, name := range []string{"up", "down"} {
		_, got := do(t, srv, "GET", stackPath("rg", name), nil)
		if fieldsOf(got, "properties")["provisioningState"] != "failed" || !there(t, srv, groupNSG("rg", name)) {
			t.Errorf("%s = %v", name, got)
		}
	}
	if code, b := do(t, srv, "DELETE", stackPath("rg", "down"), nil); code != 200 {
		t.Errorf("deleting it again = %d %v", code, b)
	}
}

// A delete of the group is no way round manageDenySetting.
func TestDeletingAGroupDoesNotTakeDenySettingsOff(t *testing.T) {
	srv, _ := newEnforcingTestServer(t, "")
	group(t, srv, "rg", "far")
	assign(t, srv, rgPath("rg"), roleContrib, appPrincipal)
	inner := map[string]any{"type": "Microsoft.Resources/deployments", "apiVersion": "2022-09-01", "name": "inner", "resourceGroup": "far",
		"properties": map[string]any{"mode": "Incremental", "template": stackTemplateOf(nsgIn("a"))}}
	putStack(t, srv, "", stackPath("rg", "st"), stackBody("detach", map[string]any{"mode": "denyDelete"}, inner))
	if code, b := asPrincipal(t, srv, appPrincipal, http.MethodDelete, rgPath("rg"), nil); code != 403 || !strings.Contains(errorMessage(b), "manageDenySetting") {
		t.Errorf("a Contributor = %d %v", code, b)
	}
	if code, b := asPrincipal(t, srv, "", http.MethodDelete, rgPath("rg"), nil); code >= 300 {
		t.Errorf("the default identity = %d %v", code, b)
	}
}

// What a deployment made, and who is in a management group, are Nimbus's own
// records and not a client's to send.
func TestAClientCannotSendNimbussOwnFields(t *testing.T) {
	srv, _ := newTestServer(t)
	group(t, srv, "rg")
	if code, b := do(t, srv, "PUT", groupNSG("rg", "mine"), map[string]any{"location": "eastus", "properties": map[string]any{}}); code >= 300 {
		t.Fatalf("%d %v", code, b)
	}
	forged := []any{map[string]any{"properties": map[string]any{"provisioningState": "Succeeded",
		"targetResource": map[string]any{"id": groupNSG("rg", "mine"), "resourceType": "Microsoft.Network/networkSecurityGroups"}}}}
	inner := map[string]any{"type": "Microsoft.Resources/deployments", "apiVersion": "2022-09-01", "name": "inner", deploymentOps: forged,
		"properties": map[string]any{"mode": "Incremental", "template": stackTemplateOf()}}
	p := putStack(t, srv, "", stackPath("rg", "st"), stackBody("delete", nil, inner))
	if got := idsIn(p["resources"]); len(got) != 0 {
		t.Errorf("the stack took %v", got)
	}
	mg := "/providers/Microsoft.Management/managementGroups/mg"
	do(t, srv, "PUT", mg, map[string]any{"nimbusSubscriptions": []any{DefaultSubscriptionID}})
	if got := serverOf(t, srv).managementGroupMembers("mg"); len(got) != 0 {
		t.Errorf("the group has %v", got)
	}
}

// `nimbus can` says what the server does.
func TestTheExplainerKnowsDenyAssignments(t *testing.T) {
	srv, _ := newEnforcingTestServer(t, "")
	group(t, srv, "rg")
	assign(t, srv, sub, roleOwner, appPrincipal)
	assign(t, srv, sub, roleOwner, letThrough)
	putStack(t, srv, "", stackPath("rg", "st"), stackBody("detach", map[string]any{"mode": "denyDelete", "excludedPrincipals": []any{letThrough}}, nsgIn("a"), nsgIn("b")))
	const nsg = "Microsoft.Network/networkSecurityGroups"
	for _, c := range []struct {
		who, action, on string
		want            bool
	}{
		{letThrough, nsg + "/delete", groupNSG("rg", "b"), true},
		{appPrincipal, nsg + "/write", groupNSG("rg", "a"), true},
		{appPrincipal, nsg + "/read", groupNSG("rg", "a"), true},
		{appPrincipal, nsg + "/delete", rgPath("rg"), true}, // of one that the stack does not manage
		{"", nsg + "/delete", groupNSG("rg", "a"), false},
		{appPrincipal, nsg + "/delete", groupNSG("rg", "a"), false},
		{appPrincipal, "Microsoft.Resources/subscriptions/resourceGroups/delete", rgPath("rg"), false},
	} {
		got := serverOf(t, srv).ExplainOne(c.who, c.action, c.on)
		if got.Allowed != c.want || !c.want && !strings.Contains(got.Reason, "deny assignment") {
			t.Errorf("%s %s on %s: %+v", c.who, c.action, c.on, got)
		}
		if strings.HasSuffix(c.action, "/delete") && c.want && c.on != rgPath("rg") || !c.want {
			if code, b := asPrincipal(t, srv, c.who, http.MethodDelete, c.on, nil); (code < 300) != c.want {
				t.Errorf("DELETE %s as %q = %d %v", c.on, c.who, code, b)
			}
		}
	}
}
