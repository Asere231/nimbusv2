package storage

import (
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/smb"
)

// A storage account in an Active Directory domain (identity-based access to
// Azure Files, directoryServiceOptions "AD").
//
// The account has an object of its own in the domain, a computer or a user, whose
// password is one of the account's two Kerberos keys. So the domain can make
// tickets for it, and a user of the domain mounts a share with one. Azure never
// speaks to the domain, and neither does Nimbus: the ticket opens with the key.
//
// What a user may do is the smaller of two things: the account's default share
// permission, and the file's own Windows permissions. On Azure a role on one
// share, given to one user, can stand in for the first. That needs users that are
// copied from the domain to Entra, which Nimbus has not.

// Directory is the domain that an account says it is in.
type Directory struct {
	Name        string // corp.example.com
	Account     string // the object's sAMAccountName
	AccountType string // User or Computer; "" is not known
	// Share is defaultSharePermission.
	Share string
}

// ShareRights are what the roles let a user do at the most, as Windows writes it
// (storage-files-identity-assign-share-level-permissions, read 2026-12-29):
// reading; reading, writing and deleting; and changing permissions too.
var ShareRights = map[string]uint32{
	"storagefiledatasmbsharereader":              0x1200a9,
	"storagefiledatasmbsharecontributor":         0x1301bf,
	"storagefiledatasmbshareelevatedcontributor": 0x1f01ff,
}

// salts are what the domain may have mixed into the password when it made a key
// of it. A computer's is not a user's, and a client that says neither which it is
// nor what it is called means the account's own name.
func (d Directory) salts(account string) []string {
	name := strings.TrimSuffix(d.Account, "$")
	if name == "" {
		name = account
	}
	realm := strings.ToUpper(d.Name)
	computer := realm + "host" + strings.ToLower(name) + "." + strings.ToLower(d.Name)
	user := realm + name
	switch strings.ToLower(d.AccountType) {
	case "computer":
		return []string{computer}
	case "user":
		return []string{user}
	}
	return []string{computer, user}
}

func (h *Handler) domain(user string) (smb.Domain, bool) {
	a := h.store.Account(user)
	if a == nil {
		return smb.Domain{}, false
	}
	d := h.settings(a).Directory
	if d.Name == "" {
		return smb.Domain{}, false
	}
	out := smb.Domain{Realm: strings.ToUpper(d.Name), Salts: d.salts(a.Name)}
	for _, k := range h.store.KerberosKeys(a.Name) {
		if k != "" {
			out.Passwords = append(out.Passwords, k)
		}
	}
	return out, true
}

func (h *Handler) shareLimit(user string) uint32 {
	a := h.store.Account(user)
	if a == nil {
		return 0
	}
	return ShareRights[strings.ToLower(h.settings(a).Directory.Share)]
}

// domains says whether any account is in a domain and has a key for it.
func (h *Handler) domains() bool {
	h.store.mu.RLock()
	var list []*Account
	for _, a := range h.store.accounts {
		if _, k := a.keys(); k != [2]string{} {
			list = append(list, a)
		}
	}
	h.store.mu.RUnlock()
	for _, a := range list {
		if h.settings(a).Directory.Name != "" {
			return true
		}
	}
	return false
}

// KerberosKeys are an account's kerb1 and kerb2, "" for one that was never made.
func (s *Store) KerberosKeys(name string) [2]string {
	if a := s.Account(name); a != nil {
		_, kerberos := a.keys()
		return kerberos
	}
	return [2]string{}
}

// KeyTimes are when an account's key1, key2, kerb1 and kerb2 were made.
func (s *Store) KeyTimes(name string) (made [4]time.Time) {
	a := s.Account(name)
	if a == nil {
		return made
	}
	a.keysMu.RLock()
	defer a.keysMu.RUnlock()
	for i, t := range a.KeyTimes {
		if made[i] = t; t.IsZero() {
			made[i] = a.Created
		}
	}
	return made
}

// AccountKeys are an account's two ordinary keys.
func (s *Store) AccountKeys(name string) (keys [2]string, ok bool) {
	a := s.Account(name)
	if a == nil {
		return keys, false
	}
	keys, _ = a.keys()
	return keys, true
}

// RegenerateKerberosKey makes kerb1 (0) or kerb2 (1), which an account has not
// before that.
func (s *Store) RegenerateKerberosKey(name string, which int) {
	s.regenerate(name, func(a *Account) { a.Kerberos[which], a.KeyTimes[2+which] = newKey(), time.Now().UTC() })
}
