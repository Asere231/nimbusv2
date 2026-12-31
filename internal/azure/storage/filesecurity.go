package storage

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Asere231/nimbusv2/internal/smb"
	"github.com/Asere231/nimbusv2/internal/winsec"
)

// The Windows permissions of an SMB share's files.
//
// Every file and directory has a security descriptor: an owner, a group and a
// list of who may do what. It is set and read over REST and by a client that
// mounts the share, such as icacls, and a new file gets what its directory
// hands down. A share keeps each descriptor once, under a key that a client may
// use in its place.
//
// They keep nobody out who has the account's key: that may do everything, on
// Azure as here. They decide for a user of an Active Directory domain, who mounts
// a share with a Kerberos ticket (domain.go).

// rootSecurity is what Microsoft's page lists for the root of a share
// (storage-files-identity-configure-file-level-permissions, read 2026-12-28).
// It names no owner; the system is Nimbus's choice.
var rootSecurity = func() *winsec.Descriptor {
	d, err := winsec.ParseSDDL("O:SYG:SYD:(A;OICI;FA;;;BA)(A;;0x1200a9;;;BU)(A;OICIIO;GRGX;;;BU)" +
		"(A;OICI;0x1301bf;;;AU)(A;OICI;FA;;;SY)(A;;FA;;;SY)(A;OICIIO;GA;;;CO)")
	if err != nil {
		panic(err)
	}
	return d
}()

// headerSecurityMax is how large a descriptor in a header may be, and
// maxPermissions how many a share keeps, which no page says.
const (
	headerSecurityMax = 8 << 10
)

var maxPermissions = 100000 // a test has a smaller one

// keep stores a descriptor and says its key: two numbers, as Azure's are, from
// what it says. The same descriptor has the same key. What a large list hands
// down, or what is put together from two, may be larger than one can be: then
// it is the root's, which reads as something that nobody chose.
func (s *Share) keep(d *winsec.Descriptor) string {
	b := d.Bytes()
	if _, err := winsec.Parse(b); err != nil {
		b = rootSecurity.Bytes()
	}
	sum := sha256.Sum256(b)
	key := strconv.FormatUint(binary.BigEndian.Uint64(sum[:]), 10) + "*" + strconv.FormatUint(binary.BigEndian.Uint64(sum[8:]), 10)
	if s.perms[key] == nil {
		s.perms[key] = b
	}
	return key
}

// security is a node's descriptor. What a share from before they were kept has
// is filled in when it is loaded.
func (s *Share) security(n *node) *winsec.Descriptor {
	if d, err := winsec.Parse(s.perms[n.perm]); err == nil {
		return d
	}
	return rootSecurity
}

// security is what a copied file had where it was; a blob has none.
func (n *node) security() *winsec.Descriptor {
	if n == nil {
		return nil
	}
	return n.secured
}

// takePerms gives a loaded share and its snapshots what was saved, and what has
// none the descriptor it would have been made with.
func (s *Share) takePerms(saved map[string][]byte) {
	s.perms = map[string][]byte{}
	if s.NFS {
		return
	}
	for k, b := range saved {
		if _, err := winsec.Parse(b); err == nil {
			s.perms[k] = b
		}
	}
	for _, one := range append([]*Share{s}, s.snaps...) {
		one.perms = s.perms
		if one.perms[one.root.perm] == nil {
			one.root.perm = one.keep(rootSecurity)
		}
		var below func(n *node)
		below = func(n *node) {
			for _, c := range n.children {
				if one.perms[c.perm] == nil {
					c.perm = one.keep(one.security(n).Below(c.dir(), "", ""))
				}
				below(c)
			}
		}
		below(one.root)
	}
}

// ---- over REST ----

// wants is what a request says of a file's attributes and descriptor. A nil
// part is one that the request leaves to the operation.
type wants struct {
	attributes *uint32
	security   *winsec.Descriptor
	key        string
	// Of an NFS share's file.
	mode, uid, gid *uint32
}

