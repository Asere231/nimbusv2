// Package postgres runs PostgreSQL servers in containers, for a cloud's managed
// PostgreSQL. It knows no cloud: a server is an id, a version, an
// administrator who is not a superuser, and parameters.
//
// The container is the stock postgres image and is replaced at every start. All
// that lasts is in two volumes: the data, and the backups with the archived
// write-ahead log, which is what a restore to any moment is made from.
//
// Nobody connects to the container directly but this package: administration
// goes through psql inside it, over its own socket, and clients come through
// Proxy, which holds the certificate and decides who may.
package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Asere231/nimbusv2/internal/engines/docker"
)

const (
	// Role is what the containers are labelled with.
	Role = "postgres"
	// Superuser is the account the service itself works with, by the name
	// Azure's documentation gives it. It has no password, so that nobody can
	// sign in as it.
	Superuser = "azuresu"

	dataDir     = "/nimbus/data"
	backupDir   = "/nimbus/backup"
	sourceDir   = "/nimbus/source"
	readyAfter  = 3 * time.Minute
	readyPoll   = 250 * time.Millisecond
	stopTimeout = time.Minute
)

// Server is one server.
type Server struct {
	ID, Name string
	Version  string // the major version, which is the image's tag
	// AdminRole is the group the administrator is in, which owns what the
	// service makes for its user.
	AdminRole string
	Admin     string
	// Verifier is the administrator's password as Postgres stores it, see
	// Verifier. "" leaves the one there is.
	Verifier   string
	Parameters map[string]string
	// Extensions are what others than the service may create.
	Extensions []string

	Port int // on 127.0.0.1, while it runs
}

// Engine is every server of one cloud.
type Engine struct {
	docker docker.Client
	prefix string

	mu      sync.Mutex
	servers map[string]*Server
}

// New makes an engine whose containers and volumes have names beginning with
// prefix.
func New(d docker.Client, prefix string) *Engine {
	return &Engine{docker: d, prefix: prefix, servers: map[string]*Server{}}
}

// SetDocker swaps the client, for a test.
func (e *Engine) SetDocker(d docker.Client) { e.docker = d }

func image(version string) string { return "postgres:" + version + "-alpine" }

// Container is the name of a server's container. Its volumes are named after it.
func (e *Engine) Container(id, name string) string { return docker.Name(e.prefix, id, name) }

// Get is a running server, as a copy.
func (e *Engine) Get(id string) *Server {
	e.mu.Lock()
	defer e.mu.Unlock()
	srv := e.servers[strings.ToLower(id)]
	if srv == nil {
		return nil
	}
	c := *srv
	return &c
}

func (e *Engine) put(srv Server) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.servers[strings.ToLower(srv.ID)] = &srv
}

func (e *Engine) forget(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.servers, strings.ToLower(id))
}

// trust marks who may create which extension.
const trust = `for f in /usr/local/share/postgresql/extension/*.control; do
  n=$(basename "$f" .control); t=false
  case " plpgsql $NIMBUS_EXTENSIONS " in *" $n "*) t=true;; esac
  sed -i '/^trusted/d' "$f"; echo "trusted = $t" >> "$f"
done
`

// doors is who may connect, written at every start. Clients come through the
// published port, which is Docker's gateway to the server. Any other address is
// another container on the same network, which would be past the firewall.
const doors = `{ echo "local all all trust"; echo "local replication all trust"
  for a in 127.0.0.1 $(ip route | sed -n 's/^default via \([0-9.]*\).*/\1/p'); do echo "host all all $a/32 scram-sha-256"; done
} > "$PGDATA/pg_hba.conf"`

