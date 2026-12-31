package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/postgres"
)

// What belongs to a flexible server: firewall rules, databases, parameters and
// backups. Databases are Postgres's own, so the records follow what is there:
// one made in SQL is listed too.

// readyPostgres is the server a child belongs to, when it can be asked.
func (s *Server) readyPostgres(id string) (map[string]any, *armError) {
	name, body := s.postgresBody(id)
	if state := str(objAt(body, "properties")["state"]); state != postgresReady || s.postgres.Get(id) == nil {
		return nil, s.postgresNotReady(name, state)
	}
	return body, nil
}

func postgresContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 2*time.Minute)
}

// postgresError is an answer from what Postgres said, or from Docker.
func postgresError(err error) *armError {
	var sql *postgres.SQLError
	if errors.As(err, &sql) {
		return badRequest("PostgreSQL refused it: %s", sql.Message)
	}
	return &armError{http.StatusInternalServerError, "InternalServerError", err.Error()}
}

func beforePostgresFirewallPut(s *Server, t target, body, _ map[string]any) *armError {
	_, server := s.postgresBody(t.ParentID)
	if str(objAt(server, "properties", "network")["delegatedSubnetResourceId"]) != "" {
		return badRequest("Firewall rule operations cannot be requested for a private access enabled server.")
	}
	props := body["properties"].(map[string]any)
	first, err1 := netip.ParseAddr(str(props["startIpAddress"]))
	last, err2 := netip.ParseAddr(str(props["endIpAddress"]))
	if err1 != nil || err2 != nil || !first.Is4() || !last.Is4() || last.Less(first) {
		return badRequest("startIpAddress and endIpAddress are IPv4 addresses, the first not after the last.")
	}
	return nil
}

// --- databases ------------------------------------------------------------------

// postgresOwnDatabases are the service's, and those Postgres itself needs.
var postgresOwnDatabases = []string{"postgres", "azure_maintenance", "azure_sys", "template0", "template1"}

var postgresLocale = regexp.MustCompile(`^[A-Za-z0-9_.@ -]+$`)

func beforePostgresDatabasePut(s *Server, t target, body, existing map[string]any) *armError {
	props, was := body["properties"].(map[string]any), objAt(existing, "properties")
	for key, value := range map[string]string{"charset": "UTF8", "collation": "en_US.utf8"} {
		if had := str(was[key]); had != "" {
			value = had
		}
		if str(props[key]) == "" {
			props[key] = value
		}
		if had := str(was[key]); had != "" && !eq(str(props[key]), had) {
			return badRequest("The %s of a database cannot be changed: %s has %s.", key, t.Name, had)
		}
	}
	if existing != nil {
		return nil
	}
	for _, key := range []string{"charset", "collation"} {
		if !postgresLocale.MatchString(str(props[key])) {
			return badRequest("%q cannot be the %s of a database.", str(props[key]), key)
		}
	}
	if slices.Contains(postgresOwnDatabases, strings.ToLower(t.Name)) || t.Name == "" || len(t.Name) > 63 || strings.ContainsFunc(t.Name, unicode.IsControl) {
		return badRequest("%q cannot be the name of a database.", t.Name)
	}
	if _, aerr := s.readyPostgres(t.ParentID); aerr != nil {
		return aerr
	}
	ctx, cancel := postgresContext()
	defer cancel()
	s.pgData.Lock()
	defer s.pgData.Unlock()
	if err := s.postgres.CreateDatabase(ctx, t.ParentID, postgres.Database{
		Name: t.Name, Charset: str(props["charset"]), Collation: str(props["collation"])}); err != nil {
		return postgresError(err)
	}
	return nil
}

func beforePostgresDatabaseDelete(s *Server, t target) *armError {
	if slices.Contains(postgresOwnDatabases, strings.ToLower(t.Name)) {
		return badRequest("The database %s belongs to the service and cannot be deleted.", t.Name)
	}
	if _, aerr := s.readyPostgres(t.ParentID); aerr != nil {
		return aerr
	}
	name := t.Name
	if r, err := s.store.Get(t.ID); err == nil {
		name = r.Name // Postgres tells Shop from shop, and ARM does not
	}
	ctx, cancel := postgresContext()
	defer cancel()
	if err := s.postgres.DropDatabase(ctx, t.ParentID, name); err != nil {
		return postgresError(err)
	}
	return nil
}

