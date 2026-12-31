package storage

import (
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Asere231/nimbusv2/internal/krb"
	"github.com/Asere231/nimbusv2/internal/krb/krbtest"
	"github.com/Asere231/nimbusv2/internal/smb"
	"github.com/Asere231/nimbusv2/internal/winsec"
)

const (
	alice   = 1103 // in editors
	bob     = 1105 // in nothing
	editors = 1104
	corp    = "S-1-5-21-1-2-3"
)

// domainLab is a share whose account is in a domain.
type domainLab struct {
	t    *testing.T
	h    *Handler
	a    *Account
	addr string
	mu   sync.Mutex
	set  AccountSettings
}

func (l *domainLab) settings(f func(*AccountSettings)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f(&l.set)
}

func newDomainLab(t *testing.T) *domainLab {
	l := &domainLab{t: t, set: AccountSettings{NoSharedKey: true,
		Directory: Directory{Name: "corp.test", Share: "StorageFileDataSmbShareElevatedContributor"}}}
	l.h = &Handler{store: NewStore(), AccountSettings: func(string) AccountSettings {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.set
	}}
	l.a = l.h.store.CreateAccount("stcorp")
	l.a.PutShare("docs", ShareSettings{Quota: 1})
	l.h.store.RegenerateKerberosKey("stcorp", 0)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := smb.New(l.h.SMB())
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Close)
	l.addr = ln.Addr().String()
	return l
}

func (l *domainLab) ticket(rid uint32) krbtest.Ticket {
	groups := []uint32{513}
	if rid == alice {
		groups = append(groups, editors)
	}
	return krbtest.Ticket{Realm: "CORP.TEST", User: "someone", Host: "stcorp.file.core.nimbus.localhost", Domain: krbtest.SID(corp), RID: rid, Groups: groups,
		Key: krb.KeyFrom(krb.AES256, l.h.store.KerberosKeys("stcorp")[0], "CORP.TESThoststcorp.corp.test")}
}

func (l *domainLab) dial(tk krbtest.Ticket, dialect uint16) (*smb.Client, error) {
	token, key := tk.Request()
	c, err := smb.DialTicket(l.addr, krbtest.SPNEGO(token), key, "docs", dialect)
	if err == nil {
		l.t.Cleanup(c.Close)
	}
	return c, err
}

func (l *domainLab) as(rid uint32) *smb.Client {
	l.t.Helper()
	c, err := l.dial(l.ticket(rid), 0x0311)
	if err != nil {
		l.t.Fatal(err)
	}
	return c
}

// allow gives what is at a path a list of who may do what.
func (l *domainLab) allow(path, dacl string) {
	l.t.Helper()
	d, err := winsec.ParseSDDL("O:SYG:SYD:" + strings.NewReplacer("alice", corp+"-1103", "bob", corp+"-1105", "editors", corp+"-1104").Replace(dacl))
	if err != nil {
		l.t.Fatal(err)
	}
	s := l.a.Share("docs")
	s.mu.Lock()
	defer s.mu.Unlock()
	_, n := s.find(path)
	n.perm = s.keep(d)
}

func (l *domainLab) made(path string, dir bool) {
	s := l.a.Share("docs")
	s.mu.Lock()
	defer s.mu.Unlock()
	parent, _ := s.find(path)
	s.add(parent, leafOf(path), dir)
}

func try(c *smb.Client, path string, how smb.How) error {
	id, err := c.Open(path, how)
	if err == nil {
		err = c.CloseFile(id)
	}
	return err
}

func with(how smb.How, access uint32) smb.How { how.Access = access; return how }

