package vm

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/mail"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Asere231/nimbusv2/internal/yaml"
)

// cloud-init, which on EC2, on Azure and in Google's Ubuntu images is what
// reads the user data. A container's image has none, so it is read here and
// becomes one shell script that the instance runs at its first boot. What it
// understands is what cloud-init's own pages say of it (user-data formats and
// the module reference, 25.x, read 2026-12-28):
//
//   - a script, by its #! line; a boothook; several of anything in a MIME
//     message or a #cloud-config-archive; any of them compressed with gzip
//   - a #cloud-config with bootcmd, write_files, groups, users, timezone,
//     packages, runcmd and final_message
//
// Anything else in a cloud-config is named on the console and left out, as
// cloud-init itself warns and goes on. Text that is none of these runs nothing:
// a script without its #! line works on no real machine either.

// ciPart is one piece of user data, by its MIME type.
type ciPart struct{ kind, name, text string }

const (
	ciScript   = "text/x-shellscript"
	ciPerBoot  = "text/x-shellscript-per-boot"
	ciBoothook = "text/cloud-boothook"
	ciConfig   = "text/cloud-config"
	ciArchive  = "text/cloud-config-archive"
	ciMost     = 2 << 20 // of what user data may unpack to, all of it together
)

// ciStarts is how a piece says what it is, the longer beginnings first.
var ciStarts = []struct{ start, kind string }{
	{"#cloud-config-archive", ciArchive},
	{"#cloud-config-jsonp", "text/cloud-config-jsonp"},
	{"#cloud-config", ciConfig},
	{"#cloud-boothook", ciBoothook},
	{"#include", "text/x-include-url"},
	{"#part-handler", "text/part-handler"},
	{"## template: jinja", "text/jinja2"},
	{"#!", ciScript},
}

// ciReader collects what user data says to do.
type ciReader struct {
	hooks, scripts, perBoot []ciPart
	config                  map[string]any
	notes                   []string
	left                    int // of ciMost
}

func (r *ciReader) note(format string, args ...any) {
	r.notes = append(r.notes, "cloud-init: "+fmt.Sprintf(format, args...))
}

// cloudInitScript is user data as the scripts that carry it out: at the first
// boot, and at each later one.
func cloudInitScript(userData string) (first, later string) {
	r := &ciReader{config: map[string]any{}, left: ciMost}
	r.read(ciPart{text: userData}, 0)
	slices.SortStableFunc(r.scripts, func(a, b ciPart) int { return cmp.Compare(a.name, b.name) })

	begin := "#!/bin/sh\n" + shRun + "mkdir -p /var/lib/cloud/instance/scripts\n"
	bootcmd := r.commands("bootcmd")
	always := func(b *strings.Builder) {
		for _, p := range r.hooks {
			b.WriteString(p.run())
		}
		b.WriteString(bootcmd)
	}
	var b strings.Builder
	config := r.modules(always)
	b.WriteString(begin)
	for _, n := range r.notes {
		b.WriteString("echo " + sh(n) + "\n")
	}
	b.WriteString(config)
	b.WriteString("date > /var/lib/cloud/instance/boot-finished\n") // what scripts wait for
	first = b.String()

	b.Reset()
	always(&b)
	for _, p := range r.perBoot {
		b.WriteString(p.run())
	}
	if b.Len() > 0 {
		later = begin + b.String()
	}
	return first, later
}

