// Package winsec reads and writes Windows security descriptors: who owns a
// file, and the lists of who may do what to it.
//
// One has two forms. The binary one is what SMB carries and what NTFS keeps
// (MS-DTYP 2.4.6), and SDDL is the text of it (MS-DTYP 2.5.1):
//
//	O:SYG:SYD:(A;OICI;FA;;;BA)(A;;FR;;;S-1-5-21-1-2-3-1001)
//
// It is for what stores a descriptor and gives it back, and Allows says what it
// lets somebody do.
package winsec

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Max is the most a descriptor may have, as an ACL's own size field allows.
const Max = 64 << 10

// The parts of a descriptor, as a client names those it asks for or sets.
const (
	Owner = 1 << iota
	Group
	DACL
	SACL
	Label // in the SACL too, but asked for by itself
)

const (
	ctlDACL         = 0x4
	ctlSACL         = 0x10
	ctlDACLReq      = 0x100
	ctlSACLReq      = 0x200
	ctlDACLAuto     = 0x400
	ctlSACLAuto     = 0x800
	ctlDACLKept     = 0x1000 // protected from what the parent hands down
	ctlSACLKept     = 0x2000
	ctlSelfRelative = 0x8000

	flagObject    = 0x1
	flagContainer = 0x2
	flagOneLevel  = 0x4
	flagOnlyBelow = 0x8
	flagInherited = 0x10
	flagInherit   = flagObject | flagContainer | flagOneLevel | flagOnlyBelow

	typeAllow = 0
	typeDeny  = 1
	typeAudit = 2
	typeLabel = 0x11

	fullAccess = 0x1f01ff
	canRead    = 0x120089
	canWrite   = 0x120116
	canRun     = 0x1200a0
)

// SID names somebody. It is the binary form, which compares as itself.
type SID string

// ACE is one line of a list.
type ACE struct {
	Type, Flags byte
	Mask        uint32
	SID         SID
	raw         []byte // of a type that is kept and not read: what follows its header
}

// Descriptor is who owns something, and its two lists.
type Descriptor struct {
	Owner, Group SID // "" for none
	control      uint16
	dacl, sacl   []ACE
	revision     [2]byte // of the two lists, when they are not 2
}

var le = binary.LittleEndian

// ErrCustomACE is a line that SDDL has no words for here.
var ErrCustomACE = errors.New("it has an entry of a kind that Nimbus does not write as SDDL")

// ---- binary ----

func readSID(b []byte) (SID, int, error) {
	if len(b) < 8 || b[0] != 1 || b[1] > 15 || len(b) < 8+4*int(b[1]) {
		return "", 0, errors.New("a security identifier is cut short")
	}
	n := 8 + 4*int(b[1])
	return SID(b[:n]), n, nil
}

