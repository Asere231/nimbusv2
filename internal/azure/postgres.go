package azure

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/postgres"
)

// Azure Database for PostgreSQL flexible servers. Until 2026-12-26 they were
// modelled and nothing listened; now each is a real PostgreSQL
// (internal/engines/postgres) that clients reach at its own hostname, on the
// port PostgreSQL clients use, over TLS with Nimbus's certificate
// (postgres_connect.go).
//
// What the service adds to a stock server is what Microsoft's pages say (read
// 2026-12-26): an administrator who is in azure_pg_admin and is no superuser, a
// firewall that lets nobody in until a rule does, parameters, and backups that
// a new server can be made from as of any moment.
//
// go-azure-sdk's postgresql/2025-08-01 and azure-mgmt-postgresqlflexibleservers
// (az 2.92.0) accept 202 alone for every write here, and 202 or 204 for a
// delete.

// PostgresSuffix is the DNS suffix of a flexible server's
// fullyQualifiedDomainName. Real Azure's is postgres.database.azure.com;
// this one stays on *.nimbus.localhost like every other suffix here.
const PostgresSuffix = "postgres.database.nimbus.localhost"

const (
	typePostgresFlexibleServer = "Microsoft.DBforPostgreSQL/flexibleServers"
	typePostgresDatabase       = typePostgresFlexibleServer + "/databases"
	typePostgresFirewall       = typePostgresFlexibleServer + "/firewallRules"
	typePostgresConfig         = typePostgresFlexibleServer + "/configurations"
	typePostgresBackup         = typePostgresFlexibleServer + "/backups"
	typePostgresAdmin          = typePostgresFlexibleServer + "/administrators"

	postgresAdminRole = "azure_pg_admin"
	postgresTimeout   = 10 * time.Minute // an image to pull, or a log to replay

	// Fields of Nimbus's own on the record.
	postgresFresh   = "nimbusCreating"   // nothing of it is worth keeping yet
	postgresRestore = "nimbusRestore"    // what it is being made from
	postgresParams  = "nimbusParameters" // the ones that were set
	postgresKey     = "administratorLoginPassword"
)

// The states a client reads in properties.state.
const (
	postgresReady      = "Ready"
	postgresStopped    = "Stopped"
	postgresStopping   = "Stopping"
	postgresStarting   = "Starting"
	postgresRestarting = "Restarting"
)

// postgresAfter is where a state on its way is going.
func postgresAfter(state string) string {
	switch state {
	case postgresStopping:
		return postgresStopped
	case postgresStarting, postgresRestarting:
		return postgresReady
	}
	return state
}

func registerPostgresHooks(s *Server) {
	s.registerHook(typePostgresFlexibleServer, Hook{
		Backing:      "real",
		CreateStatus: 202,
		UpdateStatus: 202,
		BeforePut:    beforePostgresPut,
		Provision:    func(s *Server, t target, _ map[string]any) error { return s.provisionPostgres(t) },
		Teardown: func(ctx context.Context, s *Server, t target) error {
			s.pgStarts.Cancel(ctx, t.ID)
			return s.postgres.Remove(ctx, t.ID, t.Name)
		},
		AfterPut:    func(s *Server, t target, _ map[string]any) { s.keepPostgresPort("") },
		AfterDelete: func(s *Server, t target, _ map[string]any) { s.keepPostgresPort(t.ID) },
	})
	child := func(typ string, h Hook) {
		h.CreateStatus, h.UpdateStatus = 202, 202
		s.registerHook(typ, h)
	}
	child(typePostgresFirewall, Hook{BeforePut: beforePostgresFirewallPut})
	child(typePostgresDatabase, Hook{Backing: "real", BeforePut: beforePostgresDatabasePut, BeforeDelete: beforePostgresDatabaseDelete})
	child(typePostgresBackup, Hook{Backing: "real", BeforePut: beforePostgresBackupPut, BeforeDelete: beforePostgresBackupDelete})
	child(typePostgresAdmin, Hook{})
}

// --- the server ---------------------------------------------------------------