// read sorts one piece to where it belongs.
func (r *ciReader) read(p ciPart, depth int) {
	if depth > 5 {
		r.note("user data inside user data inside user data; the rest is left out")
		return
	}
	if strings.HasPrefix(p.text, "\x1f\x8b") {
		out, err := r.gunzip(p.text)
		if err != nil {
			r.note("the compressed user data cannot be read: %v", err)
			return
		}
		p.text = out
		r.read(p, depth+1)
		return
	}
	text := strings.ToLower(strings.TrimLeft(p.text[:min(len(p.text), 4096)], " \t\r\n"))
	if text == "" {
		return
	}
	if text[0] != '#' && strings.Contains(text, "mime-version:") {
		r.message(p.text, depth)
		return
	}
	// A type that says what it is wins, except the ones that say nothing.
	switch p.kind {
	case "", "text/plain", "text/x-not-multipart":
		p.kind = ""
		for _, s := range ciStarts {
			if strings.HasPrefix(text, s.start) {
				p.kind = s.kind
				break
			}
		}
	}
	if p.name == "" {
		p.name = fmt.Sprintf("part-%03d", len(r.scripts)+1)
	}
	switch p.kind {
	case ciScript, ciPerBoot, "text/x-shellscript-per-once", "text/x-shellscript-per-instance":
		if !strings.HasPrefix(p.text, "#!") {
			r.note("%s is not run: its first two characters have to be #!", p.name)
			return
		}
		if r.scripts = append(r.scripts, p); p.kind == ciPerBoot {
			r.perBoot = append(r.perBoot, p)
		}
	case ciBoothook:
		r.hooks = append(r.hooks, p)
	case ciConfig:
		r.merge(p.text)
	case ciArchive:
		doc, err := yaml.Parse(p.text)
		if err != nil {
			r.note("the cloud-config-archive cannot be read: %v", err)
			return
		}
		for _, raw := range ciList(doc) {
			one := ciPart{text: ciText(raw)}
			if m, ok := raw.(map[string]any); ok {
				one = ciPart{ciText(m["type"]), ciName(ciText(m["filename"])), ciText(m["content"])}
			}
			r.read(one, depth+1)
		}
	case "":
		r.note("the user data starts with neither #! nor #cloud-config, so nothing runs it")
	default:
		r.note("Nimbus does not do %s", p.kind)
	}
}

// gunzip unpacks text, within what is left for all of them.
func (r *ciReader) gunzip(text string) (string, error) {
	z, err := gzip.NewReader(strings.NewReader(text))
	if err != nil {
		return "", err
	}
	out, err := io.ReadAll(io.LimitReader(z, int64(r.left)+1))
	if len(out) > r.left {
		r.left, err = 0, fmt.Errorf("user data may not unpack to more than %d MiB", ciMost>>20)
	}
	if err != nil {
		return "", err
	}
	r.left -= len(out)
	return string(out), nil
}

// message reads a MIME message, which Terraform's cloudinit_config writes.
func (r *ciReader) message(text string, depth int) {
	msg, err := mail.ReadMessage(strings.NewReader(strings.TrimLeft(text, " \t\r\n")))
	if err != nil {
		r.note("the user data's MIME header cannot be read: %v", err)
		return
	}
	kind, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if !strings.HasPrefix(kind, "multipart/") {
		r.part(kind, params["filename"], msg.Header.Get("Content-Transfer-Encoding"), msg.Body, depth)
		return
	}
	parts := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := parts.NextRawPart()
		if err == io.EOF { // bare: the message is whole
			return
		}
		if err != nil {
			r.note("the user data's MIME parts cannot be read: %v", err)
			return
		}
		kind, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		r.part(kind, p.FileName(), p.Header.Get("Content-Transfer-Encoding"), p, depth)
	}
}

func (r *ciReader) part(kind, name, encoding string, body io.Reader, depth int) {
	raw, err := io.ReadAll(body)
	if err == nil && strings.EqualFold(encoding, "base64") {
		raw, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(raw)), ""))
	}
	if err != nil {
		r.note("the part %q cannot be read: %v", name, err)
		return
	}
	r.read(ciPart{kind, ciName(name), string(raw)}, depth+1)
}

