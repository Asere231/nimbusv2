package core

import (
	"testing"
	"time"
)

// A filter may ask the store, and anything may be written while it does.
//
// List once held its lock while it asked the filter. A filter that looked
// something up took the lock a second time, and where a write had come between
// the two, all three waited for each other for ever: a restart with a Google
// or an Azure instance froze Nimbus. CI met it on 2026-12-30, as a test that
// ran for ten minutes. The write is made inside the filter here, so that it
// comes between the two every time and not by chance.
func TestAFilterMayAskTheStoreWhileSomebodyWrites(t *testing.T) {
	s, err := NewStore(NewBus(10), "")
	if err != nil {
		t.Fatal(err)
	}
	s.Put(&Resource{ID: "a", Type: "T"})
	s.Put(&Resource{ID: "b", Type: "T"})

	got := make(chan []*Resource, 1)
	go func() {
		got <- s.List(func(r *Resource) bool {
			s.Put(&Resource{ID: "made-meanwhile", Type: "T"})
			return s.Wanted(r.ID)
		})
	}()
	select {
	case list := <-got:
		if len(list) != 2 || list[0].ID != "a" || list[1].ID != "b" {
			t.Errorf("got %d resources, want a and b as they were when it was asked", len(list))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("List waits for a write that waits for List")
	}
}
