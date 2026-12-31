package storage

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Asere231/nimbusv2/internal/nfs"
)

// The files of an NFS share over REST, which Azure has from version 2025-05-05
// (the pages of each operation, read 2026-12-28).
//
// A file has a mode, an owner and a group where an SMB share's has attributes
// and a security descriptor. Whoever has the account's key is root to them,
// whatever the share does with a client's root. There are no leases, no handles
// and no rename, and there are symbolic links and hard links, which no SMB
// share has.

const nfsRESTFrom = "2025-05-05"

// goodNFS checks what every request about a file of an NFS share has to have.
func (c *fileCall) goodNFS(restype string) bool {
	if v := c.r.Header.Get("x-ms-version"); v != "" && v < nfsRESTFrom {
		WriteError(c.w, 400, "FeatureVersionMismatch", "The files of an NFS share are served from version "+nfsRESTFrom+"; got "+v+".")
		return false
	}
	switch c.comp {
	case "lease":
		return c.notOnNFS("leases on a file")
	case "listhandles", "forceclosehandles":
		return c.notOnNFS("handles to list or to close")
	case "rename":
		return c.notOnNFS("rename over REST")
	}
	if c.path == "" && restype == "directory" {
		return true
	}
	parts := strings.Split(c.path, "/")
	why := ""
	if len(c.path) > 4096 || len(parts) > 250 {
		why = pathTooLong
	}
	for _, p := range parts {
		switch {
		case p == "" || p == "." || p == "..":
			why = strconv.Quote(p) + " names no file."
		case len(p) > 255:
			why = "A name may have 255 bytes."
		case strings.ContainsRune(p, 0) || !utf8.ValidString(p):
			why = "A name may not have a NUL, and has to be UTF-8."
		}
	}
	if why != "" {
		WriteError(c.w, 400, "InvalidResourceName", why)
	}
	return why == ""
}

// touch marks a change over REST.
func (c *fileCall) touch(n *node) { c.s.touched(n) }

// regular refuses to read or write what is no plain file.
func (c *fileCall) regular(n *node) bool {
	if n.unix == nil || n.unix.Kind == 0 {
		return true
	}
	WriteError(c.w, 400, "XNfs4FileTypeUnsupportedException",
		"The operation isn't supported on the specified NFS file because of its file type, which is "+n.fileType()+".")
	return false
}

func (n *node) fileType() string {
	switch n.kind() {
	case nfs.Dir:
		return "Directory"
	case nfs.Symlink:
		return "SymLink"
	case nfs.File:
		return "Regular"
	case nfs.Socket:
		return "Socket"
	}
	return "Fifo"
}

func setUnixHeaders(h http.Header, n *node) {
	if n.unix == nil {
		return
	}
	h.Set("x-ms-mode", fmt.Sprintf("%04o", n.unix.Mode))
	h.Set("x-ms-owner", strconv.FormatUint(uint64(n.unix.UID), 10))
	h.Set("x-ms-group", strconv.FormatUint(uint64(n.unix.GID), 10))
	h.Set("x-ms-file-file-type", n.fileType())
	if !n.dir() {
		h.Set("x-ms-link-count", strconv.FormatUint(uint64(n.unix.Links)+1, 10))
	}
}