func TestAUserOfADomainMountsWithATicket(t *testing.T) {
	l := newDomainLab(t)
	for _, dialect := range []uint16{0x0300, 0x0302, 0x0311} {
		c, err := l.dial(l.ticket(alice), dialect)
		if err != nil {
			t.Fatalf("%#x: %v", dialect, err)
		}
		id := opened(t, c, "hello.txt", smb.WriteIt)
		want(t, "write", c.Write(id, 0, []byte("hello")), nil)
		if got, err := c.Read(id, 0, 10); string(got) != "hello" || err != nil {
			t.Errorf("%q %v", got, err)
		}
	}
	// The other key too, and a user's object in place of a computer's.
	l.h.store.RegenerateKerberosKey("stcorp", 1)
	second := l.ticket(alice)
	second.Key = krb.KeyFrom(krb.AES128, l.h.store.KerberosKeys("stcorp")[1], "CORP.TESTstcorp")
	if _, err := l.dial(second, 0x0311); err != nil {
		t.Error("with kerb2, as a user, AES-128:", err)
	}
	// The account's own keys are switched off, and do not come back by this.
	if _, err := smb.Dial(l.addr, "stcorp", l.a.Keys[0], "docs", 0x0311); err != smb.StatusLogonFailure {
		t.Error("with the key:", err)
	}

	refused := func(what string, change func(*krbtest.Ticket)) {
		tk := l.ticket(alice)
		change(&tk)
		if _, err := l.dial(tk, 0x0311); err != smb.StatusLogonFailure {
			t.Errorf("%s: %v", what, err)
		}
	}
	refused("another realm", func(k *krbtest.Ticket) { k.Realm = "EVIL.TEST" })
	refused("another account's", func(k *krbtest.Ticket) { k.Host = "nobody.file.core.nimbus.localhost" })
	refused("another key", func(k *krbtest.Ticket) { k.Key = make([]byte, 32) })
	refused("ended", func(k *krbtest.Ticket) { k.Until = time.Now().Add(-time.Minute) })
	refused("no groups in it", func(k *krbtest.Ticket) { k.NoPAC = true })
	l.settings(func(s *AccountSettings) { s.Directory = Directory{} })
	refused("no domain", func(*krbtest.Ticket) {})
}

func TestAFilesPermissionsDecideForAUser(t *testing.T) {
	l := newDomainLab(t)
	l.made("plans", true)
	l.made("plans/a.txt", false)
	l.allow("plans", "(A;OICI;0x1301bf;;;editors)(A;OICI;FR;;;bob)")
	l.allow("plans/a.txt", "(A;;0x1301bf;;;editors)(A;;FR;;;bob)")
	a, b := l.as(alice), l.as(bob)

	want(t, "alice writes", try(a, `plans\a.txt`, smb.WriteIt), nil)
	want(t, "bob reads", try(b, `plans\a.txt`, smb.ReadIt), nil)
	want(t, "bob writes", try(b, `plans\a.txt`, smb.WriteIt), smb.StatusAccessDenied)
	want(t, "bob makes a file", try(b, `plans\b.txt`, smb.NewIt), smb.StatusAccessDenied)
	want(t, "bob makes a directory", try(b, `plans\b`, smb.DirIt), smb.StatusAccessDenied)
	want(t, "bob removes", try(b, `plans\a.txt`, smb.RemoveIt), smb.StatusAccessDenied)
	want(t, "alice makes a file", try(a, `plans\new.txt`, smb.NewIt), nil)
	want(t, "and it is hers", try(a, `plans\new.txt`, with(smb.ReadIt, 0x40000)), nil)
	want(t, "which editors is not", try(a, `plans\a.txt`, with(smb.ReadIt, 0x40000)), smb.StatusAccessDenied)

	// All there is, for one who asks for that, is what they may have.
	most, err := b.Open(`plans\a.txt`, with(smb.ReadIt, 0x02000000))
	want(t, "bob opens for what there is", err, nil)
	want(t, "and writes", b.Write(most, 0, []byte("x")), smb.StatusAccessDenied)
	want(t, "all there is and writing", try(b, `plans\a.txt`, with(smb.ReadIt, 0x02000002)), smb.StatusAccessDenied)

	// A group that is denied, and nobody.
	l.allow("plans/a.txt", "(D;;FR;;;editors)(A;;FA;;;AU)")
	want(t, "alice, whose group is denied", try(a, `plans\a.txt`, smb.ReadIt), smb.StatusAccessDenied)
	want(t, "bob", try(b, `plans\a.txt`, smb.ReadIt), nil)
	l.allow("plans/a.txt", "(A;;FA;;;BA)")
	want(t, "a file of Administrators", try(b, `plans\a.txt`, with(smb.ReadIt, 1)), smb.StatusAccessDenied)

	// Only adding is only at the end.
	l.allow("plans/a.txt", "(A;;0x1200ad;;;bob)")
	id := opened(t, b, `plans\a.txt`, with(smb.ReadIt, 0x120005))
	want(t, "adding", b.Write(id, 0, []byte("log")), nil)
	want(t, "over what is there", b.Write(id, 0, []byte("x")), smb.StatusAccessDenied)
	want(t, "cutting it", b.Resize(id, 0), smb.StatusAccessDenied)
}