// Parse reads the binary form.
func Parse(b []byte) (*Descriptor, error) {
	if len(b) < 20 || len(b) > Max || b[0] != 1 {
		return nil, errors.New("that is no security descriptor")
	}
	d := &Descriptor{control: le.Uint16(b[2:]) | ctlSelfRelative}
	at := func(off int) ([]byte, error) {
		n := le.Uint32(b[off:])
		if n == 0 {
			return nil, nil
		}
		if n < 20 || int64(n) >= int64(len(b)) {
			return nil, errors.New("a part of the security descriptor is outside it")
		}
		return b[n:], nil
	}
	for _, p := range []struct {
		off int
		to  *SID
	}{{4, &d.Owner}, {8, &d.Group}} {
		in, err := at(p.off)
		if err == nil && in != nil {
			*p.to, _, err = readSID(in)
		}
		if err != nil {
			return nil, err
		}
	}
	for i, p := range []struct {
		off int
		bit uint16
		to  *[]ACE
	}{{16, ctlDACL, &d.dacl}, {12, ctlSACL, &d.sacl}} {
		in, err := at(p.off)
		if err != nil {
			return nil, err
		}
		if in == nil || d.control&p.bit == 0 {
			continue
		}
		if *p.to, d.revision[i], err = readACL(in); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func readACL(b []byte) ([]ACE, byte, error) {
	short := errors.New("an access control list is cut short")
	if len(b) < 8 {
		return nil, 0, short
	}
	size, count := int(le.Uint16(b[2:])), int(le.Uint16(b[4:]))
	if size < 8 || size > len(b) {
		return nil, 0, short
	}
	list, in := []ACE{}, b[8:size]
	for range count {
		if len(in) < 4 {
			return nil, 0, short
		}
		n := int(le.Uint16(in[2:]))
		if n < 4 || n > len(in) {
			return nil, 0, short
		}
		a := ACE{Type: in[0], Flags: in[1]}
		if known(a.Type) {
			if n < 8 {
				return nil, 0, short
			}
			a.Mask = le.Uint32(in[4:])
			var err error
			if a.SID, _, err = readSID(in[8:n]); err != nil {
				return nil, 0, err
			}
		} else {
			a.raw = bytes.Clone(in[4:n])
		}
		list, in = append(list, a), in[n:]
	}
	return list, b[0], nil
}

func known(t byte) bool { return t <= typeAudit || t == typeLabel }

// Bytes is the binary form.
func (d *Descriptor) Bytes() []byte { return d.Part(Owner | Group | DACL | SACL) }

// Part is the binary form of the parts asked for.
func (d *Descriptor) Part(parts uint32) []byte {
	b := make([]byte, 20)
	b[0] = 1
	control := uint16(ctlSelfRelative)
	put := func(off int, data []byte) {
		le.PutUint32(b[off:], uint32(len(b)))
		b = append(b, data...)
	}
	if parts&(SACL|Label) != 0 && d.control&ctlSACL != 0 {
		control |= d.control & (ctlSACL | ctlSACLAuto | ctlSACLKept)
		if d.sacl != nil {
			list := d.sacl
			if parts&SACL == 0 {
				list = nil
				for _, a := range d.sacl {
					if a.Type == typeLabel {
						list = append(list, a)
					}
				}
			}
			put(12, writeACL(list, d.revision[1]))
		}
	}
	if parts&DACL != 0 && d.control&ctlDACL != 0 {
		control |= d.control & (ctlDACL | ctlDACLAuto | ctlDACLKept)
		if d.dacl != nil {
			put(16, writeACL(d.dacl, d.revision[0]))
		}
	}
	if parts&Owner != 0 && d.Owner != "" {
		put(4, []byte(d.Owner))
	}
	if parts&Group != 0 && d.Group != "" {
		put(8, []byte(d.Group))
	}
	le.PutUint16(b[2:], control)
	return b
}

func writeACL(list []ACE, revision byte) []byte {
	b := []byte{max(2, revision), 0, 0, 0, 0, 0, 0, 0}
	for _, a := range list {
		body := a.raw
		if known(a.Type) {
			body = append(le.AppendUint32(nil, a.Mask), a.SID...)
		}
		b = append(b, a.Type, a.Flags)
		b = le.AppendUint16(b, uint16(4+len(body)))
		b = append(b, body...)
	}
	le.PutUint16(b[2:], uint16(len(b)))
	le.PutUint16(b[4:], uint16(len(list)))
	return b
}

// With is the descriptor after a client has set some parts of it.
func (d *Descriptor) With(set *Descriptor, parts uint32) *Descriptor {
	out := *d
	if parts&Owner != 0 {
		out.Owner = set.Owner
	}
	if parts&Group != 0 {
		out.Group = set.Group
	}
	if parts&DACL != 0 {
		out.dacl, out.revision[0] = set.dacl, set.revision[0]
		out.take(set, ctlDACL|ctlDACLAuto|ctlDACLKept)
		if set.control&ctlDACLReq != 0 { // the client asks for the mark this way
			out.control |= ctlDACLAuto
		}
	}
	if parts&SACL != 0 {
		out.sacl, out.revision[1] = set.sacl, set.revision[1]
		out.take(set, ctlSACL|ctlSACLAuto|ctlSACLKept)
		if set.control&ctlSACLReq != 0 {
			out.control |= ctlSACLAuto
		}
	} else if parts&Label != 0 {
		list := slices.DeleteFunc(slices.Clone(d.sacl), func(a ACE) bool { return a.Type == typeLabel })
		for _, a := range set.sacl {
			if a.Type == typeLabel {
				list = append(list, a)
			}
		}
		out.sacl = list
		out.control |= ctlSACL
	}
	return &out
}

func (d *Descriptor) take(from *Descriptor, bits uint16) {
	d.control = d.control&^bits | from.control&bits
}

// Whole says whether it has an owner, a group and a list of who may do what,
// which Azure Files asks of one that is given to it.
func (d *Descriptor) Whole() bool {
	return d.Owner != "" && d.Group != "" && d.control&ctlDACL != 0
}

// Below is the descriptor of something new in a directory that has d: what d
// hands down, and whose it is (MS-DTYP 2.5.3.4). With no owner it is d's.
func (d *Descriptor) Below(dir bool, owner, group SID) *Descriptor {
	if owner != "" {
		by := *d
		by.Owner, by.Group = owner, group
		d = &by
	}
	out := &Descriptor{Owner: d.Owner, Group: d.Group, control: ctlSelfRelative | ctlDACL | ctlDACLAuto}
	if d.control&ctlDACL == 0 || d.dacl == nil {
		out.control &^= ctlDACLAuto // everybody may do everything, below as here
		return out
	}
	out.dacl = d.handedDown(d.dacl, dir)
	if len(out.dacl) == 0 { // as a process of the system would leave it
		out.dacl = []ACE{{Mask: fullAccess, SID: aliases["SY"]}, {Mask: fullAccess, SID: aliases["BA"]}}
	}
	if s := d.handedDown(d.sacl, dir); len(s) > 0 {
		out.sacl, out.control = s, out.control|ctlSACL|ctlSACLAuto
	}
	return out
}

func (d *Descriptor) handedDown(list []ACE, dir bool) []ACE {
	out := []ACE{}
	for _, a := range list {
		here := a.Flags&flagObject != 0
		if dir {
			here = a.Flags&flagContainer != 0
		}
		further := byte(0) // what a directory hands on in its turn
		if dir && a.Flags&flagOneLevel == 0 {
			further = a.Flags & (flagObject | flagContainer)
		}
		base := a.Flags&^flagInherit | flagInherited
		if here {
			now := a
			now.Flags = base | further
			if known(a.Type) {
				now.Mask = files(a.Mask)
				switch a.SID {
				case aliases["CO"]:
					now.SID = d.Owner
				case aliases["CG"]:
					now.SID = d.Group
				}
				if (now.Mask != a.Mask || now.SID != a.SID) && further != 0 {
					// It says something else here than it does below.
					now.Flags = base
					out = append(out, now)
					now = a
					now.Flags = base | further | flagOnlyBelow
				}
			}
			out = append(out, now)
		} else if further != 0 {
			a.Flags = base | further | flagOnlyBelow
			out = append(out, a)
		}
	}
	return out
}

// files is what the four general rights mean for a file.
func files(mask uint32) uint32 {
	for _, g := range [][2]uint32{{0x80000000, canRead}, {0x40000000, canWrite}, {0x20000000, canRun}, {0x10000000, fullAccess}} {
		if mask&g[0] != 0 {
			mask = mask&^g[0] | g[1]
		}
	}
	return mask
}

// ---- SIDs ----

func (s SID) String() string {
	if len(s) < 8 {
		return ""
	}
	b := []byte(s)
	authority := uint64(0)
	for _, c := range b[2:8] {
		authority = authority<<8 | uint64(c)
	}
	out := "S-1-" + strconv.FormatUint(authority, 10)
	for i := 8; i+4 <= len(b); i += 4 {
		out += "-" + strconv.FormatUint(uint64(le.Uint32(b[i:])), 10)
	}
	return out
}

func parseSID(s string) (SID, error) {
	parts := strings.Split(s, "-")
	if len(parts) < 3 || len(parts) > 18 || !strings.EqualFold(parts[0], "S") || parts[1] != "1" {
		return "", fmt.Errorf("%q is no security identifier", s)
	}
	authority, err := strconv.ParseUint(parts[2], 0, 48)
	if err != nil {
		return "", fmt.Errorf("%q is no security identifier", s)
	}
	b := []byte{1, byte(len(parts) - 3)}
	for i := 5; i >= 0; i-- {
		b = append(b, byte(authority>>(8*i)))
	}
	for _, p := range parts[3:] {
		n, err := strconv.ParseUint(p, 10, 32)
		if err != nil {
			return "", fmt.Errorf("%q is no security identifier", s)
		}
		b = le.AppendUint32(b, uint32(n))
	}
	return SID(b), nil
}

// aliases are the names SDDL has for those that are the same everywhere. DA,
// DU and the others of a domain mean nothing without one.
var aliases, aliasOf = func() (map[string]SID, map[SID]string) {
	to, back := map[string]SID{}, map[SID]string{}
	for _, l := range strings.Fields(`WD=S-1-1-0 CO=S-1-3-0 CG=S-1-3-1 OW=S-1-3-4 NU=S-1-5-2 IU=S-1-5-4 SU=S-1-5-6
		AN=S-1-5-7 ED=S-1-5-9 PS=S-1-5-10 AU=S-1-5-11 RC=S-1-5-12 SY=S-1-5-18 LS=S-1-5-19 NS=S-1-5-20
		BA=S-1-5-32-544 BU=S-1-5-32-545 BG=S-1-5-32-546 PU=S-1-5-32-547 AO=S-1-5-32-548 SO=S-1-5-32-549
		PO=S-1-5-32-550 BO=S-1-5-32-551 RE=S-1-5-32-552 RU=S-1-5-32-554 RD=S-1-5-32-555 NO=S-1-5-32-556
		MU=S-1-5-32-558 LU=S-1-5-32-559 AC=S-1-15-2-1 LW=S-1-16-4096 ME=S-1-16-8192 HI=S-1-16-12288 SI=S-1-16-16384`) {
		name, sid, _ := strings.Cut(l, "=")
		s, err := parseSID(sid)
		if err != nil {
			panic(err)
		}
		to[name], back[s] = s, name
	}
	return to, back
}()

func (s SID) sddl() string {
	if a := aliasOf[s]; a != "" {
		return a
	}
	return s.String()
}
