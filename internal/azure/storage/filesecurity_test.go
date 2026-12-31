package storage

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Asere231/nimbusv2/internal/smb"
	"github.com/Asere231/nimbusv2/internal/winsec"
)

const permQ = "?restype=share&comp=filepermission"

func (f filesT) sddl(key string) string {
	f.t.Helper()
	var out map[string]string
	if err := json.Unmarshal(f.ok(200, "GET", "/data"+permQ, "", "x-ms-file-permission-key", key).Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out["permission"]
}

func (f filesT) key(path string) string {
	f.t.Helper()
	return f.ok(200, "HEAD", path, "").Header().Get("x-ms-file-permission-key")
}

const mine = "O:S-1-5-21-1-2-3-1001G:S-1-5-21-1-2-3-513D:(A;;FA;;;SY)(A;OICI;FR;;;S-1-5-21-1-2-3-1001)"

func TestAFilesWindowsPermissionsOverREST(t *testing.T) {
	f := newFiles(t)
	f.ok(201, "PUT", "/data/a", "", "x-ms-type", "file", "x-ms-content-length", "1")
	if got := f.sddl(f.key("/data/a")); !strings.HasPrefix(got, "O:SYG:SYD:AI(A;ID;FA;;;BA)") {
		t.Error("what a new file gets from the root:", got)
	}
	// By itself, by key, and what a directory hands down.
	key := f.ok(201, "PUT", "/data"+permQ, `{"permission":"`+mine+`"}`).Header().Get("x-ms-file-permission-key")
	same(t, "kept", f.sddl(key), mine)
	same(t, "one descriptor, one key", f.ok(201, "PUT", "/data"+permQ, `{"permission":"`+mine+`"}`).Header().Get("x-ms-file-permission-key"), key)
	same(t, "the header", f.ok(201, "PUT", "/data/d"+dirQ, "", "x-ms-file-permission", mine).Header().Get("x-ms-file-permission-key"), key)
	f.ok(201, "PUT", "/data/d/b", "", "x-ms-type", "file", "x-ms-content-length", "1")
	below := "O:S-1-5-21-1-2-3-1001G:S-1-5-21-1-2-3-513D:AI(A;ID;FR;;;S-1-5-21-1-2-3-1001)"
	same(t, "handed down", f.sddl(f.key("/data/d/b")), below)
	f.ok(200, "PUT", "/data/d/b?comp=properties", "", "x-ms-file-permission-key", key)
	same(t, "set by key", f.key("/data/d/b"), key)
	f.ok(200, "PUT", "/data/d/b?comp=properties", "", "x-ms-file-permission", "preserve", "x-ms-content-length", "3")
	same(t, "preserved", f.key("/data/d/b"), key)
	// Binary is the same descriptor.
	out := f.ok(200, "GET", "/data"+permQ, "", "x-ms-file-permission-key", key, "x-ms-file-permission-format", "binary", "x-ms-version", "2025-05-05").Body.String()
	if !strings.Contains(out, `"format":"binary"`) {
		t.Error(out)
	}
	same(t, "binary", f.ok(201, "PUT", "/data"+permQ, out).Header().Get("x-ms-file-permission-key"), key)
	if l := f.ok(200, "GET", "/data/d"+dirQ+"&comp=list&include=PermissionKey", "").Body.String(); !strings.Contains(l, "<PermissionKey>"+key+"</PermissionKey>") {
		t.Error(l)
	}

	// A copy inherits, takes the source's or what is given. A rename keeps.
	src := "https://stfiles.file.storage.nimbus.localhost:4701/data/d/b"
	f.ok(202, "PUT", "/data/c1", "", "x-ms-copy-source", src)
	if got := f.sddl(f.key("/data/c1")); !strings.HasPrefix(got, "O:SYG:SYD:AI(A;ID;FA;;;BA)") {
		t.Error(got)
	}
	f.ok(202, "PUT", "/data/c2", "", "x-ms-copy-source", src, "x-ms-file-permission-copy-mode", "source")
	same(t, "the source's", f.key("/data/c2"), key)
	f.ok(202, "PUT", "/data/c2", "", "x-ms-copy-source", src, "x-ms-file-permission-copy-mode", "override", "x-ms-file-permission", below)
	same(t, "what is given", f.sddl(f.key("/data/c2")), below)
	f.no(400, "MissingRequiredHeader", "PUT", "/data/c3", "", "x-ms-copy-source", src, "x-ms-file-permission-copy-mode", "override")
	f.no(400, "InvalidHeaderValue", "PUT", "/data/c3", "", "x-ms-copy-source", src, "x-ms-file-permission-copy-mode", "both")
	f.ok(200, "PUT", "/data/moved?comp=rename", "", "x-ms-file-rename-source", src)
	same(t, "after a rename", f.key("/data/moved"), key)

	for _, bad := range []string{"x", "O:SYG:SY", "O:DAG:SYD:", "D:(A;;FA;;;WD)"} {
		f.no(400, "FileInvalidPermission", "PUT", "/data/e", "", "x-ms-type", "file", "x-ms-content-length", "1", "x-ms-file-permission", bad)
	}
	f.no(400, "InvalidHeaderValue", "PUT", "/data/e"+dirQ, "", "x-ms-file-permission", mine, "x-ms-file-permission-key", key)
	f.no(400, "InvalidHeaderValue", "PUT", "/data/e"+dirQ, "", "x-ms-file-permission", mine+strings.Repeat("(A;;FA;;;SY)", 800))
	for _, path := range []string{"/data/e" + dirQ, "/data/a?comp=properties"} {
		f.no(400, "FileInvalidPermissionKey", "PUT", path, "", "x-ms-file-permission-key", "1*2")
	}
	f.no(400, "FileInvalidPermissionKey", "GET", "/data"+permQ, "", "x-ms-file-permission-key", "1*2")
	f.no(400, "MissingRequiredHeader", "GET", "/data"+permQ, "")
	f.no(400, "InvalidInput", "PUT", "/data"+permQ, "x")
	f.no(404, "ResourceNotFound", "HEAD", "/data/e", "")
}

// A list as long as one may be, whose entries say one thing in a directory and
// another below it: what it hands down does not fit.
func TestWhatIsTooLargeToHandDown(t *testing.T) {
	f := newFiles(t)
	long := "O:SYG:SYD:" + strings.Repeat("(A;OICI;GA;;;CO)", 2700)
	key := f.ok(201, "PUT", "/data"+permQ, `{"permission":"`+long+`"}`).Header().Get("x-ms-file-permission-key")
	f.ok(201, "PUT", "/data/d"+dirQ, "", "x-ms-file-permission-key", key)
	f.ok(201, "PUT", "/data/d/e"+dirQ, "")
	if got := f.sddl(f.ok(200, "HEAD", "/data/d/e"+dirQ, "").Header().Get("x-ms-file-permission-key")); !strings.HasPrefix(got, "O:SYG:SYD:(A;OICI;FA;;;BA)") {
		t.Error(got[:80])
	}
}

func TestAttributesOverREST(t *testing.T) {
	f := newFiles(t)
	got := f.ok(201, "PUT", "/data/a", "", "x-ms-type", "file", "x-ms-content-length", "1", "x-ms-file-attributes", "ReadOnly | hidden").Header()
	same(t, "attributes", got.Get("x-ms-file-attributes"), "ReadOnly | Hidden")
	f.no(409, "ReadOnlyAttribute", "DELETE", "/data/a", "")
	f.ok(200, "PUT", "/data/a?comp=properties", "", "x-ms-file-attributes", "preserve")
	f.no(409, "ReadOnlyAttribute", "DELETE", "/data/a", "")
	f.ok(200, "PUT", "/data/a?comp=properties", "", "x-ms-file-attributes", "None")
	f.ok(202, "DELETE", "/data/a", "")
	for _, bad := range []string{"Offline", "None|ReadOnly", "Directory", "ReadOnly|"} {
		f.no(400, "InvalidHeaderValue", "PUT", "/data/b", "", "x-ms-type", "file", "x-ms-content-length", "1", "x-ms-file-attributes", bad)
	}
	same(t, "a directory's", f.ok(201, "PUT", "/data/d"+dirQ, "", "x-ms-file-attributes", "Hidden|Directory").Header().Get("x-ms-file-attributes"), "Hidden | Directory")
}

// What a mount sets REST reads, and the other way round, and both survive.
func TestAFilesWindowsPermissionsOnAMount(t *testing.T) {
	h, a, addr := mountLab(t)
	c := mountIt(t, a, addr, 0x0311)
	const readDACL, all = 0x20000 | 0x40000, 0x1f01ff
	id := opened(t, c, "f", smb.How{Access: all, Share: 7, Disposition: 3})
	d, _ := winsec.ParseSDDL(mine)
	want(t, "set", c.SetSecurity(id, winsec.DACL, d.Part(winsec.DACL)), nil)
	b, err := c.Security(id, winsec.Owner|winsec.Group|winsec.DACL, 4096)
	want(t, "read", err, nil)
	now, err := winsec.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := now.SDDL()
	same(t, "on the mount", text, "O:SYG:SY"+mine[strings.Index(mine, "D:"):])
	if _, err := c.Security(id, winsec.DACL, 8); err == nil || !strings.Contains(strings.ToUpper(err.Error()), "C0000023") {
		t.Error("too little room:", err)
	}
	docs := a.Share("docs")
	docs.mu.Lock() // the mount's server writes to it
	_, n := docs.find("f")
	perm, kept := n.perm, string(docs.perms[n.perm])
	docs.mu.Unlock()
	same(t, "in the share", kept, string(now.Bytes()))

	reader := opened(t, c, "f", smb.ReadIt)
	want(t, "with no right to", c.SetSecurity(reader, winsec.DACL, d.Bytes()), smb.StatusAccessDenied)
	dacl := opened(t, c, "f", smb.How{Access: readDACL, Share: 7, Disposition: 1})
	want(t, "the owner is another right", c.SetSecurity(dacl, winsec.Owner, d.Bytes()), smb.StatusAccessDenied)
	if err := c.SetSecurity(dacl, winsec.DACL, []byte("no")); err == nil {
		t.Error("nonsense was taken")
	}

	dir := t.TempDir()
	_ = h.store.Persist(dir)
	h.store.SaveShares(a)
	s2 := NewStore()
	_ = s2.Persist(dir)
	again := s2.Account(a.Name).Share("docs")
	_, n2 := again.find("f")
	if n2 == nil || n2.perm != perm || again.perms[perm] == nil {
		t.Errorf("after a restart: %+v", n2)
	}
	// A share saved before permissions were kept has what it would have had.
	again.root.perm, n2.perm = "", ""
	again.takePerms(nil)
	if s, _ := again.security(n2).SDDL(); !strings.HasPrefix(s, "O:SYG:SYD:AI(A;ID;FA;;;BA)") {
		t.Error(s)
	}
}

func TestAShareKeepsSoManyPermissions(t *testing.T) {
	f := newFiles(t)
	defer func(was int) { maxPermissions = was }(maxPermissions)
	maxPermissions = 1
	f.no(400, "InvalidInput", "PUT", "/data/d"+dirQ, "", "x-ms-file-permission", mine)
	f.no(400, "InvalidInput", "PUT", "/data"+permQ, `{"permission":"`+mine+`"}`)
	f.ok(201, "PUT", "/data/d"+dirQ, "")
}
