package krb_test

import (
	"bytes"
	"encoding/hex"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/krb"
	"github.com/Asere231/nimbusv2/internal/krb/krbtest"
	"github.com/Asere231/nimbusv2/internal/winsec"
)

// What Samba 4.22 has made of a password as a domain controller.
func TestAKeyIsWhatADomainMakesOfThePassword(t *testing.T) {
	for _, c := range []struct {
		kind                 int
		password, salt, want string
	}{
		{18, "a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5", "CORP.TESThostst1.corp.test", "b769edfcd1119a250985e8ee212f6af6f1b1c4fe27c1da1af84598c214c63873"},
		{17, "a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5", "CORP.TESThostst1.corp.test", "9bd79c47f70215b957d555a6a4c13ed7"},
	} {
		if got := hex.EncodeToString(krb.KeyFrom(c.kind, c.password, c.salt)); got != c.want {
			t.Errorf("%d %s: %s, want %s", c.kind, c.salt, got, c.want)
		}
	}
	if krb.KeyFrom(23, "p", "s") != nil {
		t.Error("RC4 has a key")
	}
}

func TestWhatIsSealedOpensAndOnlyWhole(t *testing.T) {
	key := bytes.Repeat([]byte{3}, 32)
	for n := range 70 {
		plain := bytes.Repeat([]byte{byte(n)}, n)
		b := krb.Seal(key, 11, plain)
		if len(b) != 16+n+12 {
			t.Fatalf("%d bytes became %d", n, len(b))
		}
		got, err := krb.Open(key, 11, b)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("%d: %x %v", n, got, err)
		}
		b[n/2]++
		if _, err := krb.Open(key, 11, b); err == nil {
			t.Fatal("a changed one opened")
		}
		b[n/2]--
		if _, err := krb.Open(key, 12, b); err == nil {
			t.Fatal("it opened for another use")
		}
	}
}

func ticket(now time.Time) krbtest.Ticket {
	return krbtest.Ticket{Realm: "CORP.TEST", User: "alice", Host: "st1.file.core.nimbus.localhost", Key: bytes.Repeat([]byte{1}, 32),
		Domain: krbtest.SID("S-1-5-21-1-2-3"), RID: 1103, Groups: []uint32{513, 1104}, Now: now}
}

func accept(t *testing.T, tk krbtest.Ticket, key []byte, now time.Time) (*krb.Login, []byte, error) {
	t.Helper()
	token, shared := tk.Request()
	a, err := krb.Read(krb.Request(token))
	if err != nil {
		t.Fatal(err)
	}
	if a.Realm != tk.Realm || strings.Join(a.Service, "/") != "cifs/"+tk.Host || a.Kind != krb.AES256 {
		t.Fatalf("%+v", a)
	}
	l, err := a.Accept(key, now)
	return l, shared, err
}

func TestATicketSaysWhoItIs(t *testing.T) {
	now := time.Now()
	tk := ticket(now)
	tk.Extra = []winsec.SID{krbtest.SID("S-1-5-21-9-9-9-500"), krbtest.SID("S-1-5-32-544")}
	l, shared, err := accept(t, tk, tk.Key, now)
	if err != nil {
		t.Fatal(err)
	}
	var groups []string
	for _, g := range l.Person.Groups {
		groups = append(groups, g.String())
	}
	// The computer's own Administrators are not the domain's to say.
	if got, want := strings.Join(groups, " "), "S-1-5-21-1-2-3-513 S-1-5-21-1-2-3-1104 S-1-5-21-9-9-9-500"; got != want {
		t.Errorf("groups %s, want %s", got, want)
	}
	if l.Person.SID.String() != "S-1-5-21-1-2-3-1103" || l.Person.Group.String() != "S-1-5-21-1-2-3-513" || l.Name != "alice@CORP.TEST" {
		t.Errorf("%s %s %s", l.Name, l.Person.SID, l.Person.Group)
	}
	if !bytes.Equal(l.Key, shared) || l.Reply == nil {
		t.Errorf("key %x, reply %x", l.Key, l.Reply)
	}
	tk.NoSubkey = true
	if l, shared, err = accept(t, tk, tk.Key, now); err != nil || !bytes.Equal(l.Key, shared) {
		t.Error("with no key of the client's own:", err)
	}
}