// securityWanted reads them, and answers what cannot be.
func (c *fileCall) securityWanted() (want wants, ok bool) {
	h := c.r.Header
	if want, ok = c.unixWanted(); !ok || c.base.NFS {
		return want, ok
	}
	raw, key := h.Get("x-ms-file-permission"), h.Get("x-ms-file-permission-key")
	if raw != "" && key != "" {
		WriteError(c.w, 400, "InvalidHeaderValue", "Give x-ms-file-permission or x-ms-file-permission-key, not both.")
		return want, false
	}
	if strings.EqualFold(raw, "inherit") || strings.EqualFold(raw, "preserve") {
		raw = ""
	}
	want.key = key
	if raw != "" {
		if len(raw) > headerSecurityMax {
			WriteError(c.w, 400, "InvalidHeaderValue", "x-ms-file-permission takes 8 KiB. Store a larger one with Create Permission, and give its key.")
			return want, false
		}
		var err error
		if want.security, err = readSecurity(raw, h.Get("x-ms-file-permission-format")); err != nil {
			return want, c.badSecurity(err)
		}
	}
	if raw := h.Get("x-ms-file-attributes"); raw != "" && !strings.EqualFold(raw, "preserve") && !strings.EqualFold(raw, "source") {
		bits, err := readAttributes(raw, c.dir)
		if err != nil {
			WriteError(c.w, 400, "InvalidHeaderValue", "x-ms-file-attributes: "+err.Error()+".")
			return want, false
		}
		want.attributes = &bits
	}
	return want, true
}

func (c *fileCall) badSecurity(err error) bool {
	WriteError(c.w, 400, "FileInvalidPermission", "The specified file permission isn't valid: "+err.Error()+".")
	return false
}

func readSecurity(raw, format string) (*winsec.Descriptor, error) {
	var d *winsec.Descriptor
	var err error
	switch strings.ToLower(format) {
	case "", "sddl":
		d, err = winsec.ParseSDDL(raw)
	case "binary":
		b, berr := base64.StdEncoding.DecodeString(raw)
		if berr != nil {
			return nil, errors.New("it is no base64")
		}
		d, err = winsec.Parse(b)
	default:
		return nil, errors.New("the format is sddl or binary")
	}
	if err == nil && !d.Whole() {
		err = errors.New("it needs an owner, a group and a discretionary access control list")
	}
	return d, err
}

// knownKey answers for a key that the share does not have, before anything is
// changed. secure gives a node what the request said.
func (c *fileCall) knownKey(want wants) bool {
	if want.security != nil && c.fullOfPermissions() {
		return false
	}
	if want.key == "" || c.s.perms[want.key] != nil {
		return true
	}
	WriteError(c.w, 400, "FileInvalidPermissionKey", "The specified file permission key doesn't exist in the share.")
	return false
}

func (c *fileCall) fullOfPermissions() bool {
	if len(c.s.perms) < maxPermissions {
		return false
	}
	WriteError(c.w, 400, "InvalidInput", "The share keeps "+strconv.Itoa(maxPermissions)+" permissions, which is all that Nimbus lets it.")
	return true
}

func (c *fileCall) secure(n *node, want wants) {
	switch {
	case c.s.NFS:
		for _, f := range []struct{ from, to *uint32 }{{want.mode, &n.unix.Mode}, {want.uid, &n.unix.UID}, {want.gid, &n.unix.GID}} {
			if f.from != nil {
				*f.to = *f.from
			}
		}
		return
	case want.key != "":
		n.perm = want.key
	case want.security != nil:
		n.perm = c.s.keep(want.security)
	}
	if want.attributes != nil {
		n.Attributes = *want.attributes
	}
}

var fileAttributes = []struct {
	bit  uint32
	name string
}{{smb.AttrReadOnly, "ReadOnly"}, {smb.AttrHidden, "Hidden"}, {smb.AttrSystem, "System"}, {smb.AttrArchive, "Archive"}}

