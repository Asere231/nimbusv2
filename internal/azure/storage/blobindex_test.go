package storage

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const doneQuery = `comp=blobs&where=%22Status%22%3D%27Done%27`

// With an index delay a find goes on giving what was so before, for a new tag,
// a changed one and a deleted blob, and then agrees. A blob's own tags are never
// late. Without one, every find is up to date.
func TestTheIndexCatchesUpAfterItsDelay(t *testing.T) {
	h := findHandler(t)
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	h.IndexDelay = 10 * time.Second
	h.KeepIndex()
	want := func(when, names string) {
		t.Helper()
		got := strings.Join(foundNames(decodeFind(t, find(t, h, doneQuery))), ",")
		if got != names {
			t.Errorf("%s: %q, want %q", when, got, names)
		}
	}
	want("what was there at the start", "docs/b.txt")
	c := h.store.Account("stnimbus").Container("docs")
	c.setTags(c.Blob("a.txt"), map[string]string{"Status": "Done"})
	c.DeleteBlob("b.txt")
	want("at once", "docs/b.txt")
	for range 5 { // the index is kept four times a delay
		now = now.Add(h.IndexDelay / 4)
		h.KeepIndex()
		if now.Second() == 10 {
			want("after the delay the first look was before the change", "docs/b.txt")
		}
	}
	want("later", "docs/a.txt")
	if n := len(h.index.views); n > 6 {
		t.Errorf("%d old views are kept", n)
	}
	// An account made since is not in the index yet, and is no error.
	h.store.CreateAccount("stnew")
	if v := h.indexed(h.store.Account("stnew"), ""); len(v) != 0 {
		t.Errorf("a new account: %v", v)
	}
	// Nor does one get what another of its name held.
	h.store.DeleteAccount("stnimbus")
	if v := h.indexed(h.store.CreateAccount("stnimbus"), ""); len(v) != 0 {
		t.Errorf("an account made again: %v", v)
	}

	h = findHandler(t)
	c = h.store.Account("stnimbus").Container("docs")
	c.setTags(c.Blob("a.txt"), map[string]string{"Status": "Done"})
	want("with no delay", "docs/a.txt,docs/b.txt")
}

// Microsoft: "For accounts with hierarchical namespace enabled, the Find Blobs
// by Tags operation is not supported." Tags can be set there and are not indexed.
func TestAHierarchicalAccountHasNoIndex(t *testing.T) {
	h := findHandler(t)
	h.AccountSettings = func(string) AccountSettings { return AccountSettings{HNS: true} }
	rec := find(t, h, doneQuery)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "FeatureNotYetSupportedForHierarchicalNamespaceAccounts") {
		t.Errorf("= %d %s", rec.Code, rec.Body)
	}
}