// boot runs before the image's own entrypoint. The parameters are written from
// what the service holds at every start, so one that keeps the server from
// starting can be taken back while it is down. An extension is for others to
// create only when it is on the list: Postgres lets a user who is no superuser
// create the ones marked trusted.
const boot = `set -e
export PGDATA=` + dataDir + `/pg
mkdir -p ` + backupDir + `/wal ` + backupDir + `/base
chown postgres:postgres ` + backupDir + ` ` + backupDir + `/wal ` + backupDir + `/base ` + dataDir + `
` + trust + `if [ -n "$NIMBUS_BASE" ] && [ ! -e "$PGDATA" ]; then
  rm -rf "$PGDATA.part"; mkdir -p "$PGDATA.part/pg_wal"
  tar -xzf "` + sourceDir + `/base/$NIMBUS_BASE/base.tar.gz" -C "$PGDATA.part"
  tar -xzf "` + sourceDir + `/base/$NIMBUS_BASE/pg_wal.tar.gz" -C "$PGDATA.part/pg_wal"
  touch "$PGDATA.part/recovery.signal"
  chown -R postgres:postgres "$PGDATA.part"; chmod 700 "$PGDATA.part"; mv "$PGDATA.part" "$PGDATA"
fi
if [ -s "$PGDATA/PG_VERSION" ]; then
  printf %s "$NIMBUS_CONF" | base64 -d > "$PGDATA/postgresql.auto.conf"
  chown postgres:postgres "$PGDATA/postgresql.auto.conf"; chmod 600 "$PGDATA/postgresql.auto.conf"
  ` + doors + `
else # the image runs this once it has made the data
  cat > /docker-entrypoint-initdb.d/conf.sh <<'FIRST'
printf %s "$NIMBUS_CONF" | base64 -d > "$PGDATA/postgresql.auto.conf"
` + doors + `
FIRST
fi
exec docker-entrypoint.sh postgres "$@"`

// archive puts a finished piece of the log beside the backups, whole or not at
// all.
const archive = `cp %p ` + backupDir + `/wal/%f.part && mv ` + backupDir + `/wal/%f.part ` + backupDir + `/wal/%f`

// conf is the file ALTER SYSTEM writes, from the parameters.
func conf(params map[string]string) string {
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		v := strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(params[name])
		fmt.Fprintf(&b, "%s = '%s'\n", name, v)
	}
	return b.String()
}

// Start starts a server, or starts it again, and returns once it takes
// connections and its administrator is as srv says.
func (e *Engine) Start(ctx context.Context, srv Server) error {
	if err := e.start(ctx, srv, "", ""); err != nil {
		return err
	}
	return e.setUp(ctx, srv)
}

// Restore makes srv from what source held at a moment, and starts it.
func (e *Engine) Restore(ctx context.Context, srv, source Server, at time.Time) error {
	base, err := e.prepareRestore(ctx, source, at)
	if err != nil {
		return err
	}
	if err := e.start(ctx, srv, base, e.volume(source, "backup"),
		"-c", "restore_command=cp "+sourceDir+"/wal/%f %p",
		"-c", "recovery_target_time="+at.UTC().Format("2006-01-02 15:04:05.999999")+"+00",
		"-c", "recovery_target_action=promote",
		// It takes no connection until it is done. One that did would refuse to
		// start with, say, a max_connections lowered since the backup.
		"-c", "hot_standby=off"); err != nil {
		return err
	}
	// Again without the other server's backups, which it would hold on to.
	return e.Start(ctx, srv)
}

func (e *Engine) volume(srv Server, what string) string {
	return e.Container(srv.ID, srv.Name) + "-" + what
}

