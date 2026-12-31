package azure

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

// The managed identity of code that runs in a web app, a function app, a
// container app or a job.
//
// The platform gives such code two variables, IDENTITY_ENDPOINT and
// IDENTITY_HEADER, and the code asks the first for a token with the second in
// X-IDENTITY-HEADER (app-service/overview-managed-identity and
// container-apps/managed-identity, read 2026-12-27; msal 1.39.0,
// _obtain_token_on_app_service). A VM has another address and other rules; see
// vm_identity.go, whose tokens these are.
//
// The header's value says whose code it is and is made with the server's
// secret, so nobody can write one. It is on the plain HTTP listener because a
// client need not trust Nimbus's certificate before it has a token.
const appIdentityPath = "/msi/token"

// The two kinds of container that a container app's identitySettings tell apart.
const (
	inInit = "init"
	inMain = "main"
)

// withIdentity adds the two variables to what a container of the resource gets,
// where the resource has an identity. Without one the client libraries must not
// find them, or they stop there and do not try the next credential.
func (s *Server) withIdentity(env map[string]string, id, phase string) map[string]string {
	if s.cfg.RegistryTokenURL == "" {
		return env
	}
	res, err := s.store.Get(id)
	var body map[string]any
	if err != nil || json.Unmarshal(res.Body, &body) != nil {
		return env
	}
	if system, users := identitiesOf(id, body); system == nil && len(users) == 0 {
		return env
	}
	if env == nil {
		env = map[string]string{}
	}
	env["IDENTITY_ENDPOINT"] = s.cfg.RegistryTokenURL + appIdentityPath
	env["IDENTITY_HEADER"] = s.identityHeader(id, phase)
	return env
}

func (s *Server) identityHeader(id, phase string) string {
	who := base64.RawURLEncoding.EncodeToString([]byte(phase + " " + strings.ToLower(id)))
	mac := hmac.New(sha256.New, s.callerSecret)
	mac.Write([]byte("identity header " + who))
	return who + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) serveAppIdentity(w http.ResponseWriter, r *http.Request) string {
	refuse := func(status int, message string) string {
		writeJSON(w, status, map[string]any{"statusCode": status, "message": message})
		return "identity token refused: " + message
	}
	header := r.Header.Get("X-IDENTITY-HEADER")
	who, _, _ := strings.Cut(header, ".")
	plain, _ := base64.RawURLEncoding.DecodeString(who)
	phase, id, _ := strings.Cut(string(plain), " ")
	if !hmac.Equal([]byte(header), []byte(s.identityHeader(id, phase))) {
		return refuse(401, "X-IDENTITY-HEADER is not the value of IDENTITY_HEADER")
	}
	res, err := s.store.Get(id)
	var body map[string]any
	if err != nil || json.Unmarshal(res.Body, &body) != nil {
		return refuse(400, "the resource this code ran for is gone")
	}
	q := r.URL.Query()
	if r.Method != http.MethodGet || q.Get("resource") == "" || q.Get("api-version") != "2019-08-01" {
		return refuse(400, "the request must be a GET with a resource and api-version=2019-08-01")
	}
	system, users := identitiesOf(res.ID, body)
	ident, ok := pickIdentity(system, users, q.Get("client_id"), q.Get("principal_id")+q.Get("object_id"), q.Get("mi_res_id"))
	if !ok || !identityIsFor(body, ident, eq(ident.resourceID, res.ID), phase) {
		return refuse(400, res.Name+" has no managed identity that matches the request")
	}
	doc := s.identityToken(res.ID, q.Get("resource"), ident)
	writeJSON(w, 200, map[string]any{
		"access_token": doc["access_token"], "expires_on": doc["expires_on"],
		"resource": doc["resource"], "token_type": "Bearer", "client_id": ident.clientID,
	})
	return "identity token for " + res.Name
}

// identityIsFor reads a container app's or a job's identitySettings, which say
// in which containers the code may use an identity: All, Init, Main or None.
func identityIsFor(body map[string]any, ident vmIdentity, system bool, phase string) bool {
	props, _ := body["properties"].(map[string]any)
	cfg, _ := props["configuration"].(map[string]any)
	for _, raw := range toList(cfg["identitySettings"]) {
		e, _ := raw.(map[string]any)
		if name := str(e["identity"]); eq(name, ident.resourceID) || system && eq(name, "system") {
			lifecycle := str(e["lifecycle"])
			return lifecycle == "" || eq(lifecycle, "All") || eq(lifecycle, phase)
		}
	}
	return true
}
