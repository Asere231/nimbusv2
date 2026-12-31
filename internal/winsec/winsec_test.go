package winsec

import (
	"bytes"
	"encoding/hex"
	"testing"
)

const root = "O:SYG:SYD:(A;OICI;FA;;;BA)(A;;0x1200a9;;;BU)(A;OICIIO;GRGX;;;BU)(A;OICI;0x1301bf;;;AU)(A;OICI;FA;;;SY)(A;;FA;;;SY)(A;OICIIO;GA;;;CO)"

func must(t *testing.T, s string) *Descriptor {
	t.Helper()
	d, err := ParseSDDL(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return d
}

func text(t *testing.T, d *Descriptor) string {
	t.Helper()
	s, err := d.SDDL()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBothFormsSayTheSame(t *testing.T) {
	for _, s := range []string{root, "O:BAG:S-1-5-21-1-2-3-513D:PAI(D;;FW;;;WD)(A;ID;FR;;;S-1-12-1-4294967295-0-1-2)",
		"D:", "D:NO_ACCESS_CONTROL", "O:SYG:SYD:S:AI(AU;OICISAFA;FA;;;WD)(ML;;NW;;;LW)", ""} {
		d := must(t, s)
		again, err := Parse(d.Bytes())
		if err != nil {
			t.Fatal(s, err)
		}
		if got := text(t, again); got != s {
			t.Errorf("%s\ncame back as\n%s", s, got)
		}
	}
	// Made by Windows itself, with RawSecurityDescriptor.GetBinaryForm. It puts
	// the parts in another order, which the offsets say.
	made, _ := hex.DecodeString("010004901400000024000000000000003000000001020000000000052000000020020000" +
		"010100000000000512000000020040000200000000031400ff011f000101000000000005120000000100240089001200" +
		"010500000000000515000000010000000200000003000000e9030000")
	d, err := Parse(made)
	if err != nil || text(t, d) != "O:BAG:SYD:P(A;OICI;FA;;;SY)(D;;FR;;;S-1-5-21-1-2-3-1001)" {
		t.Error(err, d)
	}
	if b := must(t, text(t, d)).Bytes(); len(b) != len(made) {
		t.Errorf("%x", b)
	}
}

func TestWhatADirectoryHandsDown(t *testing.T) {
	d := must(t, root)
	if got, want := text(t, d.Below(false, "", "")), "O:SYG:SYD:AI(A;ID;FA;;;BA)(A;ID;0x1200a9;;;BU)(A;ID;0x1301bf;;;AU)(A;ID;FA;;;SY)(A;ID;FA;;;SY)"; got != want {
		t.Errorf("a file:\n%s\n%s", got, want)
	}
	below := d.Below(true, "", "")
	if got, want := text(t, below), "O:SYG:SYD:AI(A;OICIID;FA;;;BA)(A;ID;0x1200a9;;;BU)(A;OICIIOID;GRGX;;;BU)(A;OICIID;0x1301bf;;;AU)(A;OICIID;FA;;;SY)(A;ID;FA;;;SY)(A;OICIIOID;GA;;;CO)"; got != want {
		t.Errorf("a directory:\n%s\n%s", got, want)
	}
	if text(t, below.Below(true, "", "")) != text(t, below) {
		t.Error("a directory in it has another:", text(t, below.Below(true, "", "")))
	}
	for from, want := range map[string]string{
		"O:SYG:SYD:(A;OICINP;FR;;;WD)": "O:SYG:SYD:AI(A;ID;FR;;;WD)",
		"O:SYG:SYD:(A;OI;FR;;;WD)":     "O:SYG:SYD:AI(A;OIIOID;FR;;;WD)",
		"O:SYG:SYD:(A;;FR;;;WD)":       "O:SYG:SYD:AI(A;;FA;;;SY)(A;;FA;;;BA)",
		"O:SYG:SYD:NO_ACCESS_CONTROL":  "O:SYG:SYD:NO_ACCESS_CONTROL",
	} {
		if got := text(t, must(t, from).Below(true, "", "")); got != want {
			t.Errorf("%s hands down\n%s, not\n%s", from, got, want)
		}
	}
}

func TestPartsAreSetAlone(t *testing.T) {
	d, set := must(t, root+"S:(AU;;FA;;;WD)"), must(t, "O:BAG:BAD:PAR(A;;FA;;;BA)S:(ML;;NW;;;HI)")
	for parts, want := range map[uint32]string{
		Owner:         "O:BAG:SY" + root[8:] + "S:(AU;;FA;;;WD)",
		Group:         "O:SYG:BA" + root[8:] + "S:(AU;;FA;;;WD)",
		DACL:          "O:SYG:SYD:PAI(A;;FA;;;BA)S:(AU;;FA;;;WD)",
		SACL:          root + "S:(ML;;NW;;;HI)",
		Label:         root + "S:(AU;;FA;;;WD)(ML;;NW;;;HI)",
		Owner | Group: "O:BAG:BA" + root[8:] + "S:(AU;;FA;;;WD)",
	} {
		if got := text(t, d.With(set, parts)); got != want {
			t.Errorf("%b:\n%s\n%s", parts, got, want)
		}
	}
	only, _ := Parse(d.Part(Owner))
	if text(t, only) != "O:SY" || only.Whole() || !d.Whole() {
		t.Error(text(t, only))
	}
}

func TestWhatIsNoDescriptor(t *testing.T) {
	for _, s := range []string{"x", "O:", "O:DA", "O:SYO:SY", "D:(A;;FA;;;BA", "D:(A;;FA;;BA)", "D:(OA;;FA;;;BA)", "D:(A;XX;FA;;;BA)",
		"D:(A;;ZZ;;;BA)", "D:(A;;FA;;;BA)x(A;;FA;;;BA)", "D:Q(A;;FA;;;BA)", "O:S-1-5-99999999999", "O:S-2-5", "O:SY\x00", ")O:SY"} {
		if d, err := ParseSDDL(s); err == nil {
			t.Errorf("%q is %+v", s, d)
		}
	}
	// A kind that is kept, and has no text.
	b := must(t, "O:SYG:SYD:(A;;FA;;;BA)").Bytes()
	b[bytes.Index(b, []byte{0, 0, 0x18, 0})] = 9
	d, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SDDL(); err != ErrCustomACE || !bytes.Equal(d.Bytes(), b) {
		t.Error(err, hex.EncodeToString(d.Bytes()))
	}
}

func FuzzDescriptor(f *testing.F) {
	f.Add([]byte(root))
	d, _ := ParseSDDL(root)
	f.Add(d.Bytes())
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, read := range []func() (*Descriptor, error){func() (*Descriptor, error) { return Parse(b) }, func() (*Descriptor, error) { return ParseSDDL(string(b)) }} {
			d, err := read()
			if err != nil {
				continue
			}
			again, err := Parse(d.Bytes())
			if err != nil {
				t.Fatalf("what was written is not read: %v", err)
			}
			if !bytes.Equal(again.Bytes(), d.Bytes()) {
				t.Fatal("the second time is another")
			}
			_, _, _ = d.Below(true, "", ""), d.Below(false, "", ""), d.With(again, 31)
			_, _ = d.SDDL()
		}
	})
}