func TestMovingNeedsBothEnds(t *testing.T) {
	l := newDomainLab(t)
	for _, d := range []string{"in", "out"} {
		l.made(d, true)
	}
	l.made("in/a", false)
	l.made("out/a", false)
	l.allow("in", "(A;OICI;FA;;;bob)")
	l.allow("in/a", "(A;;FA;;;bob)")
	l.allow("out", "(A;OICI;FR;;;bob)")
	l.allow("out/a", "(A;;FR;;;bob)")
	b := l.as(bob)
	id := opened(t, b, `in\a`, with(smb.ReadIt, 0x110080))
	want(t, "to where bob may not add", b.Rename(id, `out\b`, false), smb.StatusAccessDenied)
	l.allow("out", "(A;OICI;0x1200ab;;;bob)")
	want(t, "over what bob may not delete", b.Rename(id, `out\a`, true), smb.StatusAccessDenied)
	want(t, "to a directory that is not there", b.Rename(id, `none\b`, false), smb.StatusNoPath)
	want(t, "to where bob may add", b.Rename(id, `out\b`, false), nil)
	// Who may delete in a directory may delete what is in it, whatever it says.
	l.allow("out", "(A;;0x1200eb;;;bob)")
	want(t, "removing by the directory's right", try(b, `out\a`, smb.RemoveIt), nil)
}

func TestTheSharePermissionIsTheMost(t *testing.T) {
	l := newDomainLab(t)
	l.made("a", false)
	l.allow("a", "(A;;FA;;;AU)")
	b := l.as(bob)
	for role, may := range map[string][3]error{
		"StorageFileDataSmbShareReader":              {nil, smb.StatusAccessDenied, smb.StatusAccessDenied},
		"StorageFileDataSmbShareContributor":         {nil, nil, smb.StatusAccessDenied},
		"StorageFileDataSmbShareElevatedContributor": {nil, nil, nil},
		"None": {smb.StatusAccessDenied, smb.StatusAccessDenied, smb.StatusAccessDenied},
	} {
		l.settings(func(s *AccountSettings) { s.Directory.Share = role })
		// It decides at once, for one who is already in.
		want(t, role+" reads", try(b, "a", smb.ReadIt), may[0])
		want(t, role+" writes", try(b, "a", smb.WriteIt), may[1])
		want(t, role+" changes permissions", try(b, "a", with(smb.ReadIt, 0x40000)), may[2])
		want(t, role+" makes", try(b, "new-"+role, smb.NewIt), may[1])
	}
	l.settings(func(s *AccountSettings) { s.Directory.Share = "" })
	if _, err := l.dial(l.ticket(alice), 0x0311); err != smb.StatusAccessDenied {
		t.Error("a mount with no permission at all:", err)
	}
}

func TestAUserSetsPermissionsAndGivesNothingAway(t *testing.T) {
	l := newDomainLab(t)
	l.made("a", false)
	l.allow("a", "(A;;FA;;;alice)")
	a := l.as(alice)
	id := opened(t, a, "a", with(smb.ReadIt, 0xe0080))
	set := func(sddl string, parts uint32) error {
		d, err := winsec.ParseSDDL(strings.NewReplacer("alice", corp+"-1103", "bob", corp+"-1105").Replace(sddl))
		if err != nil {
			t.Fatal(err)
		}
		return a.SetSecurity(id, parts, d.Part(parts))
	}
	want(t, "giving it to bob", set("O:bobG:SYD:(A;;FA;;;AU)", winsec.Owner), smb.StatusInvalidOwner)
	want(t, "taking it", set("O:aliceG:SYD:(A;;FA;;;AU)", winsec.Owner), nil)
	want(t, "letting bob in", set("O:aliceG:SYD:(A;;FR;;;bob)", winsec.DACL), nil)
	b := l.as(bob)
	want(t, "bob", try(b, "a", smb.ReadIt), nil)
	want(t, "alice is out by her own hand", try(a, "a", with(smb.ReadIt, 1)), smb.StatusAccessDenied)
	want(t, "and is the owner still", try(a, "a", with(smb.ReadIt, 0x60000)), nil)
}

// What ends a login ends what it had open.
func TestALoginLastsAsLongAsItsKeyAndTicket(t *testing.T) {
	l := newDomainLab(t)
	a := l.as(alice)
	id := opened(t, a, "a", smb.WriteIt)
	want(t, "before", a.Write(id, 0, []byte("x")), nil)
	l.h.store.RegenerateKerberosKey("stcorp", 0)
	want(t, "with a key that was replaced", a.Write(id, 0, []byte("x")), smb.StatusGone)

	short := l.ticket(alice)
	short.Until = time.Now().Add(2 * time.Second) // a ticket's time is in whole seconds
	c, err := l.dial(short, 0x0311)
	if err != nil {
		t.Fatal(err)
	}
	id = opened(t, c, "a", smb.WriteIt)
	time.Sleep(2100 * time.Millisecond)
	want(t, "with a ticket that has ended", c.Write(id, 0, []byte("x")), smb.StatusGone)
}

