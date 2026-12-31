package storage

import (
	"sync"
	"time"
)

// The blob index: which blobs have which tags, as Find Blobs by Tags sees it.
//
// Azure's is "eventually consistent", and Microsoft gives its delay as anything
// from "under a second" at a low rate to ten minutes under a heavy one
// (storage-manage-find-blobs, read 2026-12-26). Nimbus answers a find from the
// blobs themselves, so with no delay, unless Handler.IndexDelay is set. Then a
// find sees every account as it was that long ago, and a client that must try
// again until its tags appear can be watched doing so.
//
// Only a find is late. A blob's own tags, a listing with include=tags and an
// x-ms-if-tags condition never are, on Azure either.

type indexed struct {
	container, blob string
	tags            map[string]string // replaced and never changed
}

type indexView struct {
	at       time.Time
	accounts map[*Account][]indexed
}

type blobIndex struct {
	mu    sync.Mutex
	views []indexView // the oldest first
}

// KeepIndex remembers what every account holds now. While a delay is set it is
// called at the start and then every quarter of the delay, which is by how much
// a find may be later than the delay says.
func (h *Handler) KeepIndex() {
	v := indexView{at: h.clock(), accounts: map[*Account][]indexed{}}
	for _, a := range h.store.Accounts() {
		v.accounts[a] = a.tagged("")
	}
	h.index.mu.Lock()
	defer h.index.mu.Unlock()
	h.index.views = append(h.index.views, v)
	for len(h.index.views) > 1 && v.at.Sub(h.index.views[1].at) >= h.IndexDelay {
		h.index.views = h.index.views[1:]
	}
}

// indexed is what a find in an account sees, in the order of container and then
// name. container is "" for all of them.
func (h *Handler) indexed(a *Account, container string) []indexed {
	if h.IndexDelay <= 0 {
		return a.tagged(container)
	}
	now := h.clock()
	h.index.mu.Lock()
	defer h.index.mu.Unlock()
	var all []indexed
	for i, v := range h.index.views {
		if i > 0 && now.Sub(v.at) < h.IndexDelay {
			break
		}
		all = v.accounts[a]
	}
	if container == "" {
		return all
	}
	var out []indexed
	for _, e := range all {
		if e.container == container {
			out = append(out, e)
		}
	}
	return out
}

// tagged is every blob that has a tag. Snapshots, versions and deleted blobs
// are not among them: Microsoft says that their tags "aren't passed to the blob
// index engine".
func (a *Account) tagged(container string) []indexed {
	var out []indexed
	for _, c := range a.Containers() {
		if container != "" && c.Name != container {
			continue
		}
		for _, b := range c.Blobs("") {
			c.mu.RLock()
			tags := b.Tags
			c.mu.RUnlock()
			if len(tags) > 0 {
				out = append(out, indexed{c.Name, b.Name, tags})
			}
		}
	}
	return out
}
