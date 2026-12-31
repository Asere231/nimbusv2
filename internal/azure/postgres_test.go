package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/core"
	"github.com/Asere231/nimbusv2/internal/engines/docker"
	"github.com/Asere231/nimbusv2/internal/engines/postgres"
)

// azurerm 4.81.0 creates a flexible server through go-azure-sdk's
// postgresql/2025-08-01 servers client, whose CreateOrUpdate and Update
// both declare exactly one expected status, 202. Measured against the
// NovaBank IaC: the default 201 failed every database with
//
//	performing CreateOrUpdate: unexpected status 201 (201 Created)
//
// An UPDATE is held to the same rule, so a later PATCH (maintenance
// window, HA mode) must not answer the generic 200 either.
func TestAPostgresFlexibleServerWritesAnswer202(t *testing.T) {
	srv, _ := newTestServer(t)
	rg := sub + "/resourceGroups/rg-pg"
	do(t, srv, "PUT", rg, map[string]any{"location": "eastus"})
	id := rg + "/providers/Microsoft.DBforPostgreSQL/flexibleServers/psql-ledger"
	server := map[string]any{
		"location": "eastus",
		"sku":      map[string]any{"name": "Standard_D2s_v3", "tier": "GeneralPurpose"},
		"properties": map[string]any{
			"administratorLogin":         "novabank_admin",
			"administratorLoginPassword": "Lab-placeholder",
			"version":                    "16",
			"highAvailability":           map[string]any{"mode": "ZoneRedundant"},
		},
	}

	if code, body := do(t, srv, "PUT", id, server); code != 202 {
		t.Fatalf("create = %d, want 202: %v", code, body)
	}
	if code, body := do(t, srv, "PUT", id, server); code != 202 {
		t.Errorf("update by PUT = %d, want 202: %v", code, body)
	}
	if code, body := do(t, srv, "PATCH", id, map[string]any{
		"properties": map[string]any{"maintenanceWindow": map[string]any{"customWindow": "Enabled"}},
	}); code != 202 {
		t.Errorf("update by PATCH = %d, want 202: %v", code, body)
	}
}

// The password is write-only in real Azure: it goes in on create and is
// never returned. Echoing it put a lab credential in every response body,
// the activity feed and state.json -- and a real one, for anybody who
// pointed a real secret at the emulator.
func TestAPostgresFlexibleServerNeverReturnsItsPassword(t *testing.T) {
	srv, store := newTestServer(t)
	rg := sub + "/resourceGroups/rg-pg"
	do(t, srv, "PUT", rg, map[string]any{"location": "eastus"})
	id := rg + "/providers/Microsoft.DBforPostgreSQL/flexibleServers/psql-aml"
	const secret = "Do-not-echo-me-1234"
	_, created := do(t, srv, "PUT", id, map[string]any{
		"location": "eastus",
		"properties": map[string]any{
			"administratorLogin": "boss", "administratorLoginPassword": secret,
		},
	})
	_, got := do(t, srv, "GET", id, nil)
	res, err := store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{
		"the create response": jsonText(t, created),
		"a GET":               jsonText(t, got),
		"the stored body":     string(res.Body),
	} {
		if strings.Contains(text, secret) {
			t.Errorf("%s carries the administrator password: %s", what, text)
		}
	}
	if login := str(got["properties"].(map[string]any)["administratorLogin"]); login != "boss" {
		t.Errorf("administratorLogin = %q, want it kept: only the password is write-only", login)
	}
}