// Whoever took a login on its way may show it again, and gets nothing by it: only who
// has the key that is in the ticket ends the session that was there before.
func TestALoginThatIsShownAgainEndsNothing(t *testing.T) {
	l := newDomainLab(t)
	a := l.as(alice)
	id := opened(t, a, "a", smb.WriteIt)
	token, key := l.ticket(alice).Request()
	if _, err := smb.DialAgain(l.addr, krbtest.SPNEGO(token), make([]byte, 32), a.Session(), "docs", 0x0311); err == nil {
		t.Error("it mounts without the key")
	}
	want(t, "after that", a.Write(id, 0, []byte("x")), nil)
	b, err := smb.DialAgain(l.addr, krbtest.SPNEGO(token), key, a.Session(), "docs", 0x0311)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if a.Write(id, 0, []byte("x")) == nil {
		t.Error("the session before lives on beside the one in its place")
	}
}

func TestWhoMayDoNothingStopsNobody(t *testing.T) {
	l := newDomainLab(t)
	l.made("a", false)
	l.allow("", "(A;;FR;;;bob)(A;;FA;;;alice)")
	l.allow("a", "(A;;FA;;;alice)")
	a, b := l.as(alice), l.as(bob)
	id := opened(t, b, "a", smb.How{Access: 0x80, Disposition: smb.ReadIt.Disposition})
	want(t, "a lock by who may see its size alone", b.Lock(id, 0, 1<<40, true, false, false), smb.StatusAccessDenied)
	want(t, "writing beside a handle that shares nothing", try(a, "a", smb.WriteIt), nil)
	l.allow("", "(A;;FA;;;alice)")
	want(t, "all there is, which is nothing", try(b, "a", with(smb.ReadIt, 0x02000000)), smb.StatusAccessDenied)
}

func TestAFileIsMadeWithItsPermissionsOrNot(t *testing.T) {
	l := newDomainLab(t)
	l.allow("", "(A;OICI;FA;;;AU)")
	a := l.as(alice)
	how := smb.NewIt
	how.Security = []byte("this is no descriptor, however long it may be")
	want(t, "with what cannot be read", try(a, "a", how), smb.StatusInvalidSecurity)
	want(t, "and it is not there", try(a, "a", smb.ReadIt), smb.StatusNotFound)
	d, err := winsec.ParseSDDL("D:P(A;;FA;;;" + corp + "-1103)")
	if err != nil {
		t.Fatal(err)
	}
	how.Security = d.Part(winsec.DACL)
	want(t, "with a list for alice alone", try(a, "a", how), nil)
	want(t, "bob", try(l.as(bob), "a", with(smb.ReadIt, 1)), smb.StatusAccessDenied)
}

func TestKeysAreKept(t *testing.T) {
	dir := t.TempDir()
	s := NewStore()
	if err := s.Persist(dir); err != nil {
		t.Fatal(err)
	}
	// An hour old: on Windows' clock a key made at once can have the account's own time.
	a := s.CreateAccount("st1")
	a.Created = a.Created.Add(-time.Hour)
	s.RegenerateKey("st1", 1)
	s.RegenerateKerberosKey("st1", 0)
	again := NewStore()
	if err := again.Persist(dir); err != nil {
		t.Fatal(err)
	}
	mine, _ := s.AccountKeys("st1")
	if got, _ := again.AccountKeys("st1"); got != mine {
		t.Error("a new key was forgotten")
	}
	if k := again.KerberosKeys("st1"); k != s.KerberosKeys("st1") || k[0] == "" || k[1] != "" {
		t.Error("kerb1:", k)
	}
	// When each was made is said the same at every read, also after a restart.
	made, created := again.KeyTimes("st1"), again.Account("st1").Created
	if !made[0].Equal(created) || !made[3].Equal(created) || !made[1].After(created) || made[2].Before(made[1]) {
		t.Error("made:", made, "the account:", created)
	}
	if was := s.KeyTimes("st1"); !was[0].Equal(made[0]) || !was[1].Equal(made[1]) || !was[2].Equal(made[2]) {
		t.Error("another time after a restart:", was, made)
	}
}
