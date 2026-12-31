package storage

import (
	"bytes"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/smb"
)

// mountLab is an account with a share, served over SMB.
func mountLab(t *testing.T) (h *Handler, a *Account, addr string) {
	t.Helper()
	h = &Handler{store: NewStore(), AccountSettings: func(account string) AccountSettings {
		return AccountSettings{NoSharedKey: account == "nokeys"}
	}}
	a = h.store.CreateAccount("stmount")
	a.PutShare("docs", ShareSettings{Quota: 1})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := smb.New(h.SMB())
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Close)
	return h, a, ln.Addr().String()
}

func mountIt(t *testing.T, a *Account, addr string, dialect uint16) *smb.Client {
	t.Helper()
	c, err := smb.Dial(addr, a.Name, a.Keys[0], "docs", dialect)
	if err != nil {
		t.Fatalf("mounting with %#x: %v", dialect, err)
	}
	t.Cleanup(c.Close)
	return c
}

func opened(t *testing.T, c *smb.Client, path string, how smb.How) uint64 {
	t.Helper()
	id, err := c.Open(path, how)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	return id
}

func want(t *testing.T, what string, got, want error) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func TestAMountedShareHoldsWhatIsWritten(t *testing.T) {
	for _, dialect := range []uint16{0x0300, 0x0302, 0x0311} {
		_, a, addr := mountLab(t)
		c := mountIt(t, a, addr, dialect)
		want(t, "a directory", c.CloseFile(opened(t, c, `sub`, smb.DirIt)), nil)
		big := make([]byte, 700_001)
		rand.New(rand.NewSource(1)).Read(big)
		id := opened(t, c, `sub\Big.bin`, smb.NewIt)
		want(t, "write", c.Write(id, 5, big), nil)
		got, err := c.Read(id, 0, 1<<20)
		if err != nil || !bytes.Equal(got, append(make([]byte, 5), big...)) {
			t.Errorf("read back %d bytes, %v", len(got), err)
		}
		_, err = c.Read(id, int64(len(got)), 10)
		want(t, "read at the end", err, smb.StatusEnd)
		want(t, "resize", c.Resize(id, 7), nil)
		want(t, "rename", c.Rename(id, `Small`, false), nil)
		want(t, "close", c.CloseFile(id), nil)
		_, err = c.Read(id, 0, 1)
		want(t, "read after closing", err, smb.StatusClosed)
		if names, err := c.List(""); err != nil || fmt.Sprint(names) != "[Small sub]" {
			t.Errorf("listing = %v %v", names, err)
		}
		got, _ = c.Read(opened(t, c, `SMALL`, smb.ReadIt), 0, 100)
		if !bytes.Equal(got, append(make([]byte, 5), big[:2]...)) {
			t.Errorf("after the resize = %v", got)
		}
	}
}

func TestWhoMayMount(t *testing.T) {
	h, a, addr := mountLab(t)
	try := func(user, key, share string) error {
		c, err := smb.Dial(addr, user, key, share, 0x0311)
		if err == nil {
			c.Close()
		}
		return err
	}
	want(t, "the second key", try("stmount", a.Keys[1], "docs"), nil)
	want(t, "another key", try("stmount", h.store.CreateAccount("other").Keys[0], "docs"), smb.StatusLogonFailure)
	want(t, "no key", try("stmount", "", "docs"), smb.StatusLogonFailure)
	want(t, "nobody", try("nobody", a.Keys[0], "docs"), smb.StatusLogonFailure)
	want(t, "no such share", try("stmount", a.Keys[0], "nope"), smb.StatusBadShare)
	old := a.Keys[0]
	h.store.RegenerateKey("stmount", 0)
	want(t, "a key that was replaced", try("stmount", old, "docs"), smb.StatusLogonFailure)
	want(t, "an account that takes no key", try("nokeys", h.store.CreateAccount("nokeys").Keys[0], "docs"), smb.StatusLogonFailure)
}

// A message that nobody signed, and one changed on its way, do nothing.
// A key that was changed ends what was mounted with it, and leaves alone what
// was mounted with the other.
func TestANewKeyEndsAMount(t *testing.T) {
	h, a, addr := mountLab(t)
	first := mountIt(t, a, addr, 0x0311)
	id := opened(t, first, "f", smb.NewIt)
	want(t, "before", first.Write(id, 0, []byte("x")), nil)
	second, err := smb.Dial(addr, a.Name, a.Keys[1], "docs", 0x0311)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	h.store.RegenerateKey(a.Name, 0)
	if first.Write(id, 0, []byte("y")) == nil {
		t.Error("written with a key that is gone")
	}
	if _, err := first.Open("f", smb.ReadIt); err == nil {
		t.Error("opened with a key that is gone")
	}
	other := opened(t, second, "f", smb.WriteIt) // and nobody has it open now
	want(t, "with the other key", second.Write(other, 0, []byte("z")), nil)
}