// syncPostgresDatabases makes the records agree with the server.
func (s *Server) syncPostgresDatabases(ctx context.Context, id string) {
	s.pgData.Lock() // or a database being made is found before its record
	defer s.pgData.Unlock()
	there, err := s.postgres.Databases(ctx, id)
	if err != nil {
		return
	}
	names := map[string]bool{}
	for _, db := range there {
		child := id + "/databases/" + db.Name
		names[strings.ToLower(child)] = true
		if s.store.Exists(child) || !s.store.Wanted(id) {
			continue
		}
		s.putPostgresChild(id, typePostgresDatabase, db.Name, map[string]any{"charset": db.Charset, "collation": db.Collation})
	}
	for _, r := range s.store.List(func(r *core.Resource) bool {
		return eq(r.Type, typePostgresDatabase) && strings.EqualFold(r.ParentID, id)
	}) {
		if !names[strings.ToLower(r.ID)] {
			_, _ = s.store.Delete(r.ID)
		}
	}
}

func (s *Server) putPostgresChild(server, typ, name string, props map[string]any) {
	id := server + "/" + typ[strings.LastIndex(typ, "/")+1:] + "/" + name
	props["provisioningState"] = "Succeeded"
	raw, _ := json.Marshal(map[string]any{"id": id, "name": name, "type": typ, "properties": props})
	s.store.Put(&core.Resource{Cloud: "azure", ID: id, Type: typ, Name: name, ParentID: server, Backing: "real", Body: raw})
}

// --- backups ----------------------------------------------------------------------

const (
	backupAutomatic = "Full"
	backupOnDemand  = "Customer On-Demand"
	backupAt        = "nimbusAt" // microseconds, which is the engine's name for one
)

func backupProps(b postgres.Backup, kind string) map[string]any {
	source := "Automatic"
	if kind == backupOnDemand {
		source = "Customer Initiated"
	}
	return map[string]any{"backupType": kind, "completedTime": b.At.Format(time.RFC3339Nano), "source": source,
		backupAt: strconv.FormatInt(b.At.UnixMicro(), 10)}
}

func postgresBackupOf(r *core.Resource) (b postgres.Backup, kind string) {
	props := resourceProps(r)
	n, _ := strconv.ParseInt(str(props[backupAt]), 10, 64)
	return postgres.Backup{At: time.UnixMicro(n).UTC()}, str(props["backupType"])
}

func (s *Server) postgresBackups(id string) []*core.Resource {
	return s.store.List(func(r *core.Resource) bool {
		return eq(r.Type, typePostgresBackup) && strings.EqualFold(r.ParentID, id)
	})
}

func beforePostgresBackupPut(s *Server, t target, body, existing map[string]any) *armError {
	if existing != nil {
		return badRequest("The backup %s exists already.", t.Name)
	}
	server, aerr := s.readyPostgres(t.ParentID)
	if aerr != nil {
		return aerr
	}
	if eq(str(objAt(server, "sku")["tier"]), "Burstable") {
		return badRequest("The Burstable tier does not support on-demand backups.")
	}
	ctx, cancel := postgresContext()
	defer cancel()
	b, err := s.postgres.TakeBackup(ctx, t.ParentID)
	if err != nil {
		return postgresError(err)
	}
	body["properties"] = backupProps(b, backupOnDemand)
	body["properties"].(map[string]any)["provisioningState"] = "Succeeded"
	return nil
}

func beforePostgresBackupDelete(s *Server, t target) *armError {
	r, err := s.store.Get(t.ID)
	if err != nil {
		return nil
	}
	b, kind := postgresBackupOf(r)
	if kind != backupOnDemand {
		return badRequest("Only an on-demand backup can be deleted, and %s was made by the service.", t.Name)
	}
	if _, aerr := s.readyPostgres(t.ParentID); aerr != nil {
		return aerr
	}
	ctx, cancel := postgresContext()
	defer cancel()
	if err := s.postgres.DropBackup(ctx, t.ParentID, b); err != nil {
		return postgresError(err)
	}
	return nil
}