func readAttributes(raw string, dir bool) (bits uint32, err error) {
	for _, one := range strings.Split(raw, "|") {
		one = strings.TrimSpace(one)
		known := strings.EqualFold(one, "None") && one == strings.TrimSpace(raw) || dir && strings.EqualFold(one, "Directory")
		for _, a := range fileAttributes {
			if strings.EqualFold(one, a.name) {
				bits, known = bits|a.bit, true
			}
		}
		if !known {
			return 0, errors.New(strconv.Quote(one) + " is none of ReadOnly, Hidden, System and Archive, which Nimbus keeps, or None by itself")
		}
	}
	return bits, nil
}

// prepareCreatePermission is Create Permission: a descriptor for files to come.
func (c *fileCall) prepareCreatePermission() (func() func(), bool) {
	body, ok := readBody(c.w, c.r, 2*winsec.Max)
	if !ok {
		return nil, false
	}
	var in struct{ Permission, Format string }
	if json.Unmarshal(body, &in) != nil || in.Permission == "" {
		WriteError(c.w, 400, "InvalidInput", `The body must be {"permission": "<security descriptor>"}.`)
		return nil, false
	}
	d, err := readSecurity(in.Permission, in.Format)
	if err != nil {
		return nil, c.badSecurity(err)
	}
	return func() func() {
		if c.fullOfPermissions() {
			return nil
		}
		c.w.Header().Set("x-ms-file-permission-key", c.s.keep(d))
		return func() {
			c.h.store.SaveShares(c.a)
			setCommonHeaders(c.w)
			c.w.WriteHeader(201)
		}
	}, true
}

func (c *fileCall) getPermission() func() {
	key := c.r.Header.Get("x-ms-file-permission-key")
	if key == "" {
		WriteError(c.w, 400, "MissingRequiredHeader", "Get Permission needs x-ms-file-permission-key.")
		return nil
	}
	if !c.knownKey(wants{key: key}) {
		return nil
	}
	format := strings.ToLower(c.r.Header.Get("x-ms-file-permission-format"))
	out := map[string]string{}
	switch format {
	case "", "sddl":
		d, err := winsec.Parse(c.s.perms[key])
		text := ""
		if err == nil {
			text, err = d.SDDL()
		}
		if err != nil {
			WriteError(c.w, 400, "CannotConvertToSddlDueToCustomAce", "Permissions can't be converted to SDDL due to the presence of custom ACE in the ACLs.")
			return nil
		}
		out["permission"], format = text, "sddl"
	case "binary":
		out["permission"] = base64.StdEncoding.EncodeToString(c.s.perms[key])
	default:
		WriteError(c.w, 400, "InvalidHeaderValue", "x-ms-file-permission-format is sddl or binary.")
		return nil
	}
	if c.r.Header.Get("x-ms-version") >= "2024-11-04" {
		out["format"] = format
	}
	b, _ := json.Marshal(out)
	c.w.Header().Set("Content-Type", "application/json")
	setCommonHeaders(c.w)
	c.w.WriteHeader(http.StatusOK)
	_, _ = c.w.Write(b)
	return nil
}

// ---- on a mount ----

func (f *mountedFile) Security() (*winsec.Descriptor, error) {
	if err := f.m.lock(); err != nil {
		return nil, err
	}
	defer f.m.s.mu.Unlock()
	return f.m.s.security(f.n), nil
}

func (f *mountedFile) SetSecurity(d *winsec.Descriptor, parts uint32) error {
	if err := f.m.lock(); err != nil {
		return err
	}
	defer f.m.s.mu.Unlock()
	if len(f.m.s.perms) >= maxPermissions {
		return smb.ErrFull
	}
	now := f.m.s.security(f.n).With(d, parts)
	if _, err := winsec.Parse(now.Bytes()); err != nil {
		return smb.ErrFull
	}
	f.n.perm = f.m.s.keep(now)
	f.n.touch()
	f.m.st.saveSharesSoon(f.m.a)
	return nil
}
