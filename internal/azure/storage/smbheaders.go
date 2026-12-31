package storage

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/smb"
)

// What a file has beside its content, and the headers that Nimbus has nothing
// behind: provisioned hardware, a structured body, the switches of SMB itself.
// Setting one of those is refused by name.
//
// The DEFAULTS pass, because clients spell them out: saying one asks for
// nothing.

// smbDefaults are the values that ask for nothing, header by header.
var smbDefaults = map[string][]string{
	"x-ms-file-property-semantics": {"new"},
	"x-ms-file-copy-set-archive":   {"false"},
	"x-ms-structured-body":         nil,
	"x-ms-enable-smb-directory-lease": {
		"false"},
	"x-ms-enable-snapshot-virtual-directory-access": nil,
	"x-ms-share-provisioned-iops":                   nil,
	"x-ms-share-provisioned-bandwidth-mibps":        nil,
	"x-ms-share-paid-bursting-enabled":              {"false"},
	"x-ms-share-paid-bursting-max-iops":             nil,
	"x-ms-share-paid-bursting-max-bandwidth-mibps":  nil,
}

// refuseSMB answers a request that sets something only a mounted share or
// provisioned hardware would have.
func refuseSMB(w http.ResponseWriter, r *http.Request) bool {
	for name, vals := range r.Header {
		name = strings.ToLower(name)
		allowed, known := smbDefaults[name]
		if !known || len(vals) == 0 {
			continue
		}
		v := strings.ToLower(strings.TrimSpace(vals[0]))
		ok := v == ""
		for _, a := range allowed {
			ok = ok || v == a
		}
		if !ok {
			WriteError(w, 400, "UnsupportedHeader", name+": "+vals[0]+" is not implemented. Nimbus serves Azure "+
				"Files without provisioned hardware and without these switches, so nothing would act on "+
				"it and it is refused rather than stored.")
			return true
		}
	}
	return false
}

// fileTimes is the three times a request may set.
type fileTimes struct{ created, lastWrite, changed time.Time }

// requestTimes reads them. A zero time is one the request leaves to the
// operation: the header is absent, or says now or preserve.
func requestTimes(w http.ResponseWriter, r *http.Request) (t fileTimes, ok bool) {
	for _, f := range []struct {
		header string
		dst    *time.Time
	}{
		{"x-ms-file-creation-time", &t.created},
		{"x-ms-file-last-write-time", &t.lastWrite},
		{"x-ms-file-change-time", &t.changed},
	} {
		v := r.Header.Get(f.header)
		if v == "" || strings.EqualFold(v, "now") || strings.EqualFold(v, "preserve") {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			// azurerm's client writes RFC 1123, where the page says ISO 8601.
			at, err = time.Parse(http.TimeFormat, strings.Replace(v, "UTC", "GMT", 1))
		}
		if err != nil {
			WriteError(w, 400, "InvalidHeaderValue", f.header+" must be a time; got "+strconv.Quote(v)+".")
			return t, false
		}
		*f.dst = at.UTC()
	}
	return t, true
}

func (n *node) setTimes(t fileTimes) {
	for _, f := range []struct{ from, to *time.Time }{
		{&t.created, &n.Created}, {&t.lastWrite, &n.LastWrite}, {&t.changed, &n.Changed},
	} {
		if !f.from.IsZero() {
			*f.to = *f.from
		}
	}
}

// setNodeHeaders writes what every answer about a file or directory carries.
func setNodeHeaders(w http.ResponseWriter, parent, n *node) {
	h := w.Header()
	h.Set("ETag", n.ETag)
	h.Set("Last-Modified", httpTime(n.Modified))
	if n.perm != "" { // of an SMB share
		h.Set("x-ms-file-attributes", attributesOf(n))
		h.Set("x-ms-file-permission-key", n.perm)
	}
	h.Set("x-ms-file-creation-time", fileTime(n.Created))
	h.Set("x-ms-file-last-write-time", fileTime(n.LastWrite))
	h.Set("x-ms-file-change-time", fileTime(n.Changed))
	h.Set("x-ms-file-id", n.fileID())
	if parent != nil {
		h.Set("x-ms-file-parent-id", parent.fileID())
	}
	setUnixHeaders(h, n)
}

func attributesOf(n *node) string {
	var out []string
	for _, a := range fileAttributes {
		if n.Attributes&a.bit != 0 && !(n.dir() && a.bit == smb.AttrArchive) {
			out = append(out, a.name)
		}
	}
	if n.dir() {
		out = append(out, "Directory")
	}
	if len(out) == 0 {
		return "None"
	}
	return strings.Join(out, " | ")
}

func fileTime(t time.Time) string { return t.UTC().Format(snapshotLayout) }
