package storage

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/nfs"
	"github.com/Asere231/nimbusv2/internal/nfs/nfstest"
)

func exportShares(t *testing.T, h *Handler) (addr string, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := nfs.New(nfs.Config{Exports: h.Exports()})
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Close)
	return ln.Addr().String(), srv.Close
}

func nfsLab(t *testing.T, squash string) (*Handler, *Account) {
	h := &Handler{store: NewStore(), AccountSettings: func(account string) AccountSettings {
		return AccountSettings{Kind: "FileStorage", Premium: true, HTTPSOnly: account == "sthttps"}
	}}
	a := h.store.CreateAccount("stnfs")
	a.PutShare("data", ShareSettings{Quota: 1, NFS: true, Squash: squash})
	a.PutShare("smb", ShareSettings{Quota: 1})
	h.store.CreateAccount("sthttps").PutShare("data", ShareSettings{Quota: 1, NFS: true})
	return h, a
}

func said(t *testing.T, what string, got uint32, want nfs.Errno) {
	t.Helper()
	if got != uint32(want) {
		t.Errorf("%s: %d, want %d", what, got, want)
	}
}

const d = "/stnfs/data"

func TestAnNFSShareIsALinuxDirectory(t *testing.T) {
	h, _ := nfsLab(t, "")
	addr, _ := exportShares(t, h)
	c := nfstest.Dial(t, addr, "one", 0, 0)
	if got, _ := c.List("/", 4096); !slices.Equal(got, []string{"stnfs"}) {
		t.Error("accounts:", got, "and one that takes HTTPS only has none to mount")
	}
	if got, _ := c.List("/stnfs", 4096); !slices.Equal(got, []string{"data"}) {
		t.Error("shares:", got, "and one that has SMB is not mounted so")
	}
	said(t, "put", c.Put(d+"/a", "hello world", 0o644), 0)
	said(t, "put another case", c.Put(d+"/A", "x", 0o600), 0)
	s, _ := c.Open(d+"/a", 3, "", 0)
	said(t, "write past the end", c.Write(d+"/a", s, 14, "end"), 0)
	if got, _ := c.Read(d+"/a", s, 6, 100); got != "world\x00\x00\x00end" {
		t.Errorf("%q", got)
	}
	said(t, "cut", c.Set(d+"/a", 1<<4, 0, nfstest.Msg{}.U64(5)), 0)
	if got, _ := c.Read(d+"/a", s, 0, 100); got != "hello" {
		t.Errorf("%q", got)
	}
	before, _ := c.Stat(d + "/a")
	said(t, "chmod", c.Set(d+"/a", 0, 1<<1, nfstest.Msg{}.U32(0o640)), 0)
	now, _ := c.Stat(d + "/a")
	if now.Mode != 0o640 || now.Size != 5 || now.Change <= before.Change || now.Owner != "0:0" || now.Kind != 1 {
		t.Errorf("%+v, before %+v", now, before)
	}
	said(t, "no room", c.Set(d+"/a", 1<<4, 0, nfstest.Msg{}.U64(2<<30)), nfs.ErrNoSpace)

	said(t, "mkdir", c.Mkdir(d+"/dir", 0o755), 0)
	said(t, "mkdir twice", c.Mkdir(d+"/dir", 0o755), nfs.ErrExist)
	said(t, "symlink", c.Symlink(d+"/dir/l", "../a"), 0)
	if a, _ := c.Do(nfstest.At(d + "/dir/l").Op(27)); a.GetText() != "../a" {
		t.Error("the link says something else")
	}
	said(t, "through a link", c.Mkdir(d+"/dir/l/x", 0o755), nfs.ErrNotDir)
	said(t, "not empty", c.Remove(d+"/dir"), nfs.ErrNotEmpty)
	said(t, "into itself", c.Rename(d+"/dir", d+"/dir/sub"), nfs.ErrInval)
	said(t, "file over a directory", c.Rename(d+"/a", d+"/dir"), nfs.ErrExist)
	said(t, "rename over", c.Rename(d+"/A", d+"/dir/l"), 0)
	said(t, "gone", c.Remove(d+"/A"), nfs.ErrNoEnt)
	said(t, "remove", c.Remove(d+"/a"), 0)
	if _, st := c.Read(d+"/a", s, 0, 1); st != uint32(nfs.ErrNoEnt) {
		t.Error(st)
	}
	for _, name := range []string{"", ".", "..", "a/b", "a\x00", "\xff", strings.Repeat("n", 256)} {
		if st := c.Put(d+"/dir", "x", 0o644); st != uint32(nfs.ErrIsDir) {
			t.Fatal(st)
		}
		if _, st := c.Do(nfstest.At(d).Op(6, nfstest.Msg{}.U32(2).Text(name).Raw(nfstest.Mode(0o755)))); st == 0 {
			t.Errorf("a directory called %q", name)
		}
	}

	// A listing in small pieces has each name once, though some go meanwhile.
	for i := range 60 {
		c.Put(fmt.Sprintf("%s/dir/f%02d", d, i), "", 0o644)
	}
	if got, _ := c.List(d+"/dir", 300); len(got) != 61 || len(slices.Compact(slices.Sorted(slices.Values(got)))) != 61 {
		t.Error(len(got), got)
	}
	if _, st := c.List(d+"/dir", 16); st != 10005 {
		t.Error("too small a piece:", st)
	}
	said(t, "above the shares", c.Mkdir("/stnfs/new", 0o755), 10004)
}