func (e *Engine) start(ctx context.Context, srv Server, base, source string, more ...string) error {
	if err := e.docker.Available(ctx); err != nil {
		return err
	}
	img := image(srv.Version)
	// Only one that is not there: the newest of a version is for whoever owns
	// the machine to fetch, and changes a server under its data.
	if there, err := e.docker.ImagePresent(ctx, img); err != nil {
		return err
	} else if !there {
		if err := e.docker.Pull(ctx, img); err != nil {
			return err
		}
	}
	name := e.Container(srv.ID, srv.Name)
	e.forget(srv.ID)
	if err := e.halt(ctx, name); err != nil {
		return err
	}
	mode := "on"
	if base != "" {
		mode = "off" // it reads another's log, and has none of its own yet
	}
	opts := docker.RunOptions{
		Name: name, Image: img, Entrypoint: "sh",
		Args: append([]string{"-c", boot, "sh", "-c", "archive_mode=" + mode, "-c", "archive_command=" + archive}, more...),
		Env: map[string]string{
			"POSTGRES_USER": Superuser, "POSTGRES_DB": "postgres",
			// For the first start, which wants one or the other. Nothing from
			// outside gets in without a password all the same: see below.
			"POSTGRES_HOST_AUTH_METHOD": "scram-sha-256",
			"POSTGRES_PASSWORD":         rand.Text(), // setUp takes it away
			"POSTGRES_INITDB_ARGS":      "--auth-local=trust --auth-host=scram-sha-256 --encoding=UTF8",
			"NIMBUS_CONF":               base64.StdEncoding.EncodeToString([]byte(conf(srv.Parameters))),
			"NIMBUS_EXTENSIONS":         strings.Join(srv.Extensions, " "),
			"NIMBUS_BASE":               base,
		},
		// Docker chooses the port, so two starts cannot choose the same one.
		Ports:   map[string]string{"127.0.0.1:": "5432"},
		Volumes: map[string]string{e.volume(srv, "data"): dataDir, e.volume(srv, "backup"): backupDir},
		Labels:  map[string]string{docker.LabelResource: srv.ID, docker.LabelRole: Role},
	}
	if source != "" {
		opts.VolumesRO = map[string]string{source: sourceDir}
	}
	if _, err := e.docker.Run(ctx, opts); err != nil {
		return err
	}
	return e.waitReady(ctx, srv, base != "")
}

// halt stops a container properly, which is a clean shutdown for Postgres, and
// removes it.
func (e *Engine) halt(ctx context.Context, name string) error {
	if err := e.docker.Stop(ctx, name); err != nil {
		return err
	}
	return e.docker.Remove(ctx, name)
}

// waitReady waits until the server takes connections over TCP. The one that the
// image runs while it sets itself up listens on its socket alone.
func (e *Engine) waitReady(ctx context.Context, srv Server, restoring bool) error {
	if !restoring { // that takes as long as there is log to read
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, readyAfter)
		defer cancel()
	}
	name := e.Container(srv.ID, srv.Name)
	for {
		if _, err := e.docker.Exec(ctx, name, "pg_isready", "-q", "-h", "127.0.0.1"); err == nil {
			c, err := e.docker.Inspect(ctx, name)
			if err != nil {
				return err
			}
			if srv.Port = docker.HostPort(c, "5432/tcp"); srv.Port == 0 {
				return fmt.Errorf("%s publishes no port", name)
			}
			srv.Verifier = ""
			e.put(srv)
			return nil
		}
		if err := e.pause(ctx, srv); err != nil {
			return err
		}
	}
}

// pause waits before asking again, unless the container has ended.
func (e *Engine) pause(ctx context.Context, srv Server) error {
	name := e.Container(srv.ID, srv.Name)
	if c, err := e.docker.Inspect(ctx, name); err == nil && !c.Running {
		return fmt.Errorf("PostgreSQL ended with code %d: %s", c.ExitCode, e.lastLines(ctx, name))
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("PostgreSQL was not ready in time: %w; its last lines: %s", ctx.Err(), e.lastLines(context.WithoutCancel(ctx), name))
	case <-time.After(readyPoll):
		return nil
	}
}

func (e *Engine) lastLines(ctx context.Context, name string) string {
	out, _ := e.docker.Logs(ctx, name, time.Time{})
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var why []string
	for _, l := range lines {
		if strings.Contains(l, "FATAL:") || strings.Contains(l, "PANIC:") || strings.Contains(l, "DETAIL:") {
			why = append(why, l)
		}
	}
	if len(why) > 0 {
		lines = why
	}
	return strings.Join(lines[max(0, len(lines)-5):], " | ")
}

const serverRoles = "'pg_execute_server_program', 'pg_read_server_files', 'pg_write_server_files'"