func TestAMountsMessagesAreSigned(t *testing.T) {
	_, a, addr := mountLab(t)
	c := mountIt(t, a, addr, 0x0311)
	id := opened(t, c, "a", smb.NewIt)
	c.Unsigned = true
	if err := c.Write(id, 0, []byte("x")); err == nil {
		t.Error("an unsigned write was done")
	}
	if got := a.ShareUsage("docs"); got != 0 {
		t.Errorf("the share holds %d bytes", got)
	}
}

func TestTwoMounts(t *testing.T) {
	_, a, addr := mountLab(t)
	one, two := mountIt(t, a, addr, 0x0311), mountIt(t, a, addr, 0x0311)
	id := opened(t, one, "f", smb.NewIt)
	want(t, "write", one.Write(id, 0, []byte("hello")), nil)
	other := opened(t, two, "f", smb.WriteIt)
	if got, err := two.Read(other, 0, 10); err != nil || string(got) != "hello" {
		t.Errorf("the other reads %q %v", got, err)
	}
	_, err := two.Open("f", smb.NewIt)
	want(t, "making it again", err, smb.StatusExists)
	_, err = two.Open("f", smb.AloneIt)
	want(t, "having it alone", err, smb.StatusSharingViolation)

	want(t, "lock", one.Lock(id, 0, 3, true, false, false), nil)
	want(t, "lock the same", two.Lock(other, 2, 1, false, false, false), smb.StatusLocked)
	want(t, "write into it", two.Write(other, 1, []byte("x")), smb.StatusConflict)
	want(t, "write beside it", two.Write(other, 3, []byte("LO")), nil)
	done := make(chan error)
	go func() { done <- two.Lock(other, 0, 3, true, false, true) }()
	select {
	case err := <-done:
		t.Errorf("it did not wait: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	want(t, "unlock", one.Lock(id, 0, 3, true, true, false), nil)
	want(t, "the one that waited", <-done, nil)
	two.Close() // and its lock goes with it
	for i := 0; ; i++ {
		if err = one.Lock(id, 0, 3, true, false, false); err == nil || i > 100 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	want(t, "the lock of one that left", err, nil)
}

func TestDeletingThroughAMount(t *testing.T) {
	_, a, addr := mountLab(t)
	c := mountIt(t, a, addr, 0x0311)
	_ = c.CloseFile(opened(t, c, "d", smb.DirIt))
	id := opened(t, c, `d\f`, smb.NewIt)
	_, err := c.Open("d", smb.RemoveIt)
	want(t, "a directory with a file", err, smb.StatusNotEmpty)
	want(t, "deleting an open file", c.CloseFile(opened(t, c, `d\f`, smb.RemoveIt)), nil)
	want(t, "writing to it still", c.Write(id, 0, []byte("x")), nil)
	_, err = c.Open(`d\f`, smb.ReadIt)
	want(t, "opening it", err, smb.StatusDeletePending)
	want(t, "the last close", c.CloseFile(id), nil)
	_, err = c.Open(`d\f`, smb.ReadIt)
	want(t, "opening it then", err, smb.StatusNotFound)
	want(t, "the directory now", c.CloseFile(opened(t, c, "d", smb.RemoveIt)), nil)
	_, err = c.Open(`x*y`, smb.NewIt)
	want(t, "a bad name", err, smb.StatusBadName)
}

// REST and a mount are two ways to one file, and each respects the other.
func TestRESTAndAMount(t *testing.T) {
	h, a, addr := mountLab(t)
	c := mountIt(t, a, addr, 0x0311)
	s := a.Share("docs")
	rest := func(method, query string, header map[string]string) (int, string) {
		r := httptest.NewRequest(method, "/docs/f"+query, nil)
		r.Header.Set("x-ms-version", "2025-05-05")
		for k, v := range header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.serveFile(w, r, a)
		return w.Code, w.Header().Get("x-ms-error-code") + w.Body.String()
	}
	if code, b := rest("PUT", "", map[string]string{"x-ms-type": "file", "x-ms-content-length": "4"}); code != 201 {
		t.Fatalf("create = %d %s", code, b)
	}
	id := opened(t, c, "f", smb.WriteIt)
	want(t, "write", c.Write(id, 0, []byte("from")), nil)
	if code, b := rest("GET", "", nil); code != 200 || b != "from" {
		t.Errorf("REST reads %d %q", code, b)
	}
	for _, method := range []string{"DELETE", "PUT"} {
		if code, b := rest(method, "", map[string]string{"x-ms-type": "file", "x-ms-content-length": "4"}); code != http.StatusConflict || !strings.Contains(b, "SharingViolation") {
			t.Errorf("%s of an open file = %d %s", method, code, b)
		}
	}
	only := make([]byte, 40)
	only[32] = 1 // read-only
	want(t, "attributes", c.Set(id, 4, only), nil)
	if code, b := rest("PUT", "?comp=range", map[string]string{"x-ms-write": "clear", "x-ms-range": "bytes=0-1"}); code != http.StatusConflict || !strings.Contains(b, "ReadOnlyAttribute") {
		t.Errorf("clearing a read-only file = %d %s", code, b)
	}
	only[32] = 0x80 // normal
	want(t, "attributes", c.Set(id, 4, only), nil)
	if code, b := rest("PUT", "?comp=lease", map[string]string{"x-ms-lease-action": "acquire", "x-ms-lease-duration": "-1"}); code != 201 {
		t.Fatalf("lease = %d %s", code, b)
	}
	want(t, "writing a leased file", c.Write(id, 0, []byte("x")), smb.StatusSharingViolation)
	want(t, "close", c.CloseFile(id), nil)
	s.mu.Lock()
	s.root.children["f"].Lease = nil
	s.mu.Unlock()
	if code, b := rest("DELETE", "", nil); code != 202 {
		t.Errorf("delete = %d %s", code, b)
	}
}

func TestAMountHasTheSharesQuota(t *testing.T) {
	_, a, addr := mountLab(t)
	c := mountIt(t, a, addr, 0x0311)
	id := opened(t, c, "f", smb.NewIt)
	want(t, "up to it", c.Resize(id, 1<<30), nil)
	want(t, "past it", c.Write(id, 1<<30, []byte("x")), smb.StatusFull)
}

func TestWhatAMountWroteIsSaved(t *testing.T) {
	dir := t.TempDir()
	h, a, addr := mountLab(t)
	_ = h.store.Persist(dir)
	c := mountIt(t, a, addr, 0x0311)
	id := opened(t, c, "kept", smb.NewIt)
	want(t, "write", c.Write(id, 0, []byte("kept")), nil)
	basic := make([]byte, 40)
	basic[32] = 1 // read-only
	want(t, "attributes", c.Set(id, 4, basic), nil)
	want(t, "close", c.CloseFile(id), nil)
	h.store.FlushShares()
	again := NewStore()
	_ = again.Persist(dir)
	_, n := again.Account("stmount").Share("docs").find("kept")
	if n == nil || n.Size != 4 || attributesOf(n) != "ReadOnly" {
		t.Errorf("after a restart = %+v", n)
	}
	_, err := c.Open("kept", smb.WriteIt)
	want(t, "writing what is read-only", err, smb.StatusAccessDenied)
	time.Sleep(1100 * time.Millisecond) // the save that was on its way has passed
}

func TestManyMountsAtOnce(t *testing.T) {
	_, a, addr := mountLab(t)
	var wg sync.WaitGroup
	var moved atomic.Int64
	for i := range 8 {
		c := mountIt(t, a, addr, 0x0311)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 40 {
				name := fmt.Sprintf("f%d-%d", i, j)
				id, err := c.Open(name, smb.NewIt)
				if err != nil {
					t.Error(err)
					return
				}
				want(t, name, c.Write(id, 0, []byte(name)), nil)
				if j%2 == 0 {
					// Replacing a file that another has open is refused.
					switch err := c.Rename(id, "shared", true); err {
					case nil:
						moved.Add(1)
					case smb.StatusAccessDenied:
					default:
						t.Errorf("%s: %v", name, err)
					}
				}
				want(t, name, c.CloseFile(id), nil)
				if _, err := c.List(""); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	names, err := mountIt(t, a, addr, 0x0311).List("")
	if err != nil || len(names) != 8*40-int(moved.Load())+1 || !slices.Contains(names, "shared") {
		t.Errorf("%d names %v", len(names), err)
	}
}

// Whatever a client sends, the server goes on for the others.
func TestAMountSurvivesNonsense(t *testing.T) {
	_, a, addr := mountLab(t)
	good := mountIt(t, a, addr, 0x0311)
	rng := rand.New(rand.NewSource(7))
	deadline := time.Now().Add(3 * time.Second)
	for i := 0; i < 400 && time.Now().Before(deadline); i++ {
		c, err := smb.Dial(addr, a.Name, a.Keys[0], "docs", 0x0311)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := c.Open("n", smb.WriteIt)
		for range 10 {
			body := make([]byte, rng.Intn(200))
			rng.Read(body)
			cmd := uint16(rng.Intn(20))
			sizes := []uint16{36, 25, 4, 9, 4, 57, 24, 24, 49, 49, 48, 57, 4, 4, 33, 32, 41, 33, 24, 0}
			if len(body) > 40 {
				body[0], body[1] = byte(sizes[cmd]), 0
				for _, at := range []int{8, 16, 24} { // where a handle may be
					if rng.Intn(2) == 0 {
						for k := range 8 {
							body[at+k] = byte(id >> (8 * k))
						}
					}
				}
			}
			if c.Post(cmd, body) != nil {
				break
			}
		}
		c.Close()
	}
	if _, err := good.List(""); err != nil {
		t.Errorf("the good one = %v", err)
	}
}