// unixWanted reads the mode, the owner and the group. An SMB share has none, and
// an NFS one has no attributes and no security descriptors; the values that ask
// for nothing pass.
func (c *fileCall) unixWanted() (want wants, ok bool) {
	h := c.r.Header
	if !c.base.NFS {
		for _, name := range []string{"x-ms-mode", "x-ms-owner", "x-ms-group", "x-ms-file-mode-copy-mode", "x-ms-file-owner-copy-mode"} {
			if h.Get(name) != "" {
				WriteError(c.w, 400, "UnsupportedHeader", name+" is for the files of an NFS share, and this one has SMB.")
				return want, false
			}
		}
		return want, true
	}
	for name, plain := range map[string][]string{"x-ms-file-permission": {"inherit", "preserve"}, "x-ms-file-permission-key": nil,
		"x-ms-file-attributes": {"none", "preserve", "source"}, "x-ms-file-permission-copy-mode": nil} {
		if v := h.Get(name); v != "" && !includes(plain, strings.ToLower(v)) {
			WriteError(c.w, 400, "UnsupportedHeader", name+" is for the files of an SMB share, and this one has NFS: use x-ms-mode, x-ms-owner and x-ms-group.")
			return want, false
		}
	}
	if raw := h.Get("x-ms-mode"); raw != "" {
		m, good := readMode(raw)
		if !good {
			WriteError(c.w, 400, "InvalidHeaderValue", "x-ms-mode is octal, as 0644, or symbolic, as rw-r--r--; got "+strconv.Quote(raw)+".")
			return want, false
		}
		want.mode = &m
	}
	for name, to := range map[string]**uint32{"x-ms-owner": &want.uid, "x-ms-group": &want.gid} {
		if raw := h.Get(name); raw != "" {
			n, err := strconv.ParseUint(raw, 10, 32)
			if err != nil {
				WriteError(c.w, 400, "InvalidHeaderValue", name+" is the number of a user or a group; got "+strconv.Quote(raw)+".")
				return want, false
			}
			id := uint32(n)
			*to = &id
		}
	}
	if t := h.Get("x-ms-file-file-type"); t != "" && !strings.EqualFold(t, "Regular") && !(c.dir && strings.EqualFold(t, "Directory")) {
		WriteError(c.w, 400, "InvalidHeaderValue", "x-ms-file-file-type must be Regular; got "+strconv.Quote(t)+".")
		return want, false
	}
	return want, true
}

// readMode reads 0644, 644, 1777 and rwxr-sr-t.
func readMode(raw string) (uint32, bool) {
	if len(raw) != 9 {
		n, err := strconv.ParseUint(raw, 8, 32)
		return uint32(n), err == nil && len(raw) >= 3 && len(raw) <= 5 && n <= 0o7777
	}
	mode := uint32(0)
	for i := range 9 {
		bit, c := uint32(1)<<(8-i), raw[i]
		special := uint32(0o4000) >> (i / 3)
		letter := byte('s')
		if i == 8 {
			letter = 't'
		}
		switch {
		case c == '-':
		case c == "rwx"[i%3]:
			mode |= bit
		case i%3 == 2 && c == letter:
			mode |= bit | special
		case i%3 == 2 && c == letter-0x20:
			mode |= special
		default:
			return 0, false
		}
	}
	return mode, true
}

// copyUnix checks what a copy says of its mode and owner: from the source, or
// as the headers have them.
func (c *fileCall) copyUnix(want wants) (wants, bool) {
	for _, one := range []struct {
		header string
		given  bool
		needs  string
	}{{"x-ms-file-mode-copy-mode", want.mode != nil, "x-ms-mode"},
		{"x-ms-file-owner-copy-mode", want.uid != nil && want.gid != nil, "x-ms-owner and x-ms-group"}} {
		switch v := strings.ToLower(c.r.Header.Get(one.header)); {
		case v != "" && v != "source" && v != "override":
			WriteError(c.w, 400, "InvalidHeaderValue", one.header+" is source or override; got "+strconv.Quote(v)+".")
			return want, false
		case v == "override" && !one.given:
			WriteError(c.w, 400, "MissingRequiredHeader", one.header+": override needs "+one.needs+".")
			return want, false
		}
	}
	return want, true
}

// fromUnix takes the mode and the owner from the source where that was asked
// for: "Applicable only when the copy source is a file located on a File Share
// with NFS protocol enabled."
func (c *fileCall) fromUnix(want *wants, src *node) bool {
	mode := strings.EqualFold(c.r.Header.Get("x-ms-file-mode-copy-mode"), "source")
	owner := strings.EqualFold(c.r.Header.Get("x-ms-file-owner-copy-mode"), "source")
	if !mode && !owner {
		return true
	}
	if src.unix == nil {
		WriteError(c.w, 400, "InvalidHeaderValue", "The copy source is on no NFS share, so it has no mode and no owner to copy.")
		return false
	}
	if mode {
		want.mode = &src.unix.Mode
	}
	if owner {
		want.uid, want.gid = &src.unix.UID, &src.unix.GID
	}
	return true
}

