package azure

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

const identityBase = "http://host.docker.internal:4705"

// askIdentity is msal's request (1.39.0, _obtain_token_on_app_service).
func askIdentity(t *testing.T, s *Server, env map[string]string, extra string) (int, map[string]any) {
	t.Helper()
	path, ok := strings.CutPrefix(env["IDENTITY_ENDPOINT"], identityBase)
	if !ok {
		t.Fatalf("IDENTITY_ENDPOINT is %q", env["IDENTITY_ENDPOINT"])
	}
	req := httptest.NewRequest("GET", path+"?api-version=2019-08-01&resource="+url.QueryEscape("https://vault.azure.net")+extra, nil)
	req.Header.Set("X-IDENTITY-HEADER", env["IDENTITY_HEADER"])
	req.Header.Set("Metadata", "true")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	var doc map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &doc)
	return w.Code, doc
}

func principalOf(t *testing.T, s *Server, id string) string {
	t.Helper()
	res, err := s.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(res.Body, &body)
	return str(mapAt(body, "identity")["principalId"])
}

func TestAWebAppGetsATokenForItsIdentity(t *testing.T) {
	s, f := newWebRunServer(t)
	s.cfg.RegistryTokenURL, s.cfg.EnforceIAM = identityBase, false
	id := webRunSite + "app"
	put := func(identity string) map[string]string {
		t.Helper()
		putResource(t, s, id, `{"location":"eastus","kind":"app,linux,container"`+identity+
			`,"properties":{"siteConfig":{"linuxFxVersion":"DOCKER|nginx:alpine"}}}`)
		s.waitForProvisions()
		opts, ok := runFor(t, f, id)
		if !ok {
			t.Fatal("no container")
		}
		return opts.Env
	}
	if env := put(``); env["IDENTITY_ENDPOINT"] != "" || env["IDENTITY_HEADER"] != "" {
		t.Errorf("an app with no identity is told of one: %v", env)
	}
	env := put(`,"identity":{"type":"SystemAssigned"}`)
	code, doc := askIdentity(t, s, env, "")
	claims := bearerClaims("Bearer " + str(doc["access_token"]))
	if code != 200 || principalOf(t, s, id) == "" || claims["oid"] != principalOf(t, s, id) || claims["aud"] != "https://vault.azure.net" {
		t.Fatalf("token = %d %v", code, claims)
	}
	if _, isText := doc["expires_on"].(string); !isText || doc["token_type"] != "Bearer" || str(doc["client_id"]) == "" {
		t.Errorf("the answer is %v", doc)
	}
	// The record can say who calls, as for a VM.
	req := httptest.NewRequest("GET", id, nil)
	req.Header.Set("Authorization", "Bearer "+str(doc["access_token"]))
	if got := s.callerResource(req); !eq(got, id) {
		t.Errorf("the caller is %q", got)
	}

	for name, change := range map[string]func(map[string]string){
		"no header":     func(e map[string]string) { e["IDENTITY_HEADER"] = "" },
		"another app's": func(e map[string]string) { e["IDENTITY_HEADER"] = s.identityHeader(id+"2", inMain) },
		"a header made up": func(e map[string]string) {
			who, _, _ := strings.Cut(env["IDENTITY_HEADER"], ".")
			e["IDENTITY_HEADER"] = who + ".00"
		},
		"no signature":      func(e map[string]string) { e["IDENTITY_HEADER"], _, _ = strings.Cut(env["IDENTITY_HEADER"], ".") },
		"not even readable": func(e map[string]string) { e["IDENTITY_HEADER"] = "%%%" },
	} {
		e := map[string]string{"IDENTITY_ENDPOINT": env["IDENTITY_ENDPOINT"], "IDENTITY_HEADER": env["IDENTITY_HEADER"]}
		change(e)
		if code, doc := askIdentity(t, s, e, ""); code == 200 || doc["access_token"] != nil {
			t.Errorf("%s: %d %v", name, code, doc)
		}
	}
	req = httptest.NewRequest("GET", appIdentityPath+"?resource=x", nil)
	req.Header.Set("X-IDENTITY-HEADER", env["IDENTITY_HEADER"])
	w := httptest.NewRecorder()
	if s.ServeHTTP(w, req); w.Code != http.StatusBadRequest {
		t.Errorf("no api-version = %d", w.Code)
	}
	// Taken away again: the running code's header gets nothing.
	put(`,"identity":{"type":"None"}`)
	if code, _ := askIdentity(t, s, env, ""); code != 400 {
		t.Errorf("a token for an identity that is gone = %d", code)
	}
}