// fullyQualifiedDomainName is read-only and server-owned; azurerm reads it
// into `fqdn`, which the NovaBank outputs and app settings use. It is
// derived from the name, so a second read cannot disagree with the first,
// and stays under *.nimbus.localhost: the emulator never names a real
// endpoint, even one nothing will connect to.
func TestAPostgresFlexibleServerHasADerivedFQDN(t *testing.T) {
	srv, _ := newTestServer(t)
	rg := sub + "/resourceGroups/rg-pg"
	do(t, srv, "PUT", rg, map[string]any{"location": "eastus"})
	id := rg + "/providers/Microsoft.DBforPostgreSQL/flexibleServers/psql-Fraud"
	do(t, srv, "PUT", id, map[string]any{"location": "eastus", "properties": map[string]any{
		"administratorLogin": "boss", "administratorLoginPassword": "Lab-placeholder"}})
	_, got := do(t, srv, "GET", id, nil)
	fqdn := str(got["properties"].(map[string]any)["fullyQualifiedDomainName"])
	if want := "psql-fraud." + PostgresSuffix; fqdn != want {
		t.Errorf("fullyQualifiedDomainName = %q, want %q", fqdn, want)
	}
	if !strings.HasSuffix(PostgresSuffix, ".nimbus.localhost") {
		t.Errorf("PostgresSuffix %q leaves *.nimbus.localhost", PostgresSuffix)
	}
	do(t, srv, "PUT", id, map[string]any{"location": "eastus", "properties": map[string]any{
		"administratorLogin": "boss", "administratorLoginPassword": "Lab-placeholder"}})
	_, again := do(t, srv, "GET", id, nil)
	if f := str(again["properties"].(map[string]any)["fullyQualifiedDomainName"]); f != fqdn {
		t.Errorf("fqdn changed across a re-PUT: %q then %q", fqdn, f)
	}
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakePostgres makes the containers of f answer as PostgreSQL does to what the
// service asks of it, and keeps every statement.
type fakePostgres struct {
	mu   sync.Mutex
	dbs  map[string]map[string]bool // of each container
	said []string
	bad  string // what ALTER SYSTEM is refused with
	base int64
}

func (p *fakePostgres) install(f *docker.Fake) {
	p.dbs = map[string]map[string]bool{}
	f.Images["postgres:15-alpine"], f.Images["postgres:16-alpine"] = true, true
	f.ExecAny = true
	f.ExecFunc = func(name string, cmd []string) ([]byte, error, bool) {
		if strings.Contains(strings.Join(cmd, " "), "pg_basebackup") {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.base = max(p.base+1, time.Now().UnixMicro())
			return []byte(strconv.FormatInt(p.base, 10)), nil, true
		}
		if cmd[0] == "ls" {
			return []byte(strconv.FormatInt(p.base, 10)), nil, true
		}
		return nil, nil, false
	}
	f.ExecStreamFunc = func(name string, cmd []string, in io.Reader, out, errs io.Writer) int {
		raw, _ := io.ReadAll(in)
		sql := string(raw)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.said = append(p.said, sql)
		if p.dbs[name] == nil {
			p.dbs[name] = map[string]bool{"postgres": true}
		}
		switch {
		case strings.HasPrefix(sql, "CREATE DATABASE"):
			p.dbs[name][strings.Split(sql, "\"")[1]] = true
		case strings.Contains(sql, "DROP DATABASE"):
			delete(p.dbs[name], strings.Split(sql[strings.Index(sql, "DROP"):], "\"")[1])
		case strings.Contains(sql, "FROM pg_database"):
			var all []postgres.Database
			for db := range p.dbs[name] {
				all = append(all, postgres.Database{Name: db, Charset: "UTF8", Collation: "en_US.utf8"})
			}
			_ = json.NewEncoder(out).Encode(all)
		case strings.Contains(sql, "FROM pg_settings"):
			_ = json.NewEncoder(out).Encode([]postgres.Parameter{{Name: "archive_command", Type: "string", Category: "Write-Ahead Log / Archiving"},
				{Name: "server_version", Setting: "15.18", Context: "internal"},
				{Name: "work_mem", Setting: "4096", Default: "4096", Type: "integer", Min: "64", Max: "99", Context: "user"}})
		case strings.Contains(sql, "ALTER SYSTEM") && p.bad != "":
			fmt.Fprintln(errs, "psql:<stdin>:1: ERROR:  "+p.bad)
			return 3
		case strings.Contains(sql, "pg_switch_wal"):
			fmt.Fprintln(out, "\nsegment 000000010000000000000003")
		}
		return 0
	}
}

func (p *fakePostgres) heard(text string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Contains(strings.Join(p.said, "\n"), text)
}

const pgRG = "/subscriptions/" + DefaultSubscriptionID + "/resourceGroups/rg-pg"
const pgID = pgRG + "/providers/" + typePostgresFlexibleServer + "/led"

func postgresTestServer(t *testing.T, dataDir string) (*Server, *docker.Fake, *fakePostgres) {
	t.Helper()
	bus := core.NewBus(100)
	store, err := core.NewStore(bus, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{PublicURL: "https://localhost:4701", DataDir: dataDir, KeepClusters: dataDir != ""}, store, bus)
	noFilesAfter(t, s)
	f, p := docker.NewFakeFor(t), &fakePostgres{}
	p.install(f)
	s.useDocker(f)
	return s, f, p
}

func armAsk(t *testing.T, s *Server, method, path, body string, want int) map[string]any {
	t.Helper()
	rec := doReq(t, s, method, path, body)
	if rec.Code != want {
		t.Fatalf("%s %s: %d %s, want %d", method, path, rec.Code, rec.Body, want)
	}
	s.waitForProvisions()
	var doc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)
	return doc
}