var (
	postgresName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{1,61}[a-z0-9])$`)
	// 11 and 12 are still offered by Azure, in extended support. They have
	// neither trusted extensions nor, 11, the recovery a restore needs.
	postgresVersions = []string{"13", "14", "15", "16", "17", "18"}
	// The names Azure keeps for itself, and those that SQL does.
	postgresReserved = map[string]bool{"azure_superuser": true, postgres.Superuser: true, postgresAdminRole: true, "admin": true,
		"administrator": true, "root": true, "guest": true, "public": true, "none": true}
)

func beforePostgresPut(s *Server, t target, body, existing map[string]any) *armError {
	props := body["properties"].(map[string]any)
	password, mode := str(props[postgresKey]), str(props["createMode"])
	source, at := str(props["sourceServerResourceId"]), str(props["pointInTimeUTC"])
	// Write-only in Azure: accepted, and never returned.
	for _, key := range []string{postgresKey, "createMode", "pointInTimeUTC", "sourceServerResourceId"} {
		delete(props, key)
	}
	was := objAt(existing, "properties")
	for _, key := range []string{postgresFresh, postgresRestore, postgresParams, "nimbusPasswordSet"} {
		if v, ok := existing[key]; ok {
			body[key] = v
		} else {
			delete(body, key)
		}
	}
	for _, key := range []string{"state", "minorVersion", "fullyQualifiedDomainName"} {
		if v, ok := was[key]; ok {
			props[key] = v
		}
	}
	fresh := existing == nil
	if fresh {
		if !postgresName.MatchString(strings.ToLower(t.Name)) {
			return badRequest("The server name %q is not valid: it has 3 to 63 lowercase letters, digits and hyphens, and neither begins nor ends with a hyphen.", t.Name)
		}
		if other := s.postgresNamed(t.Name); other != nil {
			// The name is a hostname, so it has one owner everywhere. The code
			// and status are Nimbus's choice, as for a vault.
			return &armError{409, "ServerNameAlreadyExists", fmt.Sprintf("The server name %q is already used by %s.", t.Name, other.ID)}
		}
		body[postgresFresh] = true
		props["state"] = "Provisioning"
	}
	if fresh && mode != "" && !eq(mode, "Default") && !eq(mode, "Create") {
		if !eq(mode, "PointInTimeRestore") {
			return badRequest("createMode %s is not supported: Nimbus makes a new server or restores one to a point in time (PointInTimeRestore).", mode)
		}
		if aerr := s.beginPostgresRestore(t, body, source, at); aerr != nil {
			return aerr
		}
	}
	if props["cluster"] != nil {
		return badRequest("An elastic cluster is not supported: Nimbus runs one PostgreSQL for each server.")
	}
	version := str(props["version"])
	switch had := str(was["version"]); {
	case version == "" && had != "":
		props["version"] = had
	case version == "":
		props["version"] = "17" // Nimbus's choice for a client that names none
	case had != "" && version != had:
		return badRequest("The server has PostgreSQL %s, and Nimbus does not upgrade one to %s in place.", had, version)
	default:
		if _, ok := oneOf(version, postgresVersions...); !ok {
			return badRequest("PostgreSQL %s is not supported: Nimbus runs %s.", version, strings.Join(postgresVersions, ", "))
		}
	}

	auth, _ := props["authConfig"].(map[string]any)
	if auth == nil {
		auth = map[string]any{}
		props["authConfig"] = auth
	}
	setDefault(auth, "passwordAuth", "Enabled")
	setDefault(auth, "activeDirectoryAuth", "Disabled")
	login, had := str(props["administratorLogin"]), str(was["administratorLogin"])
	switch {
	case login == "" && had != "":
		props["administratorLogin"] = had
		login = had
	case had != "" && login != had:
		return badRequest("administratorLogin is %s and cannot be changed.", had)
	}
	if eq(str(auth["passwordAuth"]), "Enabled") && body[postgresRestore] == nil && had == "" && (login == "" || password == "") {
		return badRequest("administratorLogin and administratorLoginPassword are required when password authentication is enabled.")
	}
	if low := strings.ToLower(login); login != had && login != "" &&
		(postgresReserved[low] || strings.HasPrefix(low, "pg_") || len(login) > 63 || strings.ContainsFunc(login, unicode.IsControl)) {
		return badRequest("administratorLogin cannot be %q: it has 1 to 63 characters, does not begin with pg_, and is no name the service keeps for itself.", login)
	}
	if password != "" {
		if state := str(props["state"]); !fresh && existing[postgresFresh] == nil && state != postgresReady {
			return s.postgresNotReady(t.Name, state)
		}
		if why := badPostgresPassword(password, login); why != "" {
			return badRequest("administratorLoginPassword %s", why)
		}
		key, err := postgres.Verifier(password)
		if err != nil {
			return badRequest("administratorLoginPassword cannot be used: %v", err)
		}
		props[postgresKey] = key // which put moves to the record's secrets
	}

	network, _ := props["network"].(map[string]any)
	if network == nil {
		network = map[string]any{}
		props["network"] = network
	}
	setDefault(network, "publicNetworkAccess", "Enabled")
	if str(network["delegatedSubnetResourceId"]) != "" {
		network["publicNetworkAccess"] = "Disabled"
	}
	// Every server in Azure has storage, and az reads it off one it restores.
	storage, _ := props["storage"].(map[string]any)
	if storage == nil {
		storage = map[string]any{}
		props["storage"] = storage
	}
	setDefault(storage, "storageSizeGB", 32)
	setDefault(storage, "autoGrow", "Disabled")
	backup, _ := props["backup"].(map[string]any)
	if backup == nil {
		backup = map[string]any{}
		props["backup"] = backup
	}
	setDefault(backup, "backupRetentionDays", 7)
	setDefault(backup, "geoRedundantBackup", "Disabled")
	if d := numberOf(backup["backupRetentionDays"]); d < 7 || d > 35 {
		return badRequest("backupRetentionDays is from 7 to 35.")
	}
	if first := objAt(was, "backup")["earliestRestoreDate"]; first != nil {
		backup["earliestRestoreDate"] = first
	}
	// Derived from the name, so every read agrees with the first one.
	props["fullyQualifiedDomainName"] = strings.ToLower(t.Name) + "." + PostgresSuffix
	return s.openPostgres()
}

func numberOf(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

// badPostgresPassword is Azure's rule: 8 to 128 characters, of three kinds out
// of four, without the login in it. Beyond ASCII a client prepares a password
// in a way Nimbus does not, so it would never match.
func badPostgresPassword(p, login string) string {
	var upper, lower, digit, other int
	for _, r := range p {
		switch {
		case r > unicode.MaxASCII || r < ' ' || r == 0x7f:
			return "has a character outside printable ASCII, which Nimbus does not support."
		case unicode.IsUpper(r):
			upper = 1
		case unicode.IsLower(r):
			lower = 1
		case unicode.IsDigit(r):
			digit = 1
		default:
			other = 1
		}
	}
	switch {
	case len(p) < 8 || len(p) > 128:
		return "must have 8 to 128 characters."
	case upper+lower+digit+other < 3:
		return "must have characters of three of these kinds: uppercase letters, lowercase letters, digits, and others."
	case login != "" && strings.Contains(strings.ToLower(p), strings.ToLower(login)):
		return "must not contain the login."
	}
	return ""
}

// takePostgresKey moves the verifier out of a body that is about to be saved.
func takePostgresKey(body map[string]any, had map[string]string) map[string]string {
	props := objAt(body, "properties")
	key := str(props[postgresKey])
	delete(props, postgresKey)
	if key == "" {
		return had
	}
	return map[string]string{postgresKey: key}
}

// beginPostgresRestore gives a new server what the old one has: everything but
// its network and its firewall. The caller chooses the password of the copy, so
// it takes the right to change the source, whose password they could set too.
// Azure asks for a right on the source as well; which one no page read says.
func (s *Server) beginPostgresRestore(t target, body map[string]any, source, at string) *armError {
	res, err := s.store.Get(source)
	found := source != "" && err == nil && eq(res.Type, typePostgresFlexibleServer) && !beingDeleted(res)
	if s.cfg.EnforceIAM && (!found || !s.mayWritePostgres(t, res.ID)) {
		// One answer for both, or it would say which servers there are.
		return &armError{http.StatusForbidden, "LinkedAuthorizationFailed", fmt.Sprintf("sourceServerResourceId %q is not a server you can restore from: "+
			"it does not exist, or you may not perform %s/write on it.", source, typePostgresFlexibleServer)}
	}
	if !found {
		return badRequest("sourceServerResourceId %q is not a server that can be restored from.", source)
	}
	var from map[string]any
	_ = json.Unmarshal(res.Body, &from)
	was, props := objAt(from, "properties"), objAt(body, "properties")
	if state := str(was["state"]); state != postgresReady && state != postgresStopped {
		return s.postgresNotReady(res.Name, state)
	}
	when := time.Now().UTC()
	if at != "" {
		if when, err = time.Parse(time.RFC3339, at); err != nil {
			return badRequest("pointInTimeUTC %q is not a time.", at)
		}
	}
	first, _ := time.Parse(time.RFC3339Nano, str(objAt(was, "backup")["earliestRestoreDate"]))
	if first.IsZero() || when.Before(first) || when.After(time.Now()) {
		return badRequest("pointInTimeUTC %s is outside what %s can be restored to: from %s until now.",
			when.Format(time.RFC3339), res.Name, first.Format(time.RFC3339Nano))
	}
	for _, key := range []string{"version", "administratorLogin"} {
		props[key] = was[key]
	}
	for _, key := range []string{"storage", "backup", "authConfig"} {
		if props[key] == nil && was[key] != nil {
			props[key] = deepCopy(objAt(was, key))
		}
	}
	delete(objAt(props, "backup"), "earliestRestoreDate")
	if body["sku"] == nil {
		body["sku"] = from["sku"]
	}
	if p := from[postgresParams]; p != nil {
		body[postgresParams] = p
	}
	body[postgresRestore] = map[string]any{"source": res.ID, "at": when.Format(time.RFC3339Nano)}
	return nil
}

// mayWritePostgres asks for the caller of t about a server, by the id it is
// stored under and not by what the caller wrote.
func (s *Server) mayWritePostgres(t target, id string) bool {
	at := url.URL{Path: id}
	if parsed, ok := parseTarget(at.Path); !ok || parsed.Kind != "resource" || !eq(parsed.Type, typePostgresFlexibleServer) {
		return false
	}
	req, err := http.NewRequest(http.MethodPut, s.cfg.PublicURL+at.EscapedPath(), strings.NewReader("{}"))
	if err != nil {
		return false
	}
	if t.caller != "" {
		req.Header.Set("Authorization", t.caller)
	}
	denial, _ := s.authorize(req)
	return denial == nil
}

func (s *Server) postgresNotReady(name, state string) *armError {
	return &armError{http.StatusConflict, "ServerIsNotReady", fmt.Sprintf(
		"The server %s is %s, and this needs it to be Ready. (Nimbus's wording.)", name, state)}
}

// postgresNamed is the server a hostname or a name belongs to.
func (s *Server) postgresNamed(name string) *core.Resource {
	for _, r := range s.store.List(func(r *core.Resource) bool {
		return eq(r.Type, typePostgresFlexibleServer) && strings.EqualFold(r.Name, name)
	}) {
		return r
	}
	return nil
}

func (s *Server) postgresBody(id string) (name string, body map[string]any) {
	res, err := s.store.Get(id)
	if err != nil || json.Unmarshal(res.Body, &body) != nil {
		return "", nil
	}
	return res.Name, body
}

// postgresServer is the record as the engine wants it.
func (s *Server) postgresServer(id string) (postgres.Server, map[string]any, bool) {
	res, err := s.store.Get(id)
	if err != nil {
		return postgres.Server{}, nil, false
	}
	var body map[string]any
	_ = json.Unmarshal(res.Body, &body)
	props := objAt(body, "properties")
	srv := postgres.Server{ID: res.ID, Name: res.Name, Version: str(props["version"]), AdminRole: postgresAdminRole,
		Admin: str(props["administratorLogin"]), Verifier: res.Secrets[postgresKey], Parameters: map[string]string{}}
	for name, v := range objAt(body, postgresParams) {
		switch name {
		case paramExtensions:
			srv.Extensions = splitList(str(v))
		case paramSecure:
		default:
			srv.Parameters[name] = str(v)
		}
	}
	return srv, body, true
}

// provisionPostgres carries out a write: a create, a restore, or a new
// password. It is what a restart does again for one that was not finished.
func (s *Server) provisionPostgres(t target) error {
	ctx, cancel := context.WithTimeout(context.Background(), postgresTimeout)
	defer cancel()
	ctx, end, err := s.pgStarts.Begin(ctx, t.ID)
	defer end()
	if err != nil {
		return err
	}
	srv, body, ok := s.postgresServer(t.ID)
	if !ok || !s.store.Wanted(t.ID) {
		return errors.New("the server was deleted before it started")
	}
	state := str(objAt(body, "properties")["state"])
	switch {
	case body[postgresFresh] == true:
		// What a server of this name left, or an attempt that was cut short.
		if err := s.postgres.Remove(ctx, srv.ID, srv.Name); err != nil {
			return err
		}
		if from := objAt(body, postgresRestore); len(from) > 0 {
			source, _, found := s.postgresServer(str(from["source"]))
			if !found {
				return errors.New("the server to restore from is gone")
			}
			// One at a time with whatever else is done to that server.
			sctx, free, err := s.pgStarts.Begin(ctx, source.ID)
			if err == nil {
				at, _ := time.Parse(time.RFC3339Nano, str(from["at"]))
				err = s.postgres.Restore(sctx, srv, source, at)
			}
			free()
			if err != nil {
				return err
			}
		} else if err := s.postgres.Start(ctx, srv); err != nil {
			return err
		}
		if err := s.takePostgresBackup(ctx, srv.ID); err != nil {
			return err
		}
	case postgresAfter(state) == postgresStopped:
		return nil
	case s.postgres.Get(t.ID) == nil:
		if err := s.postgres.Start(ctx, srv); err != nil {
			return err
		}
	case srv.Verifier != "" && body["nimbusPasswordSet"] != passwordMark(srv.Verifier):
		if err := s.postgres.SetAdmin(ctx, srv); err != nil {
			return err
		}
	}
	return s.settlePostgres(ctx, t.ID, srv.Verifier)
}

// passwordMark says which password a server has had set, so that a later write
// about something else does not set it again over one changed in SQL.
func passwordMark(verifier string) string {
	if verifier == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(verifier))
	return hex.EncodeToString(sum[:6])
}

// settlePostgres writes down that a server is up, and what is in it.
func (s *Server) settlePostgres(ctx context.Context, id, verifier string) error {
	params, err := s.postgres.Parameters(ctx, id)
	if err != nil {
		return err
	}
	minor := ""
	for _, p := range params {
		if p.Name == "server_version" {
			_, minor, _ = strings.Cut(p.Setting, ".")
		}
	}
	err = s.store.Update(id, func(body map[string]any) error {
		delete(body, postgresFresh)
		delete(body, postgresRestore)
		if verifier != "" {
			body["nimbusPasswordSet"] = passwordMark(verifier)
		}
		props := objAt(body, "properties")
		props["state"], props["minorVersion"] = postgresReady, minor
		return nil
	})
	s.syncPostgresDatabases(ctx, id)
	return err
}

// --- stop, start and restart ----------------------------------------------------

var postgresVerbs = map[string]struct{ from, during string }{
	"stop":    {postgresReady, postgresStopping},
	"start":   {postgresStopped, postgresStarting},
	"restart": {postgresReady, postgresRestarting},
}

func (s *Server) postgresAction(w http.ResponseWriter, t target) bool {
	verb, ok := postgresVerbs[strings.ToLower(t.Action)]
	if !ok || !eq(t.Type, typePostgresFlexibleServer+"/"+t.Action) {
		return false
	}
	r, err := s.store.Get(t.ID)
	if err != nil {
		return false
	}
	t.ID, t.Name = r.ID, r.Name // the casing the engine knows it by
	if aerr := s.refuseWhileDeleting(t); aerr != nil {
		writeError(w, aerr.Status, aerr.Code, "%s", aerr.Message)
		return true
	}
	state := ""
	// In one step with asking what it is: two verbs at once are one too many.
	err = s.store.Update(t.ID, func(body map[string]any) error {
		props := objAt(body, "properties")
		state = str(props["state"])
		if str(props["provisioningState"]) == stateCreating {
			state = "being changed"
		}
		if state != verb.from {
			return errNoChange
		}
		props["state"] = verb.during
		return nil
	})
	if err != nil {
		writeError(w, 409, "ServerIsNotReady", "The server %s is %s, and one can %s only when it is %s. (Nimbus's wording.)",
			t.Name, state, strings.ToLower(t.Action), verb.from)
		return true
	}
	op := s.ops.startTo(postgresAfter(verb.during), t.ID)
	s.provisions.Add(1)
	go func() {
		defer s.provisions.Done()
		s.ops.finish(op.ID, s.carryOutPostgres(t.ID))
	}()
	s.markAsyncOperation(w, t, op)
	w.WriteHeader(202)
	return true
}

// carryOutPostgres takes a server where its state says it is going.
func (s *Server) carryOutPostgres(id string) *armError {
	ctx, cancel := context.WithTimeout(context.Background(), postgresTimeout)
	defer cancel()
	ctx, end, err := s.pgStarts.Begin(ctx, id)
	defer end()
	if err != nil || !s.store.Wanted(id) {
		return nil // a delete, or Nimbus stopping, and a restart finishes it
	}
	srv, body, _ := s.postgresServer(id)
	after := postgresAfter(str(objAt(body, "properties")["state"]))
	if after == postgresStopped {
		err = s.postgres.Stop(ctx, id, srv.Name)
	} else {
		srv.Verifier = "" // the data has it
		if err = s.postgres.Start(ctx, srv); err == nil {
			err = s.settlePostgres(ctx, id, "")
		}
	}
	if err != nil {
		after = postgresStopped // it is not up, and can be started again
		if s.postgres.Get(id) != nil {
			after = postgresReady
		}
	}
	_ = s.store.Update(id, func(body map[string]any) error {
		objAt(body, "properties")["state"] = after
		return nil
	})
	if err != nil {
		return &armError{Status: 500, Code: "ServerOperationFailed", Message: err.Error()}
	}
	return nil
}

// adoptPostgres takes over the servers a --persist run left, and finishes what
// it was doing to them. One that a write left unfinished is provisioned again
// like any other type.
func (s *Server) adoptPostgres(ctx context.Context, mine func(string) bool) {
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typePostgresFlexibleServer) && mine(r.ID) }) {
		srv, body, _ := s.postgresServer(r.ID)
		state := str(objAt(body, "properties")["state"])
		if r.Deleting || provisioningStateOf(r) == stateCreating || body[postgresFresh] != nil || state == "" {
			continue
		}
		up := s.postgres.Adopt(ctx, srv)
		if postgresAfter(state) == state && up == (state == postgresReady) {
			continue
		}
		s.provisions.Add(1)
		go func() {
			defer s.provisions.Done()
			if aerr := s.carryOutPostgres(r.ID); aerr != nil {
				s.setProvisioningState(r.ID, "Failed")
			}
		}()
	}
}

// removePostgres removes every server, as a Nimbus that keeps nothing stops.
func (s *Server) removePostgres(ctx context.Context) {
	s.pgStarts.Close(ctx)
	done := make(chan struct{})
	all := s.store.List(func(r *core.Resource) bool { return eq(r.Type, typePostgresFlexibleServer) })
	for _, r := range all {
		go func() {
			_ = s.postgres.Remove(ctx, r.ID, r.Name)
			done <- struct{}{}
		}()
	}
	for range all {
		<-done
	}
}

func (s *Server) postgresNameAction(t target, body map[string]any) (any, bool) {
	if !eq(t.Action, "checkNameAvailability") || !strings.HasPrefix(strings.ToLower(t.Type), "microsoft.dbforpostgresql/") {
		return nil, false
	}
	name := str(body["name"])
	out := map[string]any{"name": name, "nameAvailable": true, "reason": "", "message": ""}
	if !postgresName.MatchString(name) {
		out["nameAvailable"], out["reason"], out["message"] = false, "Invalid", "The name has 3 to 63 lowercase letters, digits and hyphens."
	} else if s.postgresNamed(name) != nil {
		out["nameAvailable"], out["reason"], out["message"] = false, "AlreadyExists", "Specified server name is already used."
	}
	return out, true
}