func TestAnAppNamesTheSharedIdentityItWants(t *testing.T) {
	s, f := newWebRunServer(t)
	s.cfg.RegistryTokenURL = identityBase
	shared := "/subscriptions/" + DefaultSubscriptionID + "/resourceGroups/rgweb/providers/Microsoft.ManagedIdentity/userAssignedIdentities/one"
	putResource(t, s, shared, `{"location":"eastus"}`)
	id := webRunSite + "app"
	putResource(t, s, id, `{"location":"eastus","kind":"app,linux,container","identity":{"type":"UserAssigned","userAssignedIdentities":{"`+shared+`":{}}},
		"properties":{"siteConfig":{"linuxFxVersion":"DOCKER|nginx:alpine"}}}`)
	s.waitForProvisions()
	opts, _ := runFor(t, f, id)
	res, _ := s.store.Get(shared)
	var body map[string]any
	_ = json.Unmarshal(res.Body, &body)
	props := mapAt(body, "properties")
	principal, client := str(props["principalId"]), str(props["clientId"])
	// "If all ID parameters are omitted, the system-assigned identity is used",
	// and it has none.
	for extra, want := range map[string]int{
		"": 400, "&client_id=" + client: 200, "&principal_id=" + principal: 200, "&object_id=" + principal: 200,
		"&mi_res_id=" + url.QueryEscape(shared): 200, "&client_id=" + principal: 400, "&mi_res_id=" + url.QueryEscape(id): 400,
	} {
		code, doc := askIdentity(t, s, opts.Env, extra)
		if code != want || want == 200 && bearerClaims("Bearer " + str(doc["access_token"]))["oid"] != principal {
			t.Errorf("%q = %d %v, want %d", extra, code, doc, want)
		}
	}
}

// Every container of an app and of a job is told, and identitySettings say which
// of them may have a token.
func TestIdentitySettingsDecideWhichContainersGetAToken(t *testing.T) {
	srv, s, f := newJobServer(t, nil)
	f.Images["img0"] = true
	s.cfg.RegistryTokenURL = identityBase
	for lifecycle, may := range map[string]string{"": "init main", "All": "init main", "Init": "init", "Main": "main", "None": ""} {
		job := jobBody(func(cfg, tmpl map[string]any) {
			if lifecycle != "" {
				cfg["identitySettings"] = []any{map[string]any{"identity": "system", "lifecycle": lifecycle}}
			}
			tmpl["initContainers"] = []any{map[string]any{"name": "first", "image": "img0"}}
		})
		job["identity"] = map[string]any{"type": "SystemAssigned"}
		mustPut(t, srv, jobID, job)
		ends(f, 0)
		startJob(t, srv, nil)
		s.waitForJobs()
		got := map[string]bool{}
		for _, r := range f.Runs {
			if r.Env["IDENTITY_HEADER"] == "" {
				continue
			}
			phase := "main"
			if r.Image == "img0" {
				phase = "init"
			}
			code, _ := askIdentity(t, s, r.Env, "")
			got[phase] = code == 200
		}
		for _, phase := range []string{"init", "main"} {
			if yes, seen := got[phase]; !seen || yes != strings.Contains(may, phase) {
				t.Errorf("lifecycle %q: %s containers get a token: %v (told: %v)", lifecycle, phase, yes, seen)
			}
		}
	}
}

func TestAContainerAppAndItsSidecarsAreTold(t *testing.T) {
	srv, f := newAppServer(t)
	s := serverOf(t, srv)
	s.cfg.RegistryTokenURL = identityBase
	app := delRG + "/providers/Microsoft.App/containerApps/withid"
	mustPut(t, srv, delRG, map[string]any{"location": "eastus"})
	mustPut(t, srv, envPath, map[string]any{"location": "eastus"})
	f.Images["img"] = true
	mustPut(t, srv, app, map[string]any{"location": "eastus", "identity": map[string]any{"type": "SystemAssigned"}, "properties": map[string]any{
		"managedEnvironmentId": envPath, "template": map[string]any{"containers": []any{
			map[string]any{"name": "a", "image": "img"}, map[string]any{"name": "b", "image": "img"}}}}})
	s.waitForProvisions()
	told := 0
	for _, r := range f.Runs {
		if r.Labels[docker.LabelResource] == app {
			if code, _ := askIdentity(t, s, r.Env, ""); code == 200 {
				told++
			}
		}
	}
	if told != 2 {
		t.Errorf("%d containers can get a token, want 2", told)
	}
}