// setUp gives the server what the service adds to a stock one. It can be done
// again and again.
func (e *Engine) setUp(ctx context.Context, srv Server) error {
	group := Ident(srv.AdminRole)
	// What Microsoft's access-control page gives the administrator: signs in,
	// is no superuser, creates databases and roles. Owning no superuser's
	// object, it works through the group's ownership of the databases.
	sql := `ALTER ROLE ` + Superuser + ` PASSWORD NULL;
SELECT 'CREATE ROLE ` + group + ` NOLOGIN CREATEDB CREATEROLE' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = ` + Literal(srv.AdminRole) + `) \gexec
GRANT pg_monitor, pg_signal_backend TO ` + group + `;
ALTER DATABASE postgres OWNER TO ` + group + `;
ALTER SCHEMA public OWNER TO ` + group + `;
`
	if major, _ := strconv.Atoi(srv.Version); major < 16 {
		// Until 16 whoever creates roles may join any role but a superuser's,
		// and with these three would run programs and read files as the server.
		// Nothing else keeps the administrator out of them, so they are not there:
		// PostgreSQL knows them by number, and a role that is gone has no member.
		sql += `SET allow_system_table_mods = on;
DELETE FROM pg_auth_members WHERE roleid IN (SELECT oid FROM pg_authid WHERE rolname IN (` + serverRoles + `));
DELETE FROM pg_authid WHERE rolname IN (` + serverRoles + `);
RESET allow_system_table_mods;
`
	}
	if srv.Admin != "" {
		admin := Ident(srv.Admin)
		sql += `SELECT 'CREATE ROLE ` + strings.ReplaceAll(admin, "'", "''") + `' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = ` + Literal(srv.Admin) + `) \gexec
ALTER ROLE ` + admin + ` LOGIN NOSUPERUSER INHERIT CREATEDB CREATEROLE;
GRANT ` + group + ` TO ` + admin + `;
`
		if srv.Verifier != "" {
			sql += `ALTER ROLE ` + admin + ` PASSWORD ` + Literal(srv.Verifier) + `;
`
		}
	}
	_, err := e.query(ctx, srv, "postgres", sql)
	return err
}

// SetAdmin gives a running server the administrator that srv names.
func (e *Engine) SetAdmin(ctx context.Context, srv Server) error {
	if _, err := e.running(srv.ID); err != nil {
		return err
	}
	return e.setUp(ctx, srv)
}

// Stop stops a server. Its volumes stay.
func (e *Engine) Stop(ctx context.Context, id, name string) error {
	e.forget(id)
	return e.halt(ctx, e.Container(id, name))
}

// Remove removes a server and all it held.
func (e *Engine) Remove(ctx context.Context, id, name string) error {
	e.forget(id)
	container := e.Container(id, name)
	return errors.Join(e.docker.Remove(ctx, container),
		e.docker.RemoveVolume(ctx, container+"-data"), e.docker.RemoveVolume(ctx, container+"-backup"))
}

// Adopt takes a container that is up already for srv's, and says whether there
// was one.
func (e *Engine) Adopt(ctx context.Context, srv Server) bool {
	c, err := e.docker.Inspect(ctx, e.Container(srv.ID, srv.Name))
	if err != nil || !c.Running || c.Image != image(srv.Version) {
		return false
	}
	srv.Port, srv.Verifier = docker.HostPort(c, "5432/tcp"), ""
	if srv.Port == 0 {
		return false
	}
	e.put(srv)
	return true
}

// SQLError is what Postgres said about a statement.
type SQLError struct{ Message string }

func (e *SQLError) Error() string { return e.Message }

// pinned are the settings of the service's own sessions. The administrator owns
// the databases it works in and may give them settings, and what a client asks
// for comes before those. Without it a function planted in public would run as
// the superuser, or a database set to read only would lock the service out.
const pinned = "PGOPTIONS=-c search_path=pg_catalog,pg_temp -c standard_conforming_strings=on" +
	" -c default_transaction_read_only=off -c statement_timeout=0 -c lock_timeout=0 -c row_security=off"

