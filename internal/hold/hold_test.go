package hold

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// front makes a Front whose one port is free, and answers the port's address.
func front(t *testing.T) *Front {
	t.Helper()
	f, err := NewFront()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func join(t *testing.T, f *Front) *Child {
	t.Helper()
	c, err := Join(strings.TrimPrefix(f.Env(), EnvName+"="))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// serve is a child that answers its name and the address it was called from.
func serve(t *testing.T, f *Front, name string) (*Child, *http.Server, net.Listener) {
	t.Helper()
	c := join(t, f)
	ln, err := c.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("At", fmt.Sprint(r.Context().Value(http.LocalAddrContextKey)))
		fmt.Fprintf(w, "%s %s %s", name, r.RemoteAddr, body)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return c, srv, ln
}

func (f *Front) addr() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ports["127.0.0.1:0"].Addr().String()
}

func TestTheChildSeesTheClientsAddress(t *testing.T) {
	f := front(t)
	c, _, _ := serve(t, f, "one")
	if err := c.Ready(); err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	got, _ := io.ReadAll(conn)
	if want := "one " + conn.LocalAddr().String(); !strings.Contains(string(got), want) || !strings.Contains(string(got), "At: "+f.addr()) {
		t.Errorf("the child answered %q, want it to have seen %q", got, want)
	}
}

// A program on this machine can reach the child's own port. It must not be
// able to say who it is, nor to be served at all.
func TestOnlyTheFrontMayIntroduceAClient(t *testing.T) {
	f := front(t)
	c, _, ln := serve(t, f, "one")
	if err := c.Ready(); err != nil {
		t.Fatal(err)
	}
	for _, first := range []string{
		"GET / HTTP/1.1\r\nHost: x\r\n\r\n",
		f.token + " 10.0.0.1:1\nGET / HTTP/1.1\r\nHost: x\r\n\r\n",
		strings.Repeat("0", 64) + " 10.0.0.1:1\nGET / HTTP/1.1\r\nHost: x\r\n\r\n",
		" 10.0.0.1:1\nGET / HTTP/1.1\r\nHost: x\r\n\r\n",
	} {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(conn, first)
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if got, _ := io.ReadAll(conn); len(got) != 0 {
			t.Errorf("%q was answered %q", first, got)
		}
		conn.Close()
	}
}

// Nor may it become the child, which would be given every client's requests.
func TestAStrangerCannotBecomeTheChild(t *testing.T) {
	f := front(t)
	c, err := Join(f.ctl.Addr().String() + " " + strings.Repeat("0", 64))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Listen("127.0.0.1:0"); err == nil {
		t.Fatal("a child with the wrong secret was given a port")
	}
}

func TestAConnectionWaitsForTheNextChild(t *testing.T) {
	f := front(t)
	c, srv, _ := serve(t, f, "one")
	if err := c.Ready(); err != nil {
		t.Fatal(err)
	}
	where := f.addr()
	if got := get(t, where); !strings.HasPrefix(got, "one ") {
		t.Fatalf("got %q", got)
	}

	srv.Close()
	f.Gone()
	answered := make(chan string, 1)
	go func() { answered <- get(t, where) }()
	select {
	case got := <-answered:
		t.Fatalf("answered %q with no child there", got)
	case <-time.After(300 * time.Millisecond):
	}

	next, _, _ := serve(t, f, "two")
	// Asked for, and not served yet: a child that is still starting gets none.
	select {
	case got := <-answered:
		t.Fatalf("answered %q before the child was ready", got)
	case <-time.After(200 * time.Millisecond):
	}
	if err := next.Ready(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-answered:
		if !strings.HasPrefix(got, "two ") || !strings.HasSuffix(got, " hello") {
			t.Errorf("got %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting request was never answered")
	}
}

// The old child has the connection in its queue and never took it. It goes to
// the new one whole.
func TestAConnectionNobodyTookIsNotLost(t *testing.T) {
	f := front(t)
	old := join(t, f)
	ln, err := old.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Ready(); err != nil { // and never calls Accept
		t.Fatal(err)
	}
	where := f.addr()
	answered := make(chan string, 1)
	go func() { answered <- get(t, where) }()
	time.Sleep(200 * time.Millisecond)
	ln.Close()
	f.Gone()
	next, _, _ := serve(t, f, "two")
	if err := next.Ready(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-answered:
		if !strings.HasPrefix(got, "two ") || !strings.HasSuffix(got, " hello") {
			t.Errorf("got %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the connection was lost")
	}
}

func TestABusyPortIsSaidToTheChild(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	if _, err := join(t, front(t)).Listen(taken.Addr().String()); err == nil {
		t.Fatal("a port that is taken was given out")
	}
}

// What an ended child's key opens must be nothing: its port may be a stranger's
// by the time the front tries it.
func TestEachChildHasAKeyOfItsOwn(t *testing.T) {
	f := front(t)
	one, two := join(t, f), join(t, f)
	if one.key == two.key || one.key == f.token || len(one.key) != 64 {
		t.Errorf("keys %q and %q, and the front's %q", one.key, two.key, f.token)
	}
}

func TestTheChildIsToldToStop(t *testing.T) {
	for name, end := range map[string]func(*Front){"asked": (*Front).StopChild, "the front ends": (*Front).Close} {
		f := front(t)
		c := join(t, f)
		if err := c.Ready(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-c.Stop():
			t.Fatal("told to stop at once")
		case <-time.After(50 * time.Millisecond):
		}
		end(f)
		select {
		case <-c.Stop():
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the child was not told", name)
		}
	}
}

// A client may close its sending side and still wait for the answer.
func TestAHalfClosedClientStillGetsItsAnswer(t *testing.T) {
	f := front(t)
	c := join(t, f)
	ln, err := c.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		all, _ := io.ReadAll(conn)
		fmt.Fprintf(conn, "read %d", len(all))
	}()
	if err := c.Ready(); err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "hello")
	conn.(*net.TCPConn).CloseWrite()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, _ := bufio.NewReader(conn).ReadString(0)
	if got != "read 5" {
		t.Errorf("got %q", got)
	}
}

func get(t *testing.T, addr string) string {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 20 * time.Second}
	res, err := client.Post("http://"+addr, "text/plain", strings.NewReader("hello"))
	if err != nil {
		return "error: " + err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}