// takePostgresBackup makes one of the service's own.
func (s *Server) takePostgresBackup(ctx context.Context, id string) error {
	b, err := s.postgres.TakeBackup(ctx, id)
	if err != nil {
		return err
	}
	s.putPostgresChild(id, typePostgresBackup, "backup_"+strconv.FormatInt(b.At.UnixMicro(), 10), backupProps(b, backupAutomatic))
	return s.markEarliestRestore(id)
}

func (s *Server) markEarliestRestore(id string) error {
	var first time.Time
	for _, r := range s.postgresBackups(id) {
		if b, _ := postgresBackupOf(r); first.IsZero() || b.At.Before(first) {
			first = b.At
		}
	}
	return s.store.Update(id, func(body map[string]any) error {
		props := objAt(body, "properties")
		backup, _ := props["backup"].(map[string]any)
		if backup == nil {
			backup = map[string]any{}
			props["backup"] = backup
		}
		// The window is never longer than the retention says.
		if from := time.Now().Add(-postgresRetention(body)); first.Before(from) {
			first = from
		}
		backup["earliestRestoreDate"] = first.UTC().Format(time.RFC3339Nano)
		return nil
	})
}

func postgresRetention(body map[string]any) time.Duration {
	days := numberOf(objAt(body, "properties", "backup")["backupRetentionDays"])
	return time.Duration(max(7, days)) * 24 * time.Hour
}

// runPostgresBackups backs every running server up once a day, and drops what
// no restore within the retention needs.
func (s *Server) runPostgresBackups(ctx context.Context) {
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.sweepPostgresBackups(ctx, now)
		}
	}
}

func (s *Server) sweepPostgresBackups(ctx context.Context, now time.Time) {
	for _, r := range s.store.List(func(r *core.Resource) bool { return eq(r.Type, typePostgresFlexibleServer) && !r.Deleting }) {
		body, aerr := s.readyPostgres(r.ID)
		if aerr != nil {
			continue
		}
		if err := s.sweepPostgresServer(ctx, r.ID, now, now.Add(-postgresRetention(body))); err != nil {
			log.Printf("nimbus: the daily backup of %s: %v", r.Name, err)
		}
	}
}

func (s *Server) sweepPostgresServer(ctx context.Context, id string, now, from time.Time) error {
	ctx, end, err := s.pgStarts.Begin(ctx, id)
	defer end()
	if err != nil {
		return err
	}
	var newest time.Time
	keep := time.Time{} // the last one before the window, which its start needs
	all := s.postgresBackups(id)
	for _, r := range all {
		b, kind := postgresBackupOf(r)
		if kind == backupAutomatic && b.At.After(newest) {
			newest = b.At
		}
		if !b.At.After(from) && b.At.After(keep) {
			keep = b.At
		}
	}
	if now.Sub(newest) >= 24*time.Hour {
		if err := s.takePostgresBackup(ctx, id); err != nil {
			return err
		}
	}
	dropped := false
	for _, r := range all {
		b, kind := postgresBackupOf(r)
		if kind != backupAutomatic && b.At.After(from) || !b.At.Before(keep) {
			continue
		}
		if err := s.postgres.DropBackup(ctx, id, b); err != nil {
			return err
		}
		_, _ = s.store.Delete(r.ID)
		dropped = true
	}
	if dropped {
		if err := s.postgres.PruneLog(ctx, id); err != nil {
			return err
		}
	}
	return s.markEarliestRestore(id)
}

// --- parameters ---------------------------------------------------------------------

// Two that are Azure's and not PostgreSQL's.
const (
	paramSecure     = "require_secure_transport"
	paramExtensions = "azure.extensions"
)

// postgresExtensions are the ones of Azure's list that the stock image has. The
// others in the image run code as the server and are offered by nobody.
var postgresExtensions = []string{"amcheck", "bloom", "btree_gin", "btree_gist", "citext", "cube", "dblink", "dict_int", "dict_xsyn",
	"earthdistance", "fuzzystrmatch", "hstore", "intarray", "isn", "lo", "ltree", "pageinspect", "pg_buffercache", "pg_freespacemap",
	"pg_prewarm", "pg_stat_statements", "pg_trgm", "pg_visibility", "pgcrypto", "pgrowlocks", "pgstattuple", "postgres_fdw", "sslinfo",
	"tablefunc", "tsm_system_rows", "tsm_system_time", "unaccent", "uuid-ossp"}