// encoding is theirs too: psql finds the end of a quoted text by it, and in some
// a letter's last byte takes the quote after it along.
const encoding = "PGCLIENTENCODING=UTF8"

// query runs SQL as the service, over the container's own socket. The SQL goes
// in on standard input: an argument would be in the machine's process list.
func (e *Engine) query(ctx context.Context, srv Server, db, sql string) (string, error) {
	if strings.ContainsRune(sql+db, 0) {
		// psql drops what follows one on its line, a closing quote with it, and
		// then reads the next line of a name as a statement.
		return "", &SQLError{"a NUL character cannot be sent"}
	}
	if !utf8.ValidString(sql + db) {
		return "", &SQLError{"what is sent has to be UTF-8"}
	}
	var out, errs bytes.Buffer
	code, err := e.docker.ExecStream(ctx, e.Container(srv.ID, srv.Name), strings.NewReader(sql), &out, &errs,
		"env", pinned, encoding, "psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-U", Superuser,
		// Quoted, as a name with an = in it is read as a list of options.
		"-d", "dbname='"+strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(db)+"'")
	if err != nil {
		return "", err
	}
	if code != 0 {
		line, _, _ := strings.Cut(strings.TrimSpace(errs.String()), "\n")
		if _, after, found := strings.Cut(line, "ERROR:"); found {
			return "", &SQLError{strings.TrimSpace(after)}
		}
		return "", fmt.Errorf("psql ended with code %d: %s", code, line)
	}
	return strings.TrimSpace(out.String()), nil
}