func TestModesDecideOnAnNFSShare(t *testing.T) {
	h, a := nfsLab(t, "")
	addr, _ := exportShares(t, h)
	root, joe := nfstest.Dial(t, addr, "root", 0, 0), nfstest.Dial(t, addr, "joe", 1000, 100)
	said(t, "no write in the root", joe.Put(d+"/x", "", 0o644), nfs.ErrAccess)
	said(t, "chmod by another", joe.Set(d, 0, 1<<1, nfstest.Msg{}.U32(0o777)), nfs.ErrPerm)
	said(t, "chmod", root.Set(d, 0, 1<<1, nfstest.Msg{}.U32(0o1777)), 0)
	said(t, "now", joe.Put(d+"/mine", "x", 0o400), 0)
	if at, _ := joe.Stat(d + "/mine"); at.Owner != "1000:100" {
		t.Error(at)
	}
	_, st := joe.Open(d+"/mine", 2, "", 0)
	said(t, "write one's own that is read-only", st, nfs.ErrAccess)
	_, st = root.Open(d+"/mine", 2, "", 0)
	said(t, "root", st, 0)
	said(t, "chown by its owner", joe.Set(d+"/mine", 0, 1<<4, nfstest.Msg{}.Text("0")), nfs.ErrPerm)
	said(t, "a group one is not in", joe.Set(d+"/mine", 0, 1<<5, nfstest.Msg{}.Text("0")), nfs.ErrPerm)
	joe.Groups = []uint32{7}
	said(t, "a group one is in", joe.Set(d+"/mine", 0, 1<<5, nfstest.Msg{}.Text("7")), 0)
	said(t, "an owner by name", root.Set(d+"/mine", 0, 1<<4, nfstest.Msg{}.Text("joe@here")), 10039)

	root.Put(d+"/secret", "s", 0o600)
	_, st = joe.Open(d+"/secret", 1, "", 0)
	said(t, "another's", st, nfs.ErrAccess)
	_, st = joe.Read(d+"/secret", make(nfstest.State, 16), 0, 10)
	said(t, "without opening it", st, nfs.ErrAccess)
	reclaim := func(c *nfstest.Client, path string) uint32 {
		_, st := c.Do(nfstest.At(path).Op(18, nfstest.Msg{}.U32(0, 1, 0).U64(c.ID()).Text("owner").U32(0, 1, 0)))
		return st
	}
	said(t, "said to have been open before", reclaim(joe, d+"/secret"), nfs.ErrAccess)
	said(t, "one's own", reclaim(joe, d+"/mine"), 0)
	s, _ := root.Open(d+"/secret", 1, "", 0)
	_, st = joe.Read(d+"/secret", s, 0, 10)
	said(t, "with what somebody else has open", st, 10025)
	said(t, "write what is open to be read", root.Write(d+"/secret", s, 0, "x"), 10038)
	said(t, "another's in a sticky directory", joe.Remove(d+"/secret"), nfs.ErrAccess)
	said(t, "or moved over", joe.Rename(d+"/mine", d+"/secret"), nfs.ErrAccess)
	root.Mkdir(d+"/closed", 0o700)
	root.Put(d+"/closed/f", "f", 0o666)
	_, st = joe.Open(d+"/closed/f", 1, "", 0)
	said(t, "in a closed directory", st, nfs.ErrAccess)

	// Root is somebody else where the share says so.
	a.PutShare("data", ShareSettings{Squash: "RootSquash"})
	_, st = root.Open(d+"/closed/f", 1, "", 0)
	said(t, "a squashed root", st, nfs.ErrAccess)
	root.Put(d+"/squashed", "", 0o644)
	if at, _ := root.Stat(d + "/squashed"); at.Owner != "65534:65534" {
		t.Error(at)
	}
	a.PutShare("data", ShareSettings{Squash: "AllSquash"})
	joe.Put(d+"/all", "", 0o644)
	if at, _ := joe.Stat(d + "/all"); at.Owner != "65534:65534" {
		t.Error(at)
	}
}

