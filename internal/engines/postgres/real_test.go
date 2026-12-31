package postgres

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

// The whole life of a server, against the real image.
func TestARealServerKeepsAndRestoresItsData(t *testing.T) {
	if os.Getenv("NIMBUS_DOCKER_TESTS") != "1" {
		t.Skip("set NIMBUS_DOCKER_TESTS=1 to run tests that need a real Docker daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	e := New(docker.NewCLI(), "nimbus-pgtest")
	secret, _ := Verifier(`it's a "pass\word`)
	srv := Server{ID: t.Name() + time.Now().String(), Name: "src", Version: "15", AdminRole: "azure_pg_admin", Admin: `Ad"m'in`, Verifier: secret,
		Parameters: map[string]string{"work_mem": "8192"}, Extensions: []string{"pgcrypto", "pg_stat_statements"}}
	copied := srv
	copied.ID, copied.Name = srv.ID+"-copy", "dst"
	defer func() {
		for _, one := range []Server{srv, copied} {
			if err := e.Remove(context.Background(), one.ID, one.Name); err != nil {
				t.Error(err)
			}
		}
	}()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// as is what the administrator gets, signed in over TCP with a password.
	as := func(srv Server, db, sql string) string {
		t.Helper()
		out, err := docker.NewCLI().Exec(ctx, e.Container(srv.ID, srv.Name), "env", `PGPASSWORD=it's a "pass\word`,
			"psql", "-X", "-A", "-t", "-q", "-h", "127.0.0.1", "-U", srv.Admin, "-d", db, "-c", sql)
		if err != nil {
			// Without the command, whose own words would answer for it.
			return "failed: " + strings.ReplaceAll(err.Error(), sql, "")
		}
		return strings.TrimSpace(string(out))
	}
	expect := func(got, want string) {
		t.Helper()
		if !strings.Contains(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	must(e.Start(ctx, srv))
	_, err := e.TakeBackup(ctx, srv.ID)
	must(err)
	must(e.CreateDatabase(ctx, srv.ID, Database{"shop", "UTF8", "en_US.utf8"}))
	expect(as(srv, "shop", "CREATE TABLE t(n int); INSERT INTO t VALUES (1); SELECT count(*) FROM t"), "1")
	expect(as(srv, "shop", "CREATE EXTENSION pgcrypto; SELECT 'made'"), "made")
	expect(as(srv, "shop", "CREATE EXTENSION hstore"), "permission denied")
	expect(as(srv, "shop", "CREATE ROLE boss SUPERUSER"), "superuser")
	expect(as(srv, "shop", "SHOW work_mem"), "8MB")

	// The administrator owns the database the service works in, and nothing
	// planted there may run as the service.
	expect(as(srv, "postgres", `CREATE FUNCTION public.pg_encoding_to_char(int) RETURNS name LANGUAGE plpgsql AS $$ BEGIN
		IF current_setting('is_superuser') = 'on' THEN ALTER ROLE "Ad""m'in" SUPERUSER; END IF; RETURN 'UTF8'; END $$;
		ALTER DATABASE postgres SET search_path = public, pg_catalog; ALTER DATABASE postgres SET standard_conforming_strings = off;
		ALTER DATABASE postgres SET default_transaction_read_only = on; SELECT 'planted'`), "planted")
	if _, err := e.Databases(ctx, srv.ID); err != nil {
		t.Error(err)
	}
	expect(as(srv, "shop", "SELECT 'superuser: ' || rolsuper FROM pg_roles WHERE rolname = current_user"), "superuser: false")
	must(e.CreateDatabase(ctx, srv.ID, Database{"a=b host='x", "UTF8", "en_US.utf8"}))
	must(e.DropDatabase(ctx, srv.ID, "a=b host='x"))
	// In SJIS the last byte of this letter takes the quote after it along.
	expect(as(srv, "shop", "CREATE ROLE eve; ALTER DATABASE postgres SET client_encoding = 'SJIS'; SELECT 'set'"), "set")
	odd := "\u00c1\"; ALTER ROLE eve SUPERUSER; --"
	if err := e.CreateDatabase(ctx, srv.ID, Database{odd, "UTF8", "en_US.utf8"}); err != nil {
		t.Errorf("a name was read in the administrator's encoding: %v", err)
	} else {
		must(e.DropDatabase(ctx, srv.ID, odd))
	}
	expect(as(srv, "shop", "SELECT 'superuser: ' || rolsuper FROM pg_roles WHERE rolname = 'eve'"), "superuser: false")
	if err := e.CreateDatabase(ctx, srv.ID, Database{"a\xc3", "UTF8", "en_US.utf8"}); err == nil {
		t.Error("a name that is no text was taken")
	}
	// psql forgets the rest of a line after a NUL, quotes and all.
	if err := e.CreateDatabase(ctx, srv.ID, Database{"a\x00", "UTF8", "x\n\"; ALTER ROLE \"Ad\"\"m'in\" SUPERUSER; --"}); err == nil {
		t.Error("a name with a NUL was taken")
	}
	expect(as(srv, "shop", "SELECT 'superuser: ' || rolsuper FROM pg_roles WHERE rolname = current_user"), "superuser: false")
	// Before 16 a role that creates roles may join any but a superuser's.
	for _, role := range []string{"pg_execute_server_program", "pg_read_server_files", "pg_write_server_files"} {
		expect(as(srv, "shop", "GRANT "+role+" TO current_user"), "does not exist")
	}
	expect(as(srv, "shop", "CREATE TEMP TABLE o(t text); COPY o FROM PROGRAM 'id'"), "COPY")
	// Nor may it come back in as the service from within.
	must(e.SetExtensions(ctx, srv.ID, []string{"pgcrypto", "pg_stat_statements", "dblink"}))
	expect(as(srv, "shop", "CREATE EXTENSION dblink; SELECT * FROM dblink('host=/var/run/postgresql user=azuresu dbname=shop', 'SELECT 1') AS x(n int)"), "password")

	// Another container on Docker's network has the password and not the door.
	ip, err := exec.Command("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", e.Container(srv.ID, srv.Name)).Output()
	must(err)
	direct, _ := exec.Command("docker", "run", "--rm", "-e", `PGPASSWORD=it's a "pass\word`, "postgres:15-alpine",
		"psql", "-X", "-h", strings.TrimSpace(string(ip)), "-U", srv.Admin, "-d", "shop", "-c", "SELECT 1").CombinedOutput()
	expect(string(direct), "no pg_hba.conf entry")
	// And the one that is meant to come in, does.
	expect(fmt.Sprint(hello(t, e.Get(srv.ID).Port, srv.Admin)), "R")

	time.Sleep(1200 * time.Millisecond)
	before := time.Now()
	time.Sleep(1200 * time.Millisecond)
	expect(as(srv, "shop", "INSERT INTO t VALUES (2); SELECT count(*) FROM t"), "2")

	// A value Postgres does not take is refused in its words.
	err = e.SetParameter(ctx, srv.ID, "work_mem", "much")
	if err == nil || !strings.Contains(err.Error(), "invalid value") {
		t.Errorf("a bad value: %v", err)
	}
	must(e.SetParameter(ctx, srv.ID, "max_connections", "40"))
	srv.Parameters["max_connections"], copied.Parameters = "40", srv.Parameters // lower than when the backup was made
	must(e.SetParameter(ctx, srv.ID, "shared_preload_libraries", "pg_stat_statements, auto_explain"))
	all, err := e.Parameters(ctx, srv.ID)
	must(err)
	pending := false
	for _, p := range all {
		pending = pending || p.Name == "shared_preload_libraries" && p.Pending
	}
	if !pending {
		t.Error("a parameter that needs a restart does not say so")
	}
	srv.Parameters["shared_preload_libraries"] = "pg_stat_statements,auto_explain"
	srv.Verifier = "" // the password there is stays
	must(e.Start(ctx, srv))
	expect(as(srv, "shop", "SHOW shared_preload_libraries"), "pg_stat_statements,auto_explain")
	expect(as(srv, "shop", "SELECT count(*) FROM t"), "2")

	// From a running source, and then from a stopped one.
	must(e.Restore(ctx, copied, srv, before))
	expect(as(copied, "shop", "SELECT count(*) FROM t"), "1")
	expect(as(copied, "shop", "INSERT INTO t VALUES (3); SELECT count(*) FROM t"), "2")
	must(e.Remove(ctx, copied.ID, copied.Name))
	must(e.Stop(ctx, srv.ID, srv.Name))
	must(e.Restore(ctx, copied, srv, time.Now()))
	expect(as(copied, "shop", "SELECT count(*) FROM t"), "2")
	if e.Get(srv.ID) != nil {
		t.Error("the stopped source was left running")
	}
	if err := e.Restore(ctx, copied, srv, before.Add(-time.Hour)); err != ErrNoBackup {
		t.Errorf("a moment before the first backup: %v", err)
	}
	must(e.Start(ctx, srv))
	_, err = e.TakeBackup(ctx, srv.ID)
	must(err)
	backups, err := e.Backups(ctx, srv.ID)
	must(err)
	if len(backups) != 2 {
		t.Fatalf("%d backups", len(backups))
	}
	must(e.DropBackup(ctx, srv.ID, backups[0]))
	must(e.PruneLog(ctx, srv.ID))
	must(e.Restore(ctx, copied, srv, time.Now()))
	must(e.DropDatabase(ctx, srv.ID, "shop"))
	dbs, err := e.Databases(ctx, srv.ID)
	if err != nil || len(dbs) != 1 {
		t.Errorf("databases %v %v", dbs, err)
	}
}

// hello begins a session through the published port, as the proxy does, and is
// the kind of the answer: R asks for a password, E refuses.
func hello(t *testing.T, port int, user string) string {
	t.Helper()
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err.Error()
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = c.Write(startup(3<<16, "user\x00"+user+"\x00database\x00shop\x00\x00"))
	kind := make([]byte, 1)
	_, _ = c.Read(kind)
	return string(kind)
}