// Ident is a name as SQL writes one.
func Ident(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// Literal is a text as SQL writes one.
func Literal(text string) string { return `'` + strings.ReplaceAll(text, `'`, `''`) + `'` }

// Database is one database.
type Database struct {
	Name      string `json:"name"`
	Charset   string `json:"charset"`
	Collation string `json:"collation"`
}

var errDown = errors.New("the server is not running")

func (e *Engine) running(id string) (Server, error) {
	srv := e.Get(id)
	if srv == nil {
		return Server{}, errDown
	}
	return *srv, nil
}

// Databases are the ones there are, whoever made them.
func (e *Engine) Databases(ctx context.Context, id string) ([]Database, error) {
	srv, err := e.running(id)
	if err != nil {
		return nil, err
	}
	out, err := e.query(ctx, srv, "postgres", `SELECT coalesce(json_agg(json_build_object('name', datname,
		'charset', pg_encoding_to_char(encoding), 'collation', datcollate) ORDER BY datname), '[]') FROM pg_database WHERE NOT datistemplate`)
	if err != nil {
		return nil, err
	}
	var dbs []Database
	return dbs, json.Unmarshal([]byte(out), &dbs)
}

// CreateDatabase makes one that the administrators own.
func (e *Engine) CreateDatabase(ctx context.Context, id string, db Database) error {
	srv, err := e.running(id)
	if err != nil {
		return err
	}
	_, err = e.query(ctx, srv, "postgres", fmt.Sprintf(
		"CREATE DATABASE %s OWNER %s TEMPLATE template0 ENCODING %s LC_COLLATE %s LC_CTYPE %s",
		Ident(db.Name), Ident(srv.AdminRole), Literal(db.Charset), Literal(db.Collation), Literal(db.Collation)))
	if err != nil {
		return err
	}
	_, err = e.query(ctx, srv, db.Name, "ALTER SCHEMA public OWNER TO "+Ident(srv.AdminRole))
	return err
}

// DropDatabase drops one, ending who is connected to it.
func (e *Engine) DropDatabase(ctx context.Context, id, name string) error {
	srv, err := e.running(id)
	if err != nil {
		return err
	}
	_, err = e.query(ctx, srv, "postgres", fmt.Sprintf("UPDATE pg_database SET datallowconn = false WHERE datname = %[1]s;\n"+
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = %[1]s;\nDROP DATABASE IF EXISTS %[2]s;", Literal(name), Ident(name)))
	return err
}

// Parameter is one server parameter, as Postgres describes it.
type Parameter struct {
	Name     string   `json:"name"`
	Setting  string   `json:"setting"`
	Default  string   `json:"boot_val"`
	Unit     string   `json:"unit"`
	Type     string   `json:"vartype"` // bool, enum, integer, real or string
	Min      string   `json:"min_val"`
	Max      string   `json:"max_val"`
	Enum     []string `json:"enumvals"`
	Context  string   `json:"context"` // postmaster: only a restart changes it
	Category string   `json:"category"`
	Text     string   `json:"short_desc"`
	Pending  bool     `json:"pending_restart"`
}

// Parameters are all of them.
func (e *Engine) Parameters(ctx context.Context, id string) ([]Parameter, error) {
	srv, err := e.running(id)
	if err != nil {
		return nil, err
	}
	out, err := e.query(ctx, srv, "postgres", `SELECT json_agg(json_build_object('name', name, 'setting', setting, 'boot_val', coalesce(boot_val, ''),
		'unit', coalesce(unit, ''), 'vartype', vartype, 'min_val', coalesce(min_val, ''), 'max_val', coalesce(max_val, ''), 'enumvals', enumvals,
		'context', context, 'category', category, 'short_desc', short_desc, 'pending_restart', pending_restart) ORDER BY name) FROM pg_settings`)
	if err != nil {
		return nil, err
	}
	var all []Parameter
	return all, json.Unmarshal([]byte(out), &all)
}

// SetParameter changes one on a running server. Postgres judges the value. Its
// caller keeps it for the next start.
func (e *Engine) SetParameter(ctx context.Context, id, name, value string) error {
	srv, err := e.running(id)
	if err != nil {
		return err
	}
	values := []string{value}
	if strings.HasSuffix(name, "_libraries") || name == "search_path" || name == "temp_tablespaces" {
		values = strings.Split(value, ",") // a list, of which one literal would be one item
	}
	for i := range values {
		values[i] = Literal(strings.TrimSpace(values[i]))
	}
	_, err = e.query(ctx, srv, "postgres", "ALTER SYSTEM SET "+Ident(name)+" TO "+strings.Join(values, ", ")+";\nSELECT pg_reload_conf();")
	return err
}

// SetExtensions changes which extensions others than the service may create.
func (e *Engine) SetExtensions(ctx context.Context, id string, names []string) error {
	srv, err := e.running(id)
	if err != nil {
		return err
	}
	_, err = e.docker.Exec(ctx, e.Container(srv.ID, srv.Name), "env", "NIMBUS_EXTENSIONS="+strings.Join(names, " "), "sh", "-c", trust)
	return err
}

// Backup is one base backup, named for the moment it was finished: a restore
// can go to any moment after that.
type Backup struct{ At time.Time }

func (b Backup) dir() string { return strconv.FormatInt(b.At.UnixMicro(), 10) }

// Backups are the ones there are, oldest first.
func (e *Engine) Backups(ctx context.Context, id string) ([]Backup, error) {
	srv, err := e.running(id)
	if err != nil {
		return nil, err
	}
	out, err := e.docker.Exec(ctx, e.Container(srv.ID, srv.Name), "ls", backupDir+"/base")
	if err != nil {
		return nil, err
	}
	var all []Backup
	for _, dir := range strings.Fields(string(out)) {
		if n, err := strconv.ParseInt(dir, 10, 64); err == nil {
			all = append(all, Backup{time.UnixMicro(n).UTC()})
		}
	}
	slices.SortFunc(all, func(a, b Backup) int { return a.At.Compare(b.At) })
	return all, nil
}

// TakeBackup makes a base backup.
func (e *Engine) TakeBackup(ctx context.Context, id string) (Backup, error) {
	srv, err := e.running(id)
	if err != nil {
		return Backup{}, err
	}
	name := e.Container(srv.ID, srv.Name)
	part := fmt.Sprintf("%s/base/part-%d", backupDir, time.Now().UnixNano())
	out, err := e.docker.Exec(ctx, name, "env", pinned, encoding, "gosu", "postgres", "sh", "-c",
		"rm -rf "+backupDir+"/base/part-* && pg_basebackup -U "+Superuser+" -D "+part+" -F tar -z -X stream -c fast"+
			" && at=$(psql -X -A -t -U "+Superuser+" -d postgres -c 'SELECT ceil(extract(epoch FROM clock_timestamp()) * 1000000)::bigint')"+
			" && mv "+part+" "+backupDir+"/base/$at && echo $at")
	if err != nil {
		return Backup{}, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return Backup{}, fmt.Errorf("the backup did not say when it ended: %q", out)
	}
	return Backup{time.UnixMicro(n).UTC()}, nil
}

// DropBackup removes one.
func (e *Engine) DropBackup(ctx context.Context, id string, b Backup) error {
	srv, err := e.running(id)
	if err != nil {
		return err
	}
	_, err = e.docker.Exec(ctx, e.Container(srv.ID, srv.Name), "rm", "-rf", backupDir+"/base/"+b.dir())
	return err
}

// PruneLog removes the archived log from before the oldest backup, which no
// restore can use.
func (e *Engine) PruneLog(ctx context.Context, id string) error {
	srv, err := e.running(id)
	if err != nil {
		return err
	}
	all, err := e.Backups(ctx, id)
	if err != nil || len(all) == 0 {
		return err
	}
	_, err = e.docker.Exec(ctx, e.Container(srv.ID, srv.Name), "gosu", "postgres", "sh", "-c",
		"first=$(tar -xzOf "+backupDir+"/base/"+all[0].dir()+"/base.tar.gz backup_label | sed -n 's/^START WAL LOCATION.*file \\([0-9A-F]*\\).*/\\1/p')"+
			" && test -n \"$first\" && pg_archivecleanup "+backupDir+"/wal \"$first\"")
	return err
}

// ErrNoBackup is a restore to a moment before the first backup.
var ErrNoBackup = errors.New("there is no backup from before that moment")

// prepareRestore finds the backup to begin with and makes sure the log reaches
// the moment. The log a server is writing is not archived until it is full, and
// a recovery that ends before its target is refused by Postgres, so a mark is
// written after the moment and the log is closed behind it.
func (e *Engine) prepareRestore(ctx context.Context, source Server, at time.Time) (string, error) {
	running, err := e.running(source.ID)
	if err != nil {
		// A stopped server is started for this, and stopped again. Nobody can
		// connect meanwhile: that is for the caller, who knows it is stopped.
		if err := e.start(ctx, source, "", ""); err != nil {
			return "", err
		}
		defer func() { _ = e.Stop(context.WithoutCancel(ctx), source.ID, source.Name) }()
		running = source
	}
	all, err := e.Backups(ctx, source.ID)
	if err != nil {
		return "", err
	}
	base := ""
	for _, b := range all {
		if !b.At.After(at) {
			base = b.dir()
		}
	}
	if base == "" {
		return "", ErrNoBackup
	}
	segment, err := e.query(ctx, running, "postgres", fmt.Sprintf(
		"SELECT pg_sleep(least(30, greatest(0, extract(epoch FROM to_timestamp(%f) - clock_timestamp()) + 0.05)));\n"+
			"SELECT pg_logical_emit_message(true, 'nimbus', 'restore');\nSELECT 'segment ' || pg_walfile_name(pg_switch_wal());",
		float64(at.UnixMicro())/1e6))
	if err != nil {
		return "", err
	}
	_, segment, _ = strings.Cut(segment, "segment ")
	for {
		if _, err := e.docker.Exec(ctx, e.Container(source.ID, source.Name), "test", "-e", backupDir+"/wal/"+strings.TrimSpace(segment)); err == nil {
			return base, nil
		}
		if err := e.pause(ctx, source); err != nil {
			return "", err
		}
	}
}
