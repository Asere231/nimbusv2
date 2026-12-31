package winsec

import "testing"

func TestWhoMayDoWhat(t *testing.T) {
	const alice, bob, editors = "S-1-5-21-1-2-3-1103", "S-1-5-21-1-2-3-1105", "S-1-5-21-1-2-3-1104"
	who := func(ids ...string) (out []SID) {
		for _, s := range ids {
			id, err := ParseSID(s)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		return append(out, Domain...)
	}
	for _, c := range []struct {
		name, sddl string
		who        []SID
		want       uint32
	}{
		{"nobody named them", "O:SYG:SYD:(A;;FA;;;" + bob + ")", who(alice), 0},
		{"by their own number", "O:SYG:SYD:(A;;FR;;;" + alice + ")", who(alice), canRead},
		{"by a group", "O:SYG:SYD:(A;;0x1301bf;;;" + editors + ")", who(alice, editors), 0x1301bf},
		{"everybody of the domain", "O:SYG:SYD:(A;;FR;;;AU)", who(alice), canRead},
		{"Administrators is nobody", "O:SYG:SYD:(A;;FA;;;BA)", who(alice), 0},
		{"a denial first", "O:SYG:SYD:(D;;FW;;;" + alice + ")(A;;FA;;;" + editors + ")", who(alice, editors), fullAccess &^ canWrite},
		{"a denial after what allows", "O:SYG:SYD:(A;;FR;;;AU)(D;;FA;;;" + alice + ")", who(alice), canRead},
		{"what is only for below", "O:SYG:SYD:(A;OICIIO;FA;;;" + alice + ")", who(alice), 0},
		{"the owner", "O:" + alice + "G:SYD:(A;;FA;;;SY)", who(alice), ReadList | WriteList},
		{"the owner, held to a line", "O:" + alice + "G:SYD:(A;;0x20000;;;OW)", who(alice), ReadList},
		{"the owner's line is not another's", "O:" + bob + "G:SYD:(A;;FA;;;OW)", who(alice), 0},
		{"general rights", "O:SYG:SYD:(A;;GR;;;" + alice + ")", who(alice), canRead},
		{"an empty list", "O:SYG:SYD:", who(alice), 0},
	} {
		d, err := ParseSDDL(c.sddl)
		if err != nil {
			t.Fatal(c.name, err)
		}
		if got := d.Allows(c.who); got != c.want {
			t.Errorf("%s: %#x, want %#x", c.name, got, c.want)
		}
	}
	// No list at all is no limit; a denial that is not read is one.
	if got := (&Descriptor{}).Allows(who(alice)); got != fullAccess {
		t.Errorf("no list: %#x", got)
	}
	d := &Descriptor{control: ctlDACL, dacl: []ACE{{Type: 0xa, raw: []byte{0x16, 1, 0x12, 0, 1, 2}}, {Mask: fullAccess, SID: aliases["AU"]}}}
	if got := d.Allows(who(alice)); got != fullAccess&^canWrite {
		t.Errorf("a denial with a condition: %#x", got)
	}
}

func TestANewFileBelongsToItsMaker(t *testing.T) {
	d, err := ParseSDDL("O:SYG:SYD:(A;OICIIO;GA;;;CO)(A;OICI;FR;;;AU)")
	if err != nil {
		t.Fatal(err)
	}
	me, _ := ParseSID("S-1-5-21-1-2-3-1103")
	group, _ := ParseSID("S-1-5-21-1-2-3-513")
	got, _ := d.Below(false, me, group).SDDL()
	if want := "O:S-1-5-21-1-2-3-1103G:S-1-5-21-1-2-3-513D:AI(A;ID;FA;;;S-1-5-21-1-2-3-1103)(A;ID;FR;;;AU)"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	if d.Owner != aliases["SY"] {
		t.Error("the directory changed hands")
	}
}