const pgBody = `{"location":"eastus","sku":{"name":"Standard_D2s_v3","tier":"GeneralPurpose"},"properties":{"version":"15",
	"administratorLogin":"boss","administratorLoginPassword":"Correct-horse1"}}`

func makePostgres(t *testing.T, s *Server) {
	t.Helper()
	if !s.store.Exists(pgRG) {
		armAsk(t, s, "PUT", pgRG, `{"location":"eastus"}`, 201)
	}
	armAsk(t, s, "PUT", pgID, pgBody, 202)
	if state, props := stateOf(t, s, pgID); state != "Succeeded" || props["state"] != postgresReady || props["minorVersion"] != "18" {
		t.Fatalf("made: %s %v", state, props)
	}
}

func TestAFlexibleServerRuns(t *testing.T) {
	s, f, p := postgresTestServer(t, "")
	makePostgres(t, s)
	run := f.Runs[len(f.Runs)-1]
	if run.Image != "postgres:15-alpine" || len(run.Volumes) != 2 {
		t.Errorf("ran %+v", run)
	}
	if calls := fmt.Sprint(f.Calls); strings.Contains(calls, "pull ") {
		t.Errorf("pulled an image that is here: %s", calls)
	}
	// The password reached nothing: not Docker, not SQL, not the record.
	everything := fmt.Sprint(f.Calls, f.Runs, p.said)
	res, _ := s.store.Get(pgID)
	whole, _ := json.Marshal(res)
	if strings.Contains(everything+string(whole), "Correct-horse1") {
		t.Error("the administrator's password was passed on")
	}
	if strings.Contains(string(res.Body), "SCRAM-SHA-256$") || !p.heard("PASSWORD 'SCRAM-SHA-256$4096:") {
		t.Error("the verifier is readable, or never reached the server")
	}

	// Databases, and one made in SQL.
	armAsk(t, s, "PUT", pgID+"/databases/shop", `{"properties":{}}`, 202)
	if !p.heard(`CREATE DATABASE "shop" OWNER "azure_pg_admin"`) {
		t.Error("no database was made")
	}
	p.dbs[s.postgres.Container(pgID, "led")]["by-hand"] = true
	if n := len(asSlice(armAsk(t, s, "GET", pgID+"/databases", "", 200)["value"])); n != 3 {
		t.Errorf("%d databases, want postgres, shop and by-hand", n)
	}
	armAsk(t, s, "DELETE", pgID+"/databases/by-hand", "", 202)
	armAsk(t, s, "DELETE", pgID+"/databases/postgres", "", 400)
	armAsk(t, s, "PUT", pgID+"/databases/azure_sys", `{"properties":{}}`, 400)

	for _, sent := range []string{`{"collation":"x\n\"; DROP"}`, `{"charset":"U\u0000"}`, `{"collation":"a'b"}`} {
		armAsk(t, s, "PUT", pgID+"/databases/other", `{"properties":`+sent+`}`, 400)
	}
	armAsk(t, s, "PUT", pgID+"/databases/a%00b", `{"properties":{}}`, 400)

	// Backups.
	armAsk(t, s, "PUT", pgID+"/backups/mine", "", 202)
	if n := len(asSlice(armAsk(t, s, "GET", pgID+"/backups", "", 200)["value"])); n != 2 {
		t.Errorf("%d backups, want the service's and mine", n)
	}
	for _, r := range s.postgresBackups(pgID) {
		want := 202
		if r.Name != "mine" {
			want = 400
		}
		armAsk(t, s, "DELETE", r.ID, "", want)
	}

	// Stopping and starting.
	armAsk(t, s, "POST", pgID+"/start", "", 409)
	armAsk(t, s, "POST", pgID+"/stop", "", 202)
	if _, props := stateOf(t, s, pgID); props["state"] != postgresStopped || len(f.Containers()) != 0 {
		t.Errorf("stopped: %v, %d containers", props["state"], len(f.Containers()))
	}
	for _, path := range []string{"/databases/x", "/backups/x", "/configurations/work_mem"} {
		armAsk(t, s, "PUT", pgID+path, `{"properties":{"value":"70"}}`, 409)
	}
	armAsk(t, s, "PATCH", pgID, `{"tags":{"a":"b"}}`, 202)
	if len(f.Containers()) != 0 {
		t.Error("a tag started a stopped server")
	}
	armAsk(t, s, "POST", pgID+"/start", "", 202)
	armAsk(t, s, "POST", pgID+"/restart", "", 202)

	// Deleting takes the container and both volumes.
	armAsk(t, s, "DELETE", pgID, "", 202)
	if len(f.Containers()) != 0 || len(f.Volumes) != 0 {
		t.Errorf("left %v %v", f.Containers(), f.Volumes)
	}
}