// ---- links ----

// newName is where a link goes: a name that nothing has, in a directory that is
// there.
func (c *fileCall) newName() (parent *node, ok bool) {
	parent, n := c.s.find(c.path)
	switch {
	case parent == nil:
		c.noParent()
		return nil, false
	case n != nil:
		WriteError(c.w, http.StatusConflict, "ResourceAlreadyExists", "The specified resource already exists.")
		return nil, false
	}
	return parent, true
}

func (c *fileCall) prepareSymlink() (func() func(), bool) {
	raw := c.r.Header.Get("x-ms-link-text")
	text, err := url.PathUnescape(raw)
	if raw == "" || err != nil || len(text) > 4096 || strings.ContainsRune(text, 0) {
		WriteError(c.w, 400, "InvalidHeaderValue", "x-ms-link-text is the path that the link says, percent-encoded, of at most 4,096 bytes.")
		return nil, false
	}
	times, ok := requestTimes(c.w, c.r)
	if !ok || !emptyBody(c.w, c.r) {
		return nil, false
	}
	want, ok := c.unixWanted()
	if !ok {
		return nil, false
	}
	return func() func() {
		parent, ok := c.newName()
		if !ok {
			return nil
		}
		n := c.s.add(parent, leafOf(c.path), false)
		n.unix.Kind, n.unix.Target, n.unix.Mode = nfs.Symlink, text, 0o777
		want.mode = nil // a link has none of its own
		c.secure(n, want)
		n.Metadata = metadataFrom(c.r.Header)
		c.touch(n)
		n.setTimes(times)
		return c.answered(201, parent, n)
	}, true
}

func (c *fileCall) readSymlink() func() {
	_, n := c.s.find(c.path)
	if n == nil {
		return c.notFound()
	}
	if n.kind() != nfs.Symlink {
		WriteError(c.w, 400, "XNfs4FileTypeUnsupportedException",
			"The operation isn't supported on the specified NFS file because of its file type, which is "+n.fileType()+".")
		return nil
	}
	c.w.Header().Set("x-ms-link-text", (&url.URL{Path: n.unix.Target}).EscapedPath())
	c.wrote(200, n.ETag, n.Modified)
	return nil
}

func (c *fileCall) prepareHardlink() (func() func(), bool) {
	raw := c.r.Header.Get("x-ms-file-target-file")
	u, err := url.Parse(raw)
	if raw == "" || len(raw) > 2048 || err != nil {
		WriteError(c.w, 400, "InvalidHeaderValue", "x-ms-file-target-file is the path of a file from the root of the share, or its URL.")
		return nil, false
	}
	path := strings.Trim(u.Path, "/")
	if u.Host != "" {
		account, svc, ok := c.h.sourceHost(u.Host)
		share, rest := splitBlobPath(u.Path)
		if !ok || svc != ServiceFile || !strings.EqualFold(account, c.a.Name) || !strings.EqualFold(share, c.base.Name) {
			WriteError(c.w, 400, "InvalidHeaderValue", "A hard link and its target are in one share.")
			return nil, false
		}
		path = strings.Trim(rest, "/")
	}
	// The new name reads and writes the file, so who makes it has to be let to.
	at := &url.URL{Path: "/" + c.base.Name + "/" + path}
	if ref := c.h.mayRenameFrom(c.r, c.a, at); ref != nil {
		WriteError(c.w, ref.status(), ref.Code, "Linking to "+strconv.Quote(path)+": "+ref.Msg)
		return nil, false
	}
	if !emptyBody(c.w, c.r) {
		return nil, false
	}
	return func() func() {
		parent, ok := c.newName()
		if !ok {
			return nil
		}
		dir, n := c.s.find(path)
		switch {
		case dir == nil && path != "":
			return c.noParent()
		case n == nil:
			return c.notFound()
		case n.dir() || n.unix.Kind != 0:
			WriteError(c.w, 400, "XNfs4FileTypeUnsupportedException", "A hard link is made to a plain file, and "+strconv.Quote(path)+" is none.")
			return nil
		}
		c.s.link(parent, leafOf(c.path), n)
		c.touch(n)
		return c.answered(201, parent, n)
	}, true
}