func TestALoginThatIsNotGoodIsRefused(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		change func(*krbtest.Ticket)
		says   string
	}{
		"somebody else's ticket": {func(k *krbtest.Ticket) { k.Client = "bob" }, "somebody else"},
		"ended":                  {func(k *krbtest.Ticket) { k.Until = now.Add(-time.Second) }, "has ended"},
		"not begun":              {func(k *krbtest.Ticket) { k.From = now.Add(6 * time.Minute) }, "has not begun"},
		"an old clock": {func(k *krbtest.Ticket) {
			k.Now, k.From, k.Until = now.Add(-6*time.Minute), now.Add(-time.Hour), now.Add(time.Hour)
		}, "clock"},
		"no PAC":                {func(k *krbtest.Ticket) { k.NoPAC = true }, "PAC"},
		"a changed PAC":         {func(k *krbtest.Ticket) { k.Forged = true }, "not signed"},
		"a PAC of the client's": {func(k *krbtest.Ticket) { k.PACSigner = bytes.Repeat([]byte{5}, 32) }, "not signed"},
	} {
		tk := ticket(now)
		c.change(&tk)
		if _, _, err := accept(t, tk, tk.Key, now); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	tk := ticket(now)
	if _, _, err := accept(t, tk, bytes.Repeat([]byte{2}, 32), now); !krb.WrongKey(err) {
		t.Error("another key:", err)
	}
}

// Whatever a stranger sends is refused and stops nothing.
func FuzzAccept(f *testing.F) {
	now := time.Now()
	tk := ticket(now)
	token, _ := tk.Request()
	f.Add(token, []byte{})
	f.Fuzz(func(t *testing.T, b, _ []byte) {
		if r := krb.Request(b); r != nil {
			if a, err := krb.Read(r); err == nil {
				_, _ = a.Accept(tk.Key, now)
			}
		}
	})
}

// The inside of a ticket is only ever what a domain wrote, but a domain is not
// Nimbus either.
func FuzzPAC(f *testing.F) {
	key := bytes.Repeat([]byte{1}, 32)
	f.Add(ticket(time.Now()).PAC())
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = krb.ReadPAC(b, key) })
}

// A login that Samba 4.22's own client made with a ticket from its own domain
// controller, for alice (1103), who is in editors (1104).
func TestARealDomainsLogin(t *testing.T) {
	token, err := os.ReadFile("testdata/samba.token")
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(token, []byte{0x60, 0x82, 0x06}) // the first is SPNEGO's own
	at += 1 + bytes.Index(token[at+1:], []byte{0x60, 0x82, 0x06})
	a, err := krb.Read(krb.Request(token[at:]))
	if err != nil {
		t.Fatal(err)
	}
	key := krb.KeyFrom(a.Kind, "a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5", "CORP.TESThostst1.corp.test")
	l, err := a.Accept(key, time.Unix(1798574251, 0))
	if err != nil {
		t.Fatal(err)
	}
	domain := krbtest.SID("S-1-5-21-2463416077-3689386135-2553938975")
	if l.Name != "alice@CORP.TEST" || l.Person.SID != domain.With(1103) || !slices.Contains(l.Person.Groups, domain.With(1104)) || len(l.Key) != 32 || l.Reply == nil {
		t.Errorf("%s %s %v", l.Name, l.Person.SID, l.Person.Groups)
	}
	if _, err := a.Accept(key, time.Unix(1798574251, 0).Add(11*time.Hour)); err == nil {
		t.Error("it is good for ever")
	}
}