func TestLocksKeepClientsApart(t *testing.T) {
	h, _ := nfsLab(t, "")
	addr, _ := exportShares(t, h)
	one, two := nfstest.Dial(t, addr, "one", 0, 0), nfstest.Dial(t, addr, "two", 0, 0)
	const f, all = d + "/f", ^uint64(0)
	one.Put(f, "0123456789", 0o666)
	so, _ := one.Open(f, 3, "", 0)
	st, _ := two.Open(f, 3, "", 0)
	lock, no := one.Lock(f, so, true, 2, 4)
	said(t, "lock", no, 0)
	_, no = two.Lock(f, st, true, 5, 1)
	said(t, "in it", no, 10010)
	_, no = two.Lock(f, st, true, 6, all)
	said(t, "beside it", no, 0)
	lock, no = one.Unlock(f, lock, 3, 1)
	said(t, "a hole in it", no, 0)
	_, no = two.Do(nfstest.At(f).Op(13, nfstest.Msg{}.U32(2).U64(3).U64(1).U64(two.ID()).Text("locker")))
	said(t, "the hole is free", no, 0)
	_, no = two.Do(nfstest.At(f).Op(13, nfstest.Msg{}.U32(1).U64(3).U64(2).U64(two.ID()).Text("locker")))
	said(t, "what is after it is not", no, 10010)
	said(t, "close with a lock", one.Close(f, so), 10037)
	_, no = one.Unlock(f, lock, 0, all)
	said(t, "unlock", no, 0)
	said(t, "close", one.Close(f, so), 0)
	_, no = two.Lock(f, st, true, 0, 0)
	said(t, "a lock of nothing", no, nfs.ErrInval)

	// A machine that begins again has let go of what it had.
	so, _ = one.Open(f, 3, "", 0)
	_, no = one.Lock(f, so, true, 8, 1)
	said(t, "while the other has it", no, 10010)
	two = nfstest.Dial(t, addr, "two", 0, 0)
	_, no = one.Lock(f, so, true, 8, 1)
	said(t, "after the other began again", no, 0)
	_, no = one.Open(d+"/new", 3, "exclusive", 0o644)
	said(t, "exclusive", no, 0)
	_, no = two.Open(d+"/new", 3, "exclusive", 0o644)
	said(t, "the same verifier is the same request sent again", no, 0)
}

func TestACallThatIsSentTwiceIsCarriedOutOnce(t *testing.T) {
	h, _ := nfsLab(t, "")
	addr, _ := exportShares(t, h)
	c := nfstest.Dial(t, addr, "one", 0, 0)
	said(t, "mkdir", c.Mkdir(d+"/once", 0o755), 0)
	c.Connect() // the connection was lost before the answer came
	if _, st := c.Again(); st != 0 {
		t.Error("the answer it had was success, and now it is", st)
	}
	if _, st := c.Call(1, nfstest.Msg{}.U32(24)); st != 10071 {
		t.Error("without a session:", st)
	}
}

func TestAnNFSShareSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	h, a := nfsLab(t, "")
	h.store.dir = dir
	addr, stop := exportShares(t, h)
	c := nfstest.Dial(t, addr, "one", 0, 0)
	c.Mkdir(d+"/Dir", 0o750)
	c.Put(d+"/Dir/f", "content", 0o640)
	c.Symlink(d+"/Dir/l", "f")
	c.Set(d+"/Dir/f", 0, 1<<4|1<<5, nfstest.Msg{}.Text("33").Text("44"))
	handle, _ := c.Do(nfstest.At(d + "/Dir/f").Op(10))
	fh := handle.GetText()
	was, _ := c.Stat(d + "/Dir/f")
	stop()
	h.store.SaveShares(a)

	h2 := &Handler{store: NewStore(), AccountSettings: h.AccountSettings}
	h2.store.dir = dir
	h2.store.load()
	addr, _ = exportShares(t, h2)
	c = nfstest.Dial(t, addr, "one", 0, 0)
	if now, st := c.Stat(d + "/Dir/f"); st != 0 || now != was || now.Owner != "33:44" || now.Mode != 0o640 {
		t.Errorf("%+v, was %+v (%d)", now, was, st)
	}
	a2, st := c.Do(nfstest.Op(22, nfstest.Msg{}.Text(fh)).Op(25, make(nfstest.Msg, 16), nfstest.Msg{}.U64(0).U32(100)))
	if a2.Take(12); st != 0 || a2.GetText() != "content" {
		t.Error("what a client kept of the file does not find it any more:", st)
	}
	// One made anew under the same name is another share.
	acct := h2.store.Account("stnfs")
	acct.mu.Lock()
	delete(acct.shares, "data")
	acct.mu.Unlock()
	acct.PutShare("data", ShareSettings{Quota: 1, NFS: true})
	_, st = c.Do(nfstest.Op(22, nfstest.Msg{}.Text(fh)))
	said(t, "a file of the share before it", st, nfs.ErrStale)
}

func TestAnNFSShareOverREST(t *testing.T) {
	f := newFiles(t)
	f.h.AccountSettings = func(string) AccountSettings { return AccountSettings{Kind: "FileStorage", Premium: true} }
	f.ok(201, "PUT", "/linux?restype=share", "", "x-ms-enabled-protocols", "NFS", "x-ms-root-squash", "RootSquash")
	w := f.ok(200, "GET", "/linux?restype=share", "")
	if got := w.Header().Get("x-ms-enabled-protocols") + " " + w.Header().Get("x-ms-root-squash"); got != "NFS RootSquash" {
		t.Error(got)
	}
	f.ok(200, "PUT", "/linux?restype=share&comp=properties", "", "x-ms-root-squash", "allsquash")
	if got := f.ok(200, "GET", "/?comp=list", "").Body.String(); !strings.Contains(got, "<EnabledProtocols>NFS</EnabledProtocols><RootSquash>AllSquash</RootSquash>") {
		t.Error(got)
	}
	f.no(400, "InvalidHeaderValue", "PUT", "/linux?restype=share&comp=properties", "", "x-ms-enabled-protocols", "SMB")
}