func TestAFlexibleServersParameters(t *testing.T) {
	s, f, p := postgresTestServer(t, "")
	makePostgres(t, s)
	props := func(name string) map[string]any {
		return objAt(armAsk(t, s, "GET", pgID+"/configurations/"+name, "", 200), "properties")
	}
	if got := props("work_mem"); got["value"] != "4096" || got["allowedValues"] != "64-99" || got["isReadOnly"] != false || got["isDynamicConfig"] != true {
		t.Errorf("work_mem reads %v", got)
	}
	armAsk(t, s, "PATCH", pgID+"/configurations/WORK_MEM", `{"properties":{"value":"80"}}`, 202)
	if got := props("work_mem"); got["value"] != "80" || got["source"] != "user-override" || !p.heard(`ALTER SYSTEM SET "work_mem" TO '80'`) {
		t.Errorf("work_mem reads %v once set", got)
	}
	armAsk(t, s, "PUT", pgID+"/configurations/shared_preload_libraries", `{"properties":{"value":"evil"}}`, 404) // this fake has no such parameter
	armAsk(t, s, "PUT", pgID+"/configurations/archive_command", `{"properties":{"value":"sh"}}`, 400)
	armAsk(t, s, "PUT", pgID+"/configurations/azure.extensions", `{"properties":{"value":"PLPYTHON3U"}}`, 400)
	armAsk(t, s, "PUT", pgID+"/configurations/azure.extensions", `{"properties":{"value":"PGCRYPTO, hstore"}}`, 202)
	p.bad = "invalid value for parameter"
	if doc := armAsk(t, s, "PUT", pgID+"/configurations/work_mem", `{"properties":{"value":"lots"}}`, 400); !strings.Contains(fmt.Sprint(doc), p.bad) {
		t.Errorf("refused with %v", doc)
	}
	p.bad = ""
	// What was set is what the next start is given.
	armAsk(t, s, "POST", pgID+"/restart", "", 202)
	env := f.Runs[len(f.Runs)-1].Env
	if env["NIMBUS_EXTENSIONS"] != "pgcrypto hstore" || env["NIMBUS_CONF"] != "d29ya19tZW0gPSAnODAnCg==" { // work_mem = '80'
		t.Errorf("started again with %v", env)
	}
	if n := len(asSlice(armAsk(t, s, "GET", pgID+"/configurations", "", 200)["value"])); n != 5 {
		t.Errorf("%d parameters listed", n)
	}
}