// ciName is a file name out of a message, which must stay one.
func ciName(s string) string {
	return strings.TrimLeft(strings.NewReplacer("/", "_", `\`, "_", "\x00", "").Replace(s), ".")
}

// merge adds a cloud-config to those before it: a later one's keys replace an
// earlier one's, unless it asks for lists to be appended.
func (r *ciReader) merge(text string) {
	doc, err := yaml.Parse(text)
	config, ok := doc.(map[string]any)
	if err != nil || (!ok && doc != nil) {
		r.note("the cloud-config is left out: %v", cmp.Or(err, fmt.Errorf("it is not a list of keys and values")))
		return
	}
	how := fmt.Sprint(config["merge_how"], config["merge_type"])
	more := strings.Contains(how, "append") || strings.Contains(how, "recurse_array") || strings.Contains(how, "recurse_list")
	delete(config, "merge_how")
	delete(config, "merge_type")
	for k, v := range config {
		had, isList := r.config[k].([]any)
		if add, ok := v.([]any); ok && isList && more {
			v = append(slices.Clone(had), add...)
		}
		r.config[k] = v
	}
}

// take answers a key and marks it as one that Nimbus does.
func (r *ciReader) take(key string) any {
	v := r.config[key]
	delete(r.config, key)
	return v
}

// modules is the first boot, in cloud-init's order.
func (r *ciReader) modules(always func(*strings.Builder)) string {
	var b strings.Builder
	always(&b)
	var deferred strings.Builder
	for i, raw := range ciList(r.take("write_files")) {
		f, _ := raw.(map[string]any)
		to := &b
		if ciTrue(f["defer"]) {
			to = &deferred
		}
		if err := r.writeFile(to, f); err != nil {
			r.note("write_files, entry %d: %v", i+1, err)
		}
	}
	r.groups(&b)
	r.users(&b)
	if keys := ciList(r.take("ssh_authorized_keys")); len(keys) > 0 {
		sshKeys(&b, "root", keys) // the one user every image has
	}
	if zone := ciText(r.take("timezone")); zone != "" {
		fmt.Fprintf(&b, "if [ -f /usr/share/zoneinfo/%[1]s ]; then ln -sf /usr/share/zoneinfo/%[1]s /etc/localtime; echo %[1]s > /etc/timezone; else echo 'cloud-init: this image does not know the timezone '%[1]s; fi\n", sh(zone))
	}
	r.packages(&b)
	b.WriteString(deferred.String())
	runcmd := r.commands("runcmd")
	for _, p := range r.scripts {
		if runcmd != "" && p.name > "runcmd" {
			b.WriteString(runcmd)
			runcmd = ""
		}
		b.WriteString(p.run())
	}
	b.WriteString(runcmd)
	if v, asked := r.config["final_message"]; asked {
		delete(r.config, "final_message")
		b.WriteString("echo " + sh(ciText(v)) + "\n")
	}
	if len(r.config) > 0 {
		r.note("the cloud-config's %s: Nimbus does not do that", strings.Join(slices.Sorted(maps.Keys(r.config)), ", "))
	}
	return b.String()
}

// commands is bootcmd or runcmd: one script, so that a cd holds for the
// commands after it. A command that is a list is run as it is, without a shell
// reading it.
func (r *ciReader) commands(key string) string {
	v, asked := r.config[key]
	delete(r.config, key)
	if !asked {
		return ""
	}
	var lines []string
	for i, c := range ciList(v) {
		switch c := c.(type) {
		case string:
			lines = append(lines, c)
		case []any:
			words := make([]string, len(c))
			for i, w := range c {
				words[i] = sh(ciText(w))
			}
			lines = append(lines, strings.Join(words, " "))
		case nil:
		default:
			// Usually an unquoted colon, which makes a mapping of the command.
			r.note("%s is left out: entry %d is neither text nor a list. Quote it if it has a colon in it", key, i+1)
			return ""
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return ciPart{name: key, text: "#!/bin/sh\n" + strings.Join(lines, "\n") + "\n"}.run()
}

// run writes a script where cloud-init has them and runs it.
func (p ciPart) run() string {
	at := sh("/var/lib/cloud/instance/scripts/" + p.name)
	return put(p.text, at, ">") + "run " + at + "\n"
}

// put writes text to a path that is quoted already.
func put(text, at, how string) string {
	if utf8.ValidString(text) && !strings.Contains(text, "\x00") {
		return "printf '%s' " + sh(text) + " " + how + " " + at + "\n"
	}
	return "printf '%s' " + base64.StdEncoding.EncodeToString([]byte(text)) + " | base64 -d " + how + " " + at + "\n"
}

func (r *ciReader) writeFile(b *strings.Builder, f map[string]any) error {
	at := ciText(f["path"])
	switch {
	case !strings.HasPrefix(at, "/"):
		return fmt.Errorf("it needs a path that starts with /")
	case f["source"] != nil:
		return fmt.Errorf("%s would be downloaded, which Nimbus does not do", at)
	}
	text := ciText(f["content"])
	for _, how := range []string{"b64", "gz"} { // gz+b64 is unwrapped in this order
		if !strings.Contains(ciEncoding(ciText(f["encoding"])), how) {
			continue
		}
		was := text
		var raw []byte
		var err error
		if how == "gz" {
			text, err = r.gunzip(was)
		} else if raw, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(was), "")); err == nil {
			text = string(raw)
		}
		if err != nil {
			return fmt.Errorf("the content of %s is not %s: %v", at, ciText(f["encoding"]), err)
		}
	}
	how := ">"
	if ciTrue(f["append"]) {
		how = ">>"
	}
	q := sh(at)
	b.WriteString("mkdir -p " + sh(path.Dir(at)) + "\n" + put(text, q, how))
	fmt.Fprintf(b, "chmod %s %s\n", sh(cmp.Or(ciText(f["permissions"]), "0644")), q)
	fmt.Fprintf(b, "chown %s %s\n", sh(cmp.Or(ciText(f["owner"]), "root:root")), q)
	return nil
}

// ciEncoding is a write_files encoding by the two names used above.
func ciEncoding(s string) string {
	return strings.NewReplacer("base64", "b64", "gzip", "gz").Replace(strings.ToLower(s))
}

// ciUser is a name an account or a group may have. It goes into commands and
// files that quoting does not cover.
var ciUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func (r *ciReader) named(what, name string) bool {
	if !ciUser.MatchString(name) {
		r.note("%q is no name for a %s", name, what)
		return false
	}
	return true
}

func (r *ciReader) groups(b *strings.Builder) {
	for _, raw := range ciWords(r.take("groups")) {
		m, ok := raw.(map[string]any)
		if !ok {
			m = map[string]any{ciText(raw): nil}
		}
		for _, name := range slices.Sorted(maps.Keys(m)) {
			if !r.named("group", name) {
				continue
			}
			b.WriteString("newgroup " + name + "\n")
			for _, u := range ciWords(m[name]) {
				if r.named("user", ciText(u)) {
					b.WriteString("member " + ciText(u) + " " + name + "\n")
				}
			}
		}
	}
}

func (r *ciReader) users(b *strings.Builder) {
	for _, raw := range ciWords(r.take("users")) {
		u, _ := raw.(map[string]any)
		name := ciText(u["name"])
		if u == nil {
			name = ciText(raw)
		}
		if name == "default" || !r.named("user", name) {
			continue // the image's own user, which here is root
		}
		// One option for each of the two programs that make a user.
		var long, short string
		option := func(l, s string, v any) {
			if t := ciText(v); t != "" {
				long, short = long+" "+l+" "+sh(t), short+" "+s+" "+sh(t)
			}
		}
		option("-u", "-u", u["uid"])
		option("-s", "-s", u["shell"])
		option("-c", "-g", u["gecos"])
		option("-d", "-h", u["homedir"])
		if g := ciText(u["primary_group"]); g != "" && r.named("group", g) {
			b.WriteString("newgroup " + g + "\n")
			option("-g", "-G", g)
		}
		if ciTrue(u["system"]) {
			long, short = long+" -r", short+" -S"
		}
		if ciTrue(u["no_create_home"]) {
			long, short = long+" -M", short+" -H"
		} else {
			long += " -m"
		}
		fmt.Fprintf(b, "if id %[1]s >/dev/null 2>&1; then echo 'cloud-init: there is a user %[1]s already'; elif command -v useradd >/dev/null; then useradd%[2]s %[1]s; else adduser -D%[3]s %[1]s; fi\n", name, long, short)
		for _, g := range ciWords(u["groups"]) {
			if r.named("group", ciText(g)) {
				fmt.Fprintf(b, "newgroup %[1]s\nmember %[2]s %[1]s\n", ciText(g), name)
			}
		}
		rules := ciList(u["sudo"])
		for _, rule := range rules {
			if t := ciText(rule); t != "" && !strings.EqualFold(t, "false") {
				b.WriteString("mkdir -p /etc/sudoers.d\n" + put(name+" "+t+"\n", "/etc/sudoers.d/90-cloud-init-users", ">>") + "chmod 440 /etc/sudoers.d/90-cloud-init-users\n")
			}
		}
		if keys := ciList(u["ssh_authorized_keys"]); len(keys) > 0 {
			sshKeys(b, name, keys)
		}
		for _, k := range slices.Sorted(maps.Keys(u)) {
			switch k {
			case "name", "uid", "shell", "gecos", "homedir", "primary_group", "system", "no_create_home", "groups", "sudo", "ssh_authorized_keys", "lock_passwd":
			default:
				r.note("the user %s's %s: Nimbus does not do that", name, k)
			}
		}
	}
}

func sshKeys(b *strings.Builder, user string, keys []any) {
	fmt.Fprintf(b, "h=$(eval echo ~%s); mkdir -p \"$h/.ssh\"\n", user)
	for _, k := range keys {
		b.WriteString(put(ciText(k)+"\n", `"$h/.ssh/authorized_keys"`, ">>"))
	}
	fmt.Fprintf(b, "chmod 700 \"$h/.ssh\"; chmod 600 \"$h/.ssh/authorized_keys\"; chown -R %[1]s: \"$h/.ssh\"\n", user)
}

func (r *ciReader) packages(b *strings.Builder) {
	names := ciWords(r.take("packages"))
	update := ciTrue(r.take("package_update")) || ciTrue(r.take("apt_update"))
	upgrade := ciTrue(r.take("package_upgrade")) || ciTrue(r.take("apt_upgrade"))
	if update || upgrade || len(names) > 0 {
		b.WriteString("packages update\n")
	}
	if upgrade {
		b.WriteString("packages upgrade\n")
	}
	args := ""
	for _, p := range names {
		switch p := p.(type) {
		case []any: // a name and a version
			if len(p) == 2 {
				args += " " + sh(ciText(p[0])+"="+ciText(p[1]))
			}
		case map[string]any:
			r.note("packages: Nimbus does not do %s", strings.Join(slices.Sorted(maps.Keys(p)), ", "))
		default:
			args += " " + sh(ciText(p))
		}
	}
	if args != "" {
		b.WriteString("packages install" + args + "\n")
	}
}

// ciList is a value that may be a list or the one thing in it.
func ciList(v any) []any {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		return v
	}
	return []any{v}
}

// ciWords is a list that may be written as one text with commas.
func ciWords(v any) []any {
	s, ok := v.(string)
	if !ok {
		return ciList(v)
	}
	var out []any
	for _, w := range strings.Split(s, ",") {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

func ciText(v any) string { s, _ := v.(string); return s }

func ciTrue(v any) bool {
	switch strings.ToLower(ciText(v)) {
	case "true", "yes", "on", "1", "y":
		return true
	}
	return false
}

// sh quotes text for the shell.
func sh(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// shRun is what the scripts here share. run is a script by the program its #!
// line names, as the kernel would; an image without that program, as alpine is
// without bash, has sh run it and says so.
const shRun = `run() {
  l=; IFS= read -r l < "$1"
  case "$l" in '#!'*) l=${l#??} ;; *) l= ;; esac
  set -f; set -- "$1" $l; set +f
  case "$2" in */env) p=$3 ;; *) p=$2 ;; esac
  if [ -n "$p" ] && command -v "$p" >/dev/null 2>&1; then chmod +x "$1"; "$1"; return; fi
  [ -z "$p" ] || echo "nimbus: this image has no $p, so sh runs the script"
  sh "$1"
}
newgroup() { grep -q "^$1:" /etc/group || if command -v groupadd >/dev/null; then groupadd "$1"; else addgroup "$1"; fi; }
member() { if command -v usermod >/dev/null; then usermod -aG "$2" "$1"; else addgroup "$1" "$2"; fi; }
packages() {
  what=$1; shift
  if command -v apt-get >/dev/null; then
    export DEBIAN_FRONTEND=noninteractive
    case $what in update) apt-get update ;; upgrade) apt-get -y upgrade ;; *) apt-get install -y "$@" ;; esac
  elif command -v apk >/dev/null; then
    case $what in update) apk update ;; upgrade) apk upgrade ;; *) apk add "$@" ;; esac
  elif command -v dnf >/dev/null || command -v microdnf >/dev/null; then
    d=$(command -v dnf || command -v microdnf)
    case $what in update) ;; upgrade) $d -y upgrade ;; *) $d -y install $(echo "$@" | tr = -) ;; esac
  else echo "cloud-init: this image has no package manager that Nimbus knows"; fi
}
`

// pack is a script as an environment variable carries it: base64, and first
// compressed when it is long. A Windows command line holds 32,767 characters.
func pack(script string) string {
	if len(script) < 12000 {
		return base64.StdEncoding.EncodeToString([]byte(script))
	}
	var b bytes.Buffer
	z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	_, _ = z.Write([]byte(script))
	_ = z.Close()
	return "gz:" + base64.StdEncoding.EncodeToString(b.Bytes())
}

// shUnpack writes what pack made of a script to a file.
const shUnpack = `unpack() {
  case "$1" in
    gz:*) printf '%s' "${1#gz:}" | base64 -d | gunzip -c > "$2" ;;
    *) printf '%s' "$1" | base64 -d > "$2" ;;
  esac
}
`