var postgresLibraries = []string{"auto_explain", "pg_prewarm", "pg_stat_statements"}

// postgresFixed are the parameters nobody but the service may set: where files
// are, who listens, what is run, and how the log is archived.
func postgresFixed(p postgres.Parameter) bool {
	if p.Name == "client_encoding" {
		return true // each client says its own
	}
	if p.Name == "shared_preload_libraries" || p.Name == "max_connections" || p.Name == "superuser_reserved_connections" {
		return false
	}
	for _, part := range []string{"File Locations", "Connection Settings", "Archiv", "Recovery", "SSL", "Shared Library Preload",
		"Preset Options", "Developer Options", "Customized Options", "Where to Log", "Kernel Resources"} {
		if strings.Contains(p.Category, part) {
			return true
		}
	}
	return p.Context == "internal" || p.Type == "string" && (strings.Contains(p.Name, "command") || strings.Contains(p.Name, "path") && p.Name != "search_path")
}

func splitList(v string) []string {
	var out []string
	for _, one := range strings.Split(v, ",") {
		if one = strings.ToLower(strings.TrimSpace(one)); one != "" {
			out = append(out, one)
		}
	}
	return out
}

// servePostgresConfig is .../configurations and .../configurations/{name}. They
// are not stored resources: every parameter is there from the start.
func (s *Server) servePostgresConfig(w http.ResponseWriter, r *http.Request, t target) string {
	server := t.ID
	if t.Kind == "resource" {
		server = t.ParentID
	}
	res, err := s.store.Get(server)
	if err != nil {
		writeError(w, 404, "ResourceNotFound", "The Resource '%s' was not found.", server)
		return "no such server"
	}
	server = res.ID
	body, aerr := s.readyPostgres(server)
	if aerr == nil {
		aerr = s.refuseWhileDeleting(target{ID: server})
	}
	fail := func(aerr *armError) string {
		writeError(w, aerr.Status, aerr.Code, "%s", aerr.Message)
		return aerr.Message
	}
	if aerr != nil {
		return fail(aerr)
	}
	ctx, cancel := postgresContext()
	defer cancel()
	all, err := s.postgres.Parameters(ctx, server)
	if err != nil {
		return fail(postgresError(err))
	}
	all = append(all,
		postgres.Parameter{Name: paramSecure, Setting: "on", Default: "on", Type: "bool", Text: "Whether client connections are required to use some form of secure transport."},
		postgres.Parameter{Name: paramExtensions, Type: "string", Enum: postgresExtensions, Text: "List of extensions, separated by comma, that are allowlisted."})
	set := objAt(body, postgresParams)
	if t.Kind != "resource" {
		list := make([]any, 0, len(all))
		for _, p := range all {
			list = append(list, postgresConfigJSON(server, p, set))
		}
		writeJSON(w, 200, map[string]any{"value": list})
		return ""
	}
	i := slices.IndexFunc(all, func(p postgres.Parameter) bool { return strings.EqualFold(p.Name, t.Name) })
	if i < 0 {
		writeError(w, 404, "ConfigurationNotExists", "The server parameter '%s' does not exist.", t.Name)
		return "no such parameter"
	}
	p := all[i]
	if r.Method == http.MethodGet {
		writeJSON(w, 200, postgresConfigJSON(server, p, set))
		return ""
	}
	if r.Method != http.MethodPut && r.Method != http.MethodPatch {
		writeError(w, 405, "MethodNotAllowed", "A server parameter can be read and set, and not removed.")
		return "method not allowed"
	}
	sent, err := readBody(r)
	if err != nil {
		writeError(w, 400, "InvalidRequestContent", "%v", err)
		return ""
	}
	value, given := objAt(sent, "properties")["value"].(string)
	if !given {
		return fail(badRequest("properties.value is needed, as a string."))
	}
	if aerr := s.setPostgresParameter(ctx, server, p, value); aerr != nil {
		return fail(aerr)
	}
	_, body = s.postgresBody(server)
	// Asked again: whether it waits for a restart is for Postgres to say.
	if now, err := s.postgres.Parameters(ctx, server); err == nil && i < len(now) {
		p = now[i]
	}
	s.markAsync(w, t)
	writeJSON(w, 202, postgresConfigJSON(server, p, objAt(body, postgresParams)))
	return ""
}

