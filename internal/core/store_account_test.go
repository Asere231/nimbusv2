package core

import (
	"encoding/json"
	"testing"
)

func TestAViewHasOneAccountsResources(t *testing.T) {
	dir := t.TempDir()
	all, err := NewStore(NewBus(10), dir)
	if err != nil {
		t.Fatal(err)
	}
	first, second := all.Of(""), all.Of("2")
	put := func(s *Store, id, parent string) {
		s.Put(&Resource{Cloud: "aws", ID: id, Type: "t", ParentID: parent, Body: json.RawMessage(`{"n":0}`)})
	}
	put(all, "before", "") // as everything was before there were accounts
	put(first, "a", "")
	put(second, "b", "")
	put(second, "b2", "b")

	for _, v := range []struct {
		name string
		s    *Store
		has  []string
		not  []string
	}{{"first", first, []string{"before", "a"}, []string{"b", "b2"}}, {"second", second, []string{"b", "b2"}, []string{"before", "a"}},
		{"all", all, []string{"before", "a", "b", "b2"}, nil}} {
		if n := len(v.s.List(nil)); n != len(v.has) {
			t.Errorf("%s lists %d, want %d", v.name, n, len(v.has))
		}
		owned := v.s.OwnedNow("aws")
		for _, id := range v.has {
			if !v.s.Exists(id) || !v.s.Wanted(id) || !v.s.OwnedBy("aws")(id) || !owned(id) {
				t.Errorf("%s does not have %s", v.name, id)
			}
		}
		change := func(body map[string]any) error { body["n"] = 1; return nil }
		for _, id := range v.not {
			if v.s.Exists(id) || v.s.Wanted(id) || owned(id) || v.s.Update(id, change) == nil {
				t.Errorf("%s has %s", v.name, id)
			}
			if _, err := v.s.Delete(id); err == nil {
				t.Errorf("%s deleted %s", v.name, id)
			}
		}
	}
	// Changed through the view of everything, a resource stays whose it was.
	put(all, "b", "")
	if !second.Exists("b") || first.Exists("b") {
		t.Error("b changed hands")
	}
	again, err := NewStore(NewBus(10), dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.Of("2").List(nil) == nil || len(again.Of("2").List(nil)) != 2 || len(again.Of("").List(nil)) != 2 {
		t.Error("a restart lost whose is whose")
	}
	if gone, _ := second.Delete("b"); len(gone) != 2 {
		t.Errorf("%d went with b", len(gone))
	}
	all.Reset()
	if n := len(all.List(nil)); n != 0 {
		t.Errorf("a reset left %d", n)
	}
}
