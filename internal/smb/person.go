package smb

import (
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/krb"
	"github.com/Asere231/nimbusv2/internal/winsec"
)

// A user of an Active Directory domain, who logs in with a Kerberos ticket.
//
// Two things decide what they may do, and both must allow it, as on Azure: the
// share's own limit, and the permissions of the file. Whoever has the account's
// password instead is asked for neither.

// Domain is the one that knows an account's users.
type Domain struct {
	Realm string // CORP.EXAMPLE.COM
	// Passwords are what the domain may seal a ticket for the account with, and
	// Salts what it may have made a key of one with: the account's own name in
	// the domain is in it.
	Passwords, Salts []string
}

// Person is somebody the domain has named.
type Person struct {
	krb.Person
	Name string
	all  []winsec.SID // and what everybody in a domain is
}

var kerberosOIDs = [][]byte{
	{0x06, 0x09, 0x2a, 0x86, 0x48, 0x82, 0xf7, 0x12, 0x01, 0x02, 0x02}, // Windows' own number for it, by an old mistake
	{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x12, 0x01, 0x02, 0x02},
}

// domainLogin opens a ticket for one of the accounts. The service in it is
// cifs/{account}.file.…, and that the account's password opens it is the proof.
func (s *Server) domainLogin(request []byte) (user, password string, l *krb.Login) {
	a, err := krb.Read(request)
	if err != nil || s.cfg.Domain == nil || len(a.Service) != 2 || !strings.EqualFold(a.Service[0], "cifs") {
		return "", "", nil
	}
	user, _, _ = strings.Cut(strings.ToLower(a.Service[1]), ".")
	d, ok := s.cfg.Domain(user)
	if !ok {
		return "", "", nil
	}
	why := "the ticket is for the domain " + a.Realm + ", and the account's is " + d.Realm
	if strings.EqualFold(a.Realm, d.Realm) {
		why = "no key of the account opens the ticket: the password that the account has in the domain is not kerb1 or kerb2, or the ticket is not AES"
		for _, password := range d.Passwords {
			for _, salt := range d.Salts {
				l, err := a.Accept(krb.KeyFrom(a.Kind, password, salt), time.Now())
				if err == nil {
					return user, password, l
				}
				if !krb.WrongKey(err) {
					why = err.Error()
				}
			}
		}
	}
	log.Printf("nimbus: a login to %s with Kerberos was refused: %s", user, why)
	return "", "", nil
}

// good says whether what a session logged in with is still good for that.
func (s *Server) good(ses *session) bool {
	if ses.who == nil {
		return slices.Contains(s.cfg.Secrets(ses.user), ses.secret)
	}
	d, ok := s.cfg.Domain(ses.user)
	return ok && slices.Contains(d.Passwords, ses.secret) && time.Now().Before(ses.ends)
}

// anything is more than every right: nobody is asked for one.
const anything = ^uint32(0)

// may says what a session may do to a file, by the share and by the file's own
// permissions. The directory it is in has a say too: who may delete what is in
// it, and who lists it sees what a file is like.
func (ses *session) may(t *tree, path string, f File) (uint32, status) {
	if ses.who == nil {
		return anything, statusOK
	}
	d, err := f.Security()
	if err != nil {
		return 0, statusOf(err)
	}
	m := d.Allows(ses.who.all)
	if path != "" {
		above, err := t.share.Open(parentOf(path))
		if err != nil {
			return 0, statusOf(err)
		}
		if d, err = above.Security(); err != nil {
			return 0, statusOf(err)
		}
		has := d.Allows(ses.who.all)
		if has&winsec.DropBelow != 0 {
			m |= winsec.Delete
		}
		if has&winsec.List != 0 {
			m |= winsec.ReadAttrs
		}
	}
	return m & t.limit(), statusOK
}

// mayAdd says whether a session may put something new at a path.
func (ses *session) mayAdd(t *tree, path string, dir bool) status {
	if ses.who == nil {
		return statusOK
	}
	above, err := t.share.Open(parentOf(path))
	if errors.Is(err, ErrNotExist) {
		err = ErrNoParent
	}
	if err != nil {
		return statusOf(err)
	}
	d, err := above.Security()
	if err != nil {
		return statusOf(err)
	}
	need := uint32(winsec.AddFile)
	if dir {
		need = winsec.AddDir
	}
	if d.Allows(ses.who.all)&t.limit()&need == 0 {
		return statusAccessDenied
	}
	return statusOK
}

// mayOwn says whether a session may make a descriptor's owner the owner. A file
// can be taken, and not given to somebody else.
func (ses *session) mayOwn(d *winsec.Descriptor) bool {
	return ses.who == nil || d.Owner == ses.who.SID
}

func parentOf(path string) string { return path[:max(strings.LastIndexByte(path, '/'), 0)] }
