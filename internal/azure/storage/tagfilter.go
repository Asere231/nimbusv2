package storage

import (
	"encoding/base64"
	"encoding/xml"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// Find Blobs by Tags.
//
// Microsoft's REST page (read 2026-12-15) documents ONE URI, the
// account-level `GET https://myaccount.blob.core.windows.net?comp=blobs&
// where=<expression>`, success 200. A CONTAINER-level form exists and the
// page does not mention it at all: measured the same day with az 2.90.0
// and azure-storage-blob 12.31.1, `az storage blob filter -c docs` and
// ContainerClient.find_blobs_by_tags both send
// `GET /docs?restype=container&comp=blobs&where=...`. Real clients are the
// spec, so both are served -- and the container form is simply the
// account form with the container fixed, which is what `@container` does
// in the expression.
//
// The RESPONSE SHAPE is pinned by the SDK's own generated model rather
// than by the page, because the model is the thing that will refuse a
// document: FilterBlobSegment declares ServiceEndpoint as an ATTRIBUTE,
// then Where, Blobs (wrapped, items named Blob) and NextMarker, with
// ServiceEndpoint, Where and Blobs all REQUIRED in its validation;
// FilterBlobItem declares Name and ContainerName (both required) and Tags.
//
// What a find sees, and how late, is in blobindex.go.

// maxFindResults is Microsoft's ceiling: "If the request doesn't specify
// `maxresults` or specifies a value greater than 5,000, the server returns
// up to 5,000 items." So it is both the default and the maximum, and a
// value above it is CLAMPED rather than refused -- the page says the
// server returns up to 5,000, not that it rejects the request.
const maxFindResults = 5000

type filterBlobsResult struct {
	XMLName    xml.Name    `xml:"EnumerationResults"`
	Endpoint   string      `xml:"ServiceEndpoint,attr"`
	Where      string      `xml:"Where"`
	Blobs      filterBlobs `xml:"Blobs"`
	NextMarker string      `xml:"NextMarker"`
}

type filterBlobs struct {
	Blob []filterBlobItem `xml:"Blob"`
}

type filterBlobItem struct {
	Name      string  `xml:"Name"`
	Container string  `xml:"ContainerName"`
	Tags      tagsDoc `xml:"Tags"`
}

// findBlobsByTags answers both routes. container is "" for the
// account-level form and the container's name for the undocumented
// container-level one.
func (h *Handler) findBlobsByTags(w http.ResponseWriter, r *http.Request, a *Account, container string) string {
	q := r.URL.Query()
	if h.settings(a).HNS {
		// "For accounts with hierarchical namespace enabled, the Find Blobs by
		// Tags operation is not supported." The page gives no code; this is the
		// one that people report for tags and snapshots there.
		WriteError(w, 409, "FeatureNotYetSupportedForHierarchicalNamespaceAccounts",
			"Find Blobs by Tags is not supported in an account with a hierarchical namespace.")
		return "find blobs: a hierarchical account"
	}

	// The expression. Microsoft's parameter table calls it `expression`
	// and its own URI template and both real clients spell it `where`.
	raw := q.Get("where")
	if strings.TrimSpace(raw) == "" {
		// InvalidQueryParameterValue is Nimbus's choice of code: the page
		// gives the status (400) for "any request that contains an
		// invalid expression" and names no code anywhere. It is in
		// azure-storage-blob's own StorageErrorCode list, and it is the
		// query-parameter twin of the InvalidHeaderValue that
		// x-ms-if-tags answers for the same fault.
		WriteError(w, 400, "InvalidQueryParameterValue",
			"The where query parameter is required and must be a tag filter expression.")
		return "find blobs: no where"
	}
	pred, err := parseTagPredicate(raw, tagDialectFilter)
	if err != nil {
		WriteError(w, 400, "InvalidQueryParameterValue",
			"The where query parameter is not a valid tag filter expression: "+err.Error())
		return "find blobs: " + err.Error()
	}

	// maxresults. "Setting `maxresults` to a value less than or equal to
	// zero results in error response code 400 (Bad Request)", and a value
	// above the ceiling is clamped.
	limit := maxFindResults
	if s := q.Get("maxresults"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			WriteError(w, 400, "InvalidQueryParameterValue",
				"The maxresults query parameter must be a number; got "+s+".")
			return "find blobs: unreadable maxresults"
		}
		if n <= 0 {
			WriteError(w, 400, "InvalidQueryParameterValue",
				"The maxresults query parameter must be greater than zero; got "+s+".")
			return "find blobs: maxresults out of range"
		}
		if n < limit {
			limit = n
		}
	}

	// The marker. It is "opaque to the client", so it is base64 of the
	// "{container}/{blob}" the next page starts at -- opaque enough that
	// nobody builds one by hand, and readable enough to resume from
	// without a server-side cursor that a restart would lose. An
	// UNREADABLE one is refused rather than read as "start again": a
	// client pages until the marker stops changing, so silently
	// restarting would re-serve a page it already had and never
	// terminate.
	after := ""
	if s := q.Get("marker"); s != "" {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			WriteError(w, 400, "InvalidQueryParameterValue",
				"The marker query parameter is not a continuation token this service issued.")
			return "find blobs: unreadable marker"
		}
		after = string(b)
	}

	out := filterBlobsResult{
		// The same spelling the container and blob listings already use.
		// It is decoration rather than a link -- no client fetches it,
		// the SDK's model merely requires the attribute to be there -- so
		// a third form of one value would be the drift this repo keeps
		// finding, not an improvement.
		Endpoint: "https://" + a.Name + ".blob/",
		Where:    raw,
	}

	if container != "" && a.Container(container) == nil {
		WriteError(w, 404, "ContainerNotFound", "The specified container does not exist.")
		return ""
	}

	// Walked in container order and then blob name order, which is what
	// makes the marker a position rather than a cursor: "everything after
	// this key" is well defined on the next request even though the account
	// has changed in between.
	for _, e := range h.indexed(a, container) {
		key := e.container + "/" + e.blob
		if after != "" && key <= after || !pred.matches(e.tags, e.container) {
			continue
		}
		if len(out.Blobs.Blob) == limit {
			// There is at least one more, so the client gets a token
			// rather than a short page it would mistake for the end.
			out.NextMarker = base64.StdEncoding.EncodeToString([]byte(after))
			break
		}
		after = key
		out.Blobs.Blob = append(out.Blobs.Blob, filterBlobItem{
			Name:      e.blob,
			Container: e.container,
			Tags:      matchedTags(pred, e.tags),
		})
	}
	writeXML(w, 200, out)
	return ""
}

// matchedTags returns the tags the predicate actually compared, which is
// what Microsoft means by "In version 2020-04-08 and later, the blob's
// matching tags are encapsulated within a `Tags` element": a blob with ten
// tags matched on one does not hand back the other nine, which would make
// a filter a way of reading tags the caller may not be permitted to read.
func matchedTags(p *tagPredicate, tags map[string]string) tagsDoc {
	named := map[string]bool{}
	var walk func(tagNode)
	walk = func(n tagNode) {
		switch v := n.(type) {
		case tagAnd:
			walk(v.l)
			walk(v.r)
		case tagOr:
			walk(v.l)
			walk(v.r)
		case tagCompare:
			if !v.container {
				named[v.name] = true
			}
		}
	}
	walk(p.root)
	keys := make([]string, 0, len(named))
	for k := range named {
		if _, ok := tags[k]; ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var doc tagsDoc
	for _, k := range keys {
		doc.TagSet.Tag = append(doc.TagSet.Tag, blobTag{Key: k, Value: tags[k]})
	}
	return doc
}