// Each operation, and the mount beside it: both are one share.
func TestFilesOfAnNFSShareOverREST(t *testing.T) {
	h, a := nfsLab(t, "")
	f := filesT{t, h, a}
	addr, _ := exportShares(t, h)
	c := nfstest.Dial(t, addr, "one", 0, 0)
	const link, hard = "?restype=symboliclink", "?restype=hardlink"
	c.List(d, 4096)
	before, _ := c.Stat(d)

	got := f.ok(201, "PUT", "/data/a", "", "x-ms-type", "file", "x-ms-content-length", "5", "x-ms-mode", "rw-r-S---", "x-ms-owner", "7", "x-ms-group", "8").Header()
	same(t, "a file", strings.Join([]string{got.Get("x-ms-mode"), got.Get("x-ms-owner"), got.Get("x-ms-group"), got.Get("x-ms-file-file-type"), got.Get("x-ms-file-attributes"), got.Get("x-ms-file-permission-key")}, " "), "2640 7 8 Regular  ")
	said(t, "it counts against the quota", c.Set(d+"/a", 1<<4, 0, nfstest.Msg{}.U64(1<<30-1)), 0)
	f.ok(201, "PUT", "/data/big", "", "x-ms-type", "file", "x-ms-content-length", "1")
	said(t, "and so does the next", c.Put(d+"/more", "x", 0o644), nfs.ErrNoSpace)
	c.Remove(d + "/more")
	c.Remove(d + "/big")
	c.Set(d+"/a", 1<<4, 0, nfstest.Msg{}.U64(5))
	f.ok(201, "PUT", "/data/a?comp=range", "hello", "x-ms-range", "bytes=0-4", "x-ms-write", "update")
	if at, _ := c.Stat(d + "/a"); at.Mode != 0o2640 || at.Owner != "7:8" || at.Size != 5 {
		t.Errorf("%+v", at)
	}
	if now, _ := c.Stat(d); now.Change <= before.Change {
		t.Error("the directory does not say that it changed")
	}
	got = f.ok(201, "PUT", "/data/D"+dirQ, "").Header()
	same(t, "a directory", got.Get("x-ms-mode")+got.Get("x-ms-owner")+got.Get("x-ms-file-file-type"), "07550Directory")
	f.ok(200, "PUT", "/data/D"+dirQ+"&comp=properties", "", "x-ms-mode", "1777")
	f.ok(201, "PUT", "/data/d"+dirQ, "") // another, by case
	f.ok(201, "PUT", "/data/d/odd:%20name.", "", "x-ms-type", "file", "x-ms-content-length", "0")
	if names, _ := c.List(d+"/d", 4096); !slices.Equal(names, []string{"odd: name."}) {
		t.Error(names)
	}
	f.ok(200, "PUT", "/data/a?comp=properties", "", "x-ms-owner", "9", "x-ms-content-length", "4")
	same(t, "what is left out stays", f.ok(200, "HEAD", "/data/a", "").Header().Get("x-ms-mode"), "2640")
	c.Put(d+"/mounted", "from linux", 0o600)
	same(t, "what a mount wrote", f.ok(200, "GET", "/data/mounted", "").Body.String(), "from linux")

	// Links.
	f.ok(201, "PUT", "/data/D/l"+link, "", "x-ms-link-text", "..%2Fa%20b", "x-ms-owner", "5")
	if r, _ := c.Do(nfstest.At(d + "/D/l").Op(27)); r.GetText() != "../a b" {
		t.Error("the link says something else")
	}
	same(t, "a symbolic link", f.ok(200, "GET", "/data/D/l"+link, "").Header().Get("x-ms-link-text"), "../a%20b")
	same(t, "its type", f.ok(200, "HEAD", "/data/D/l", "").Header().Get("x-ms-file-file-type"), "SymLink")
	f.no(400, "XNfs4FileTypeUnsupportedException", "GET", "/data/D/l", "")
	f.no(400, "XNfs4FileTypeUnsupportedException", "PUT", "/data/D/l?comp=range", "x", "x-ms-range", "bytes=0-0", "x-ms-write", "update")
	f.no(400, "XNfs4FileTypeUnsupportedException", "GET", "/data/a"+link, "")
	f.no(409, "ResourceAlreadyExists", "PUT", "/data/D/l"+link, "", "x-ms-link-text", "x")
	f.no(400, "InvalidHeaderValue", "PUT", "/data/D/m"+link, "")
	f.no(404, "ParentNotFound", "PUT", "/data/no/m"+link, "", "x-ms-link-text", "x")

	same(t, "names", f.ok(201, "PUT", "/data/D/h"+hard, "", "x-ms-type", "file", "x-ms-file-target-file", "/a").Header().Get("x-ms-link-count"), "2")
	same(t, "one file", f.ok(200, "GET", "/data/D/h", "").Body.String(), "hell")
	said(t, "a third, by the mount", c.Link(d+"/D/h", d+"/third"), 0)
	said(t, "twice", c.Link(d+"/D/h", d+"/third"), nfs.ErrExist)
	said(t, "a directory", c.Link(d+"/D", d+"/D2"), nfs.ErrIsDir)
	other := nfstest.Dial(t, addr, "two", 50, 50)
	f.ok(200, "PUT", "/data"+dirQ+"&comp=properties", "", "x-ms-mode", "0777")
	said(t, "of a file one may not write", other.Link(d+"/a", d+"/theirs"), nfs.ErrPerm)
	if f.a.Share("data").root.usage() != 4+10 {
		t.Error("a file with three names is counted", f.a.Share("data").root.usage())
	}
	f.no(400, "XNfs4FileTypeUnsupportedException", "PUT", "/data/D/x"+hard, "", "x-ms-file-target-file", "/d")
	f.no(404, "ResourceNotFound", "PUT", "/data/D/x"+hard, "", "x-ms-file-target-file", "/none")
	f.no(400, "InvalidHeaderValue", "PUT", "/data/D/x"+hard, "")

	// Everything survives, the names together.
	dir := t.TempDir()
	_ = h.store.Persist(dir)
	h.store.SaveShares(a)
	s2 := NewStore()
	_ = s2.Persist(dir)
	kept := s2.Account(a.Name).Share("data")
	_, one := kept.find("a")
	_, two := kept.find("D/h")
	if one == nil || one != two || one.unix.Links != 2 || one.unix.UID != 9 {
		t.Errorf("%+v %+v", one, two)
	}
	snap := kept.snapshot(nil, time.Now())
	_, one = snap.find("a")
	if _, two = snap.find("third"); one != two || one.unix.Links != 2 {
		t.Error("a snapshot has them apart")
	}

	same(t, "left", f.ok(202, "DELETE", "/data/a", "").Header().Get("x-ms-link-count"), "2")
	if at, _ := c.Stat(d + "/third"); at.Size != 4 {
		t.Errorf("%+v", at)
	}
	said(t, "and the mount takes one", c.Remove(d+"/D/h"), 0)
	same(t, "the last", f.ok(202, "DELETE", "/data/third", "").Header().Get("x-ms-link-count"), "0")
	if l := f.ok(200, "GET", "/data"+dirQ+"&comp=list", "").Body.String(); strings.Contains(l, "third") || !strings.Contains(l, "<Name>D</Name>") || !strings.Contains(l, "<Name>d</Name>") {
		t.Error(l)
	}

	// Copies.
	src := "https://stnfs.file.storage.nimbus.localhost:4701/data/mounted"
	f.ok(202, "PUT", "/data/c", "", "x-ms-copy-source", src, "x-ms-file-mode-copy-mode", "source", "x-ms-file-owner-copy-mode", "override", "x-ms-owner", "3", "x-ms-group", "4")
	if at, _ := c.Stat(d + "/c"); at.Mode != 0o600 || at.Owner != "3:4" || at.Size != 10 {
		t.Errorf("%+v", at)
	}
	f.no(400, "MissingRequiredHeader", "PUT", "/data/c", "", "x-ms-copy-source", src, "x-ms-file-mode-copy-mode", "override")

	file := []string{"x-ms-type", "file", "x-ms-content-length", "0"}
	for _, bad := range [][3]string{{"InvalidHeaderValue", "x-ms-mode", "99"}, {"InvalidHeaderValue", "x-ms-mode", "rwxrwxrwX"}, {"InvalidHeaderValue", "x-ms-owner", "me"},
		{"UnsupportedHeader", "x-ms-file-permission", "O:SYG:SYD:"}, {"UnsupportedHeader", "x-ms-file-attributes", "ReadOnly"},
		{"FeatureVersionMismatch", "x-ms-version", "2024-11-04"}} {
		f.no(400, bad[0], "PUT", "/data/e", "", append(file, bad[1], bad[2])...)
	}
	f.no(400, "InvalidResourceName", "PUT", "/data/e/%2e%2e", "", file...)
	for _, op := range []string{"/data/c?comp=lease", "/data/c?comp=rename", "/data/c?comp=forceclosehandles", "/data" + permQ} {
		f.no(400, "FeatureNotSupportedForNfsShare", "PUT", op, "{}")
	}
}

func FuzzNFSMessage(f *testing.F) {
	h := &Handler{store: NewStore(), AccountSettings: func(string) AccountSettings { return AccountSettings{} }}
	h.store.CreateAccount("stnfs").PutShare("data", ShareSettings{Quota: 1, NFS: true})
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	srv := nfs.New(nfs.Config{Exports: h.Exports()})
	go func() { _ = srv.Serve(ln) }()
	f.Cleanup(srv.Close)
	f.Add(uint32(18), []byte("0123456789abcdef"))
	f.Add(uint32(34), make([]byte, 64))
	c := nfstest.Dial(f, ln.Addr().String(), "fuzz", 0, 0) // one connection, or the machine has no ports left
	f.Fuzz(func(t *testing.T, op uint32, args []byte) {
		c.T = t
		c.Session()
		c.Do(nfstest.At(d).Op(op%60, args)) // which ends the test when no answer comes
	})
}