func TestAFlexibleServerRefusesWhatItCannotBe(t *testing.T) {
	s, _, _ := postgresTestServer(t, "")
	makePostgres(t, s)
	with := func(change string) string {
		return strings.Replace(pgBody, `"properties":{`, `"properties":{`+change+",", 1)
	}
	other := pgRG + "/providers/" + typePostgresFlexibleServer + "/other"
	for name, body := range map[string]string{
		"a weak password":     strings.Replace(pgBody, "Correct-horse1", "password", 1),
		"no password":         strings.Replace(pgBody, "administratorLoginPassword", "x", 1),
		"a reserved login":    strings.Replace(pgBody, "boss", "azuresu", 1),
		"a pg_ login":         strings.Replace(pgBody, "boss", "pg_boss", 1),
		"an unknown version":  strings.Replace(pgBody, `"15"`, `"9"`, 1),
		"a replica":           with(`"createMode":"Replica","sourceServerResourceId":"` + pgID + `"`),
		"an elastic cluster":  with(`"cluster":{"clusterSize":2}`),
		"a restore of nobody": with(`"createMode":"PointInTimeRestore","sourceServerResourceId":"` + other + `"`),
		"a restore of before": with(`"createMode":"PointInTimeRestore","pointInTimeUTC":"2020-01-01T00:00:00Z","sourceServerResourceId":"` + pgID + `"`),
	} {
		if rec := doReq(t, s, "PUT", other, body); rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	armAsk(t, s, "PUT", strings.Replace(other, "/other", "/a", 1), pgBody, 400)
	armAsk(t, s, "PUT", "/subscriptions/"+DefaultSubscriptionID+"/resourceGroups/rg2", `{"location":"eastus"}`, 201)
	armAsk(t, s, "PUT", strings.Replace(pgID, "rg-pg", "rg2", 1), pgBody, 409) // the name is a hostname
	armAsk(t, s, "PATCH", pgID, `{"properties":{"version":"16"}}`, 400)
	armAsk(t, s, "PATCH", pgID, `{"properties":{"administratorLogin":"else"}}`, 400)
}

// A write about something else must not set again a password changed in SQL.
func TestAFlexibleServersPasswordIsSetOnce(t *testing.T) {
	s, f, p := postgresTestServer(t, "")
	makePostgres(t, s)
	count := func() int { return strings.Count(strings.Join(p.said, "\n"), "PASSWORD 'SCRAM") }
	runs := len(f.Runs)
	armAsk(t, s, "PATCH", pgID, `{"tags":{"a":"b"}}`, 202)
	if count() != 1 {
		t.Errorf("a tag set the password: %d times", count())
	}
	armAsk(t, s, "PATCH", pgID, `{"properties":{"administratorLoginPassword":"Another-horse2"}}`, 202)
	if count() != 2 || len(f.Runs) != runs {
		t.Errorf("a new password: set %d times, %d containers", count(), len(f.Runs)-runs)
	}
}

func TestAFlexibleServerIsRestoredFromAnother(t *testing.T) {
	s, f, _ := postgresTestServer(t, "")
	makePostgres(t, s)
	armAsk(t, s, "PUT", pgID+"/configurations/work_mem", `{"properties":{"value":"70"}}`, 202)
	copied := pgRG + "/providers/" + typePostgresFlexibleServer + "/copy"
	armAsk(t, s, "PUT", copied, fmt.Sprintf(`{"location":"eastus","properties":{"createMode":"PointInTimeRestore","sourceServerResourceId":%q,"pointInTimeUTC":%q}}`,
		pgID, time.Now().UTC().Format(time.RFC3339Nano)), 202)
	state, props := stateOf(t, s, copied)
	if state != "Succeeded" || props["administratorLogin"] != "boss" || props["version"] != "15" || props["sourceServerResourceId"] != nil {
		t.Errorf("the copy: %s %v", state, props)
	}
	var restored bool
	for _, run := range f.Runs {
		restored = restored || run.Env["NIMBUS_BASE"] != "" && len(run.VolumesRO) == 1 && strings.Contains(strings.Join(run.Args, " "), "recovery_target_time=")
	}
	if last := f.Runs[len(f.Runs)-1]; !restored || len(last.VolumesRO) != 0 || last.Env["NIMBUS_CONF"] == "" {
		t.Errorf("restored %v, and then ran %+v", restored, last)
	}
}

// Who gets in, by the firewall and the rest.
func TestWhoMayConnectToAFlexibleServer(t *testing.T) {
	s, _, _ := postgresTestServer(t, "")
	makePostgres(t, s)
	host := "led." + PostgresSuffix
	try := func(c postgres.Client) string {
		_, err := s.choosePostgres(c)
		if err != nil {
			return err.Error()
		}
		return ""
	}
	local := postgres.Client{Host: host, Address: "127.0.0.1:5", User: "boss", Database: "shop", TLS: true}
	expect := func(what string, c postgres.Client, want string) {
		t.Helper()
		if got := try(c); want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	rule := func(name, from, to string) {
		armAsk(t, s, "PUT", pgID+"/firewallRules/"+name, fmt.Sprintf(`{"properties":{"startIpAddress":%q,"endIpAddress":%q}}`, from, to), 202)
	}
	expect("no rule", local, `no pg_hba.conf entry for host "127.0.0.1", user "boss", database "shop", SSL on`)
	rule("office", "203.0.113.0", "203.0.113.255")
	expect("another's rule", local, "no firewall rule")
	inOffice := local
	inOffice.Address = "203.0.113.9:1"
	expect("the office", inOffice, "")
	rule("azure", "0.0.0.0", "0.0.0.0")
	expect("this machine as Azure", local, "")
	away := local
	away.Address = "198.51.100.1:1"
	expect("a stranger as Azure", away, "no firewall rule")
	armAsk(t, s, "DELETE", pgID+"/firewallRules/azure", "", 202)
	rule("me", "127.0.0.1", "127.0.0.1")
	six := local
	six.Address = "[::1]:5"
	expect("this machine over IPv6", six, "")
	armAsk(t, s, "PUT", pgID+"/firewallRules/bad", `{"properties":{"startIpAddress":"9.9.9.9","endIpAddress":"1.1.1.1"}}`, 400)

	clear := local
	clear.TLS = false
	expect("no TLS", clear, "no encryption")
	armAsk(t, s, "PUT", pgID+"/configurations/require_secure_transport", `{"properties":{"value":"OFF"}}`, 202)
	expect("no TLS, allowed", clear, "")
	nameless := local
	nameless.Host = ""
	expect("no name, one server", nameless, "")
	armAsk(t, s, "PUT", pgRG+"/providers/"+typePostgresFlexibleServer+"/two", pgBody, 202)
	expect("no name, two servers", nameless, "tells servers apart")
	wrong := local
	wrong.Host = "nobody." + PostgresSuffix
	expect("a wrong name", wrong, "no server is called")

	armAsk(t, s, "PATCH", pgID, `{"properties":{"authConfig":{"passwordAuth":"Disabled","activeDirectoryAuth":"Enabled"}}}`, 202)
	expect("no passwords", local, "password authentication is disabled")
	armAsk(t, s, "PATCH", pgID, `{"properties":{"authConfig":{"passwordAuth":"Enabled"},"network":{"publicNetworkAccess":"Disabled"}}}`, 202)
	expect("no public access", local, "public network access is disabled")
	armAsk(t, s, "POST", pgID+"/stop", "", 202)
	expect("stopped", local, "the server is Stopped")
	private := strings.Replace(pgBody, `"properties":{`, `"properties":{"network":{"delegatedSubnetResourceId":"/x"},`, 1)
	inside := pgRG + "/providers/" + typePostgresFlexibleServer + "/inside"
	armAsk(t, s, "PUT", inside, private, 202)
	armAsk(t, s, "PUT", inside+"/firewallRules/r", `{"properties":{"startIpAddress":"1.1.1.1","endIpAddress":"1.1.1.1"}}`, 400)
	local.Host, away.Host = "inside."+PostgresSuffix, "inside."+PostgresSuffix
	expect("a virtual network from here", local, "")
	expect("a virtual network from away", away, "virtual network")
}

// What a --persist run left: adopted, started, stopped, or made again.
func TestAFlexibleServerOutlivesARestart(t *testing.T) {
	for name, c := range map[string]struct {
		state   string // as the last process left it
		running bool
		fresh   bool
		want    string
		runs    int
	}{
		"up":                     {postgresReady, true, false, postgresReady, 0},
		"its container is gone":  {postgresReady, false, false, postgresReady, 1},
		"stopped":                {postgresStopped, false, false, postgresStopped, 0},
		"stopping when killed":   {postgresStopping, true, false, postgresStopped, 0},
		"starting when killed":   {postgresStarting, false, false, postgresReady, 1},
		"restarting when killed": {postgresRestarting, true, false, postgresReady, 1},
		"being made when killed": {"Provisioning", true, true, postgresReady, 1},
	} {
		dir := t.TempDir()
		s, f, _ := postgresTestServer(t, dir)
		makePostgres(t, s)
		if !c.running {
			_ = f.Remove(context.Background(), s.postgres.Container(pgID, "led"))
		}
		_ = s.store.Update(pgID, func(body map[string]any) error {
			props := objAt(body, "properties")
			props["state"] = c.state
			if c.fresh {
				body[postgresFresh], props["provisioningState"] = true, stateCreating
			}
			return nil
		})
		again, _, _ := postgresTestServer(t, dir)
		again.useDocker(f)
		runs := len(f.Runs)
		again.reattach(context.Background())
		again.waitForProvisions()
		state, props := stateOf(t, again, pgID)
		up := 0
		if c.want == postgresReady {
			up = 1
		}
		if state != "Succeeded" || props["state"] != c.want || len(f.Runs)-runs != c.runs || len(f.Containers()) != up || (again.postgres.Get(pgID) != nil) != (up == 1) {
			t.Errorf("%s: %s %v, %d started, %d there", name, state, props["state"], len(f.Runs)-runs, len(f.Containers()))
		}
	}
}

// The daily backup, and what is dropped once the retention is over.
func TestAFlexibleServersBackupsAreKeptForTheRetention(t *testing.T) {
	s, _, p := postgresTestServer(t, "")
	makePostgres(t, s)
	names := func() (n int) { return len(s.postgresBackups(pgID)) }
	day := 24 * time.Hour
	s.sweepPostgresBackups(context.Background(), time.Now().Add(time.Hour))
	if names() != 1 {
		t.Errorf("%d backups after an hour", names())
	}
	for i := 1; i <= 9; i++ {
		p.base = time.Now().Add(time.Duration(i) * day).UnixMicro()
		s.sweepPostgresBackups(context.Background(), time.Now().Add(time.Duration(i)*day+time.Hour))
	}
	// Seven days' worth, and the one before that the oldest moment needs.
	if n := names(); n != 8 {
		t.Errorf("%d backups after nine days, want 8", n)
	}
}

func TestAFlexibleServersDockerErrorIsItsState(t *testing.T) {
	s, f, _ := postgresTestServer(t, "")
	if !s.store.Exists(pgRG) {
		armAsk(t, s, "PUT", pgRG, `{"location":"eastus"}`, 201)
	}
	f.FailRun = fmt.Errorf("no space left")
	armAsk(t, s, "PUT", pgID, pgBody, 202)
	if state, props := stateOf(t, s, pgID); state != "Failed" || !strings.Contains(fmt.Sprint(props["error"]), "no space left") {
		t.Errorf("reads %s %v", state, props["error"])
	}
	f.FailRun = nil
	armAsk(t, s, "PUT", pgID, pgBody, 202)
	if state, _ := stateOf(t, s, pgID); state != "Succeeded" {
		t.Errorf("a second try reads %s", state)
	}
	if out := armAsk(t, s, "POST", "/subscriptions/"+DefaultSubscriptionID+"/providers/Microsoft.DBforPostgreSQL/checkNameAvailability", `{"name":"led"}`, http.StatusOK); out["nameAvailable"] != false {
		t.Errorf("the name is said to be free: %v", out)
	}
}

// Nothing is left behind by a delete while Docker is down, once it is back, nor
// by a Nimbus that keeps nothing.
func TestAFlexibleServerLeavesNothingBehind(t *testing.T) {
	s, f, _ := postgresTestServer(t, "")
	makePostgres(t, s)
	f.Unavailable = true
	armAsk(t, s, "DELETE", pgID, "", 202)
	if s.store.Exists(pgID) || len(s.leftovers.Owed()) == 0 {
		t.Errorf("deleted with Docker down: owed %v", s.leftovers.Owed())
	}
	f.Unavailable = false
	makePostgres(t, s) // the name again, and none of the old data
	if len(f.Containers()) != 1 || len(f.Volumes) != 2 || len(s.leftovers.Owed()) != 0 {
		t.Errorf("there is %v %v, and owed %v", f.Containers(), f.Volumes, s.leftovers.Owed())
	}
	armAsk(t, s, "POST", pgID+"/stop", "", 202)
	s.Shutdown(context.Background())
	if len(f.Containers()) != 0 || len(f.Volumes) != 0 {
		t.Errorf("Nimbus stopped and left %v %v", f.Containers(), f.Volumes)
	}
}

// A restore is a copy of everything with a password of the caller's choosing,
// so it takes the right to change the server it is made from.
func TestAFlexibleServerRestoreNeedsTheSource(t *testing.T) {
	s, _, _ := postgresTestServer(t, "")
	makePostgres(t, s)
	other := strings.Replace(pgRG, "rg-pg", "rg-other", 1)
	armAsk(t, s, "PUT", other, `{"location":"eastus"}`, 201)
	allow := func(role, scope string) {
		armAsk(t, s, "PUT", scope+"/providers/Microsoft.Authorization/roleAssignments/"+newUUID(), fmt.Sprintf(
			`{"properties":{"roleDefinitionId":"/providers/Microsoft.Authorization/roleDefinitions/%s","principalId":"thief"}}`, role), 201)
	}
	allow("b24988ac-6180-42a0-ab88-20f7382dd24c", other) // Contributor
	allow("acdd72a7-3385-48ef-bd42-f606fba81ae7", pgRG)  // Reader
	s.cfg.EnforceIAM = true
	from := pgID
	restore := func(name string) (int, string) {
		r := httptest.NewRequest("PUT", other+"/providers/Microsoft.DBforPostgreSQL/flexibleServers/"+name+"?api-version=2025-08-01", strings.NewReader(
			`{"location":"eastus","properties":{"createMode":"PointInTimeRestore","sourceServerResourceId":"`+from+`","administratorLoginPassword":"Mine-now-12"}}`))
		r.Header.Set("Authorization", "Bearer "+fakeJWT(map[string]any{"oid": "thief", "tid": DefaultTenantID}))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if code, body := restore("stolen"); code != 403 || !strings.Contains(body, "sourceServerResourceId") {
		t.Errorf("a reader of the source restored from it: %d %s", code, body)
	}
	_, denied := restore("stolen")
	from = pgID + "-not-there"
	if code, missing := restore("stolen"); code != 403 || strings.ReplaceAll(missing, "-not-there", "") != denied {
		t.Errorf("a missing source is told from one that is refused: %d %s\n%s", code, missing, denied)
	}
	for _, from = range []string{pgID + "?x", pgID + "#x", pgID + "/databases/postgres", "x", "%zz"} {
		if code, body := restore("stolen"); code != 403 {
			t.Errorf("restored from %q: %d %s", from, code, body)
		}
	}
	from = pgID
	s.cfg.EnforceIAM = false
	allow("b24988ac-6180-42a0-ab88-20f7382dd24c", pgRG)
	s.cfg.EnforceIAM = true
	if code, body := restore("copied"); code != 202 {
		t.Errorf("a contributor on both: %d %s", code, body)
	}
}

// az creates and restores nothing without these two.
func TestAFlexibleServerHasWhatAzReads(t *testing.T) {
	s, _, _ := postgresTestServer(t, "")
	list := armAsk(t, s, "GET", "/subscriptions/"+DefaultSubscriptionID+"/providers/Microsoft.DBforPostgreSQL/locations/eastus/capabilities", "", 200)
	raw := fmt.Sprint(list)
	for _, want := range []string{"supportedServerEditions", "Standard_D2s_v3", "name:Burstable", "storageSizeMb:32768", "name:18"} {
		if !strings.Contains(raw, want) {
			t.Errorf("no %s in the capabilities", want)
		}
	}
	makePostgres(t, s)
	if _, props := stateOf(t, s, pgID); objAt(props, "storage")["storageSizeGB"] == nil {
		t.Errorf("no storage: %v", props)
	}
}

// Nor by a reset, or by a delete of its group.
func TestAFlexibleServerGoesWithItsGroupAndWithAReset(t *testing.T) {
	for what, end := range map[string]func(s *Server){
		"a reset":           func(s *Server) { s.store.Reset() },
		"its group deleted": func(s *Server) { armAsk(t, s, "DELETE", pgRG, "", 202) },
	} {
		s, f, _ := postgresTestServer(t, "")
		makePostgres(t, s)
		end(s)
		s.waitForProvisions()
		if s.store.Exists(pgID) || len(f.Containers()) != 0 || len(f.Volumes) != 0 || s.postgres.Get(pgID) != nil {
			t.Errorf("%s left %v %v", what, f.Containers(), f.Volumes)
		}
	}
}

// A bridge of the house's own network has the neighbours on it.
func TestOnlyDockersBridgesAreThisMachine(t *testing.T) {
	for name, want := range map[string]bool{"docker0": true, "br-0123456789ab": true, "br-lan": false, "br-home": false, "docker-lan": false, "br0": false} {
		if dockerBridge.MatchString(name) != want {
			t.Errorf("%s: want %v", name, want)
		}
	}
}