func (s *Server) setPostgresParameter(ctx context.Context, id string, p postgres.Parameter, value string) *armError {
	if postgresFixed(p) {
		return badRequest("The server parameter %s is read-only.", p.Name)
	}
	if strings.ContainsFunc(value, func(r rune) bool { return r < ' ' }) || len(value) > 4096 {
		return badRequest("The value of %s has a control character or is too long.", p.Name)
	}
	var err error
	switch p.Name {
	case paramSecure:
		v, ok := oneOf(value, "on", "off")
		if !ok {
			return badRequest("%s is on or off.", p.Name)
		}
		value = v
	case paramExtensions:
		for _, one := range splitList(value) {
			if !slices.Contains(postgresExtensions, one) {
				return badRequest("The extension %s is not available: Nimbus runs the stock PostgreSQL image, which has these of Azure's: %s.",
					one, strings.Join(postgresExtensions, ", "))
			}
		}
		err = s.postgres.SetExtensions(ctx, id, splitList(value))
	case "shared_preload_libraries":
		for _, one := range splitList(value) {
			if !slices.Contains(postgresLibraries, one) {
				return badRequest("The library %s is not available: Nimbus has %s.", one, strings.Join(postgresLibraries, ", "))
			}
		}
		err = s.postgres.SetParameter(ctx, id, p.Name, value)
	default:
		err = s.postgres.SetParameter(ctx, id, p.Name, value)
	}
	if err != nil {
		return postgresError(err)
	}
	if err := s.store.Update(id, func(body map[string]any) error {
		set, _ := body[postgresParams].(map[string]any)
		if set == nil {
			set = map[string]any{}
			body[postgresParams] = set
		}
		set[p.Name] = value
		return nil
	}); err != nil {
		return &armError{http.StatusConflict, "ServerIsNotReady", "The server was deleted meanwhile."}
	}
	return nil
}

func postgresConfigJSON(server string, p postgres.Parameter, set map[string]any) map[string]any {
	value, source := p.Setting, "system-default"
	if v, ok := set[p.Name]; ok {
		value, source = str(v), "user-override" // as it was written, or a plan never settles
	}
	kind := map[string]string{"bool": "Boolean", "enum": "Enumeration", "integer": "Integer", "real": "Numeric"}[p.Type]
	allowed := strings.Join(p.Enum, ",")
	switch {
	case p.Name == paramExtensions || p.Name == "shared_preload_libraries":
		kind = "Set"
		if p.Name != paramExtensions {
			allowed = strings.Join(postgresLibraries, ",")
		}
	case kind == "":
		kind, allowed = "String", ".*"
	case p.Type == "bool":
		allowed = "on,off"
	case p.Min != "":
		allowed = p.Min + "-" + p.Max
	}
	props := map[string]any{
		"value": value, "defaultValue": p.Default, "dataType": kind, "allowedValues": allowed, "description": p.Text, "source": source,
		"isDynamicConfig": p.Context != "postmaster", "isReadOnly": postgresFixed(p), "isConfigPendingRestart": p.Pending,
	}
	if p.Unit != "" {
		props["unit"] = p.Unit
	}
	return map[string]any{"id": fmt.Sprintf("%s/configurations/%s", server, p.Name), "name": p.Name, "type": typePostgresConfig, "properties": props}
}

// refreshPostgresDatabases brings the records up to date before they are read.
func (s *Server) refreshPostgresDatabases(t target) {
	id := t.ID
	if t.Kind == "resource" {
		id = t.ParentID
	}
	if res, err := s.store.Get(id); err == nil && !beingDeleted(res) {
		if _, aerr := s.readyPostgres(res.ID); aerr == nil {
			ctx, cancel := postgresContext()
			defer cancel()
			s.syncPostgresDatabases(ctx, res.ID)
		}
	}
}
