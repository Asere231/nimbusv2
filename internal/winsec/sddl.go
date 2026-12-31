package winsec

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// word is two or so letters of SDDL and the bits they stand for.
type word struct {
	name string
	bits uint32
}

var (
	aceTypes = []word{{"A", typeAllow}, {"D", typeDeny}, {"AU", typeAudit}, {"ML", typeLabel}}
	aceFlags = []word{{"OI", 1}, {"CI", 2}, {"NP", 4}, {"IO", 8}, {"ID", 0x10}, {"SA", 0x40}, {"FA", 0x80}}
	rights   = []word{{"GA", 0x10000000}, {"GR", 0x80000000}, {"GW", 0x40000000}, {"GX", 0x20000000},
		{"RC", 0x20000}, {"SD", 0x10000}, {"WD", 0x40000}, {"WO", 0x80000},
		{"CC", 0x1}, {"DC", 0x2}, {"LC", 0x4}, {"SW", 0x8}, {"RP", 0x10}, {"WP", 0x20}, {"DT", 0x40}, {"LO", 0x80}, {"CR", 0x100},
		{"FA", fullAccess}, {"FR", canRead}, {"FW", canWrite}, {"FX", canRun}}
	labels = []word{{"NW", 1}, {"NR", 2}, {"NX", 4}}
)

func words(s string, known []word) (uint32, error) {
	var out uint32
	for s != "" {
		found := false
		for _, w := range known {
			if len(s) >= 2 && strings.EqualFold(s[:2], w.name) {
				out, s, found = out|w.bits, s[2:], true
				break
			}
		}
		if !found {
			return 0, fmt.Errorf("%q is not known", s)
		}
	}
	return out, nil
}

// ParseSDDL reads the text form.
func ParseSDDL(s string) (*Descriptor, error) {
	if len(s) > Max || strings.ContainsRune(s, 0) {
		return nil, errors.New("it is too long, or no text")
	}
	d := &Descriptor{control: ctlSelfRelative}
	seen := map[byte]bool{}
	s = strings.TrimSpace(s)
	for s != "" {
		if len(s) < 2 || s[1] != ':' || !strings.ContainsRune("OGDSogds", rune(s[0])) {
			return nil, fmt.Errorf("%q does not begin with O:, G:, D: or S:", cut(s))
		}
		part := s[0] &^ 0x20
		if seen[part] {
			return nil, fmt.Errorf("%c: is there twice", part)
		}
		seen[part] = true
		s = s[2:]
		// It ends where the next begins: two characters, the second a colon,
		// outside the brackets of an entry.
		end, depth := len(s), 0
		for i := range len(s) {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
			case ':':
				if depth == 0 && i > 0 && end == len(s) {
					end = i - 1
				}
			}
		}
		body := s[:end]
		s = s[end:]
		var err error
		switch part {
		case 'O':
			d.Owner, err = sddlSID(body)
		case 'G':
			d.Group, err = sddlSID(body)
		case 'D':
			d.dacl, err = d.sddlACL(body, [4]uint16{ctlDACL, ctlDACLKept, ctlDACLReq, ctlDACLAuto})
		case 'S':
			d.sacl, err = d.sddlACL(body, [4]uint16{ctlSACL, ctlSACLKept, ctlSACLReq, ctlSACLAuto})
		}
		if err != nil {
			return nil, err
		}
	}
	if len(d.Bytes()) > Max || len(writeACL(d.dacl, 2)) > Max-1 || len(writeACL(d.sacl, 2)) > Max-1 {
		return nil, errors.New("it is too large")
	}
	return d, nil
}

func cut(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

func sddlSID(s string) (SID, error) {
	s = strings.TrimSpace(s)
	if sid, ok := aliases[strings.ToUpper(s)]; ok {
		return sid, nil
	}
	if len(s) == 2 {
		return "", fmt.Errorf("%q names somebody of a domain, or nobody", s)
	}
	return parseSID(s)
}

func (d *Descriptor) sddlACL(s string, bits [4]uint16) ([]ACE, error) {
	d.control |= bits[0]
	head, rest, some := strings.Cut(s, "(")
	head = strings.ToUpper(strings.TrimSpace(head))
	if head == "NO_ACCESS_CONTROL" && !some {
		return nil, nil // no list, which lets everybody do everything
	}
	for head != "" {
		switch {
		case strings.HasPrefix(head, "AR"):
			d.control |= bits[2]
			head = head[2:]
		case strings.HasPrefix(head, "AI"):
			d.control |= bits[3]
			head = head[2:]
		case head[0] == 'P':
			d.control |= bits[1]
			head = head[1:]
		default:
			return nil, fmt.Errorf("%q is no flag of a list", cut(head))
		}
	}
	list := []ACE{}
	for some {
		one, after, ok := strings.Cut(rest, ")")
		if !ok {
			return nil, errors.New("an entry has no closing bracket")
		}
		a, err := sddlACE(one)
		if err != nil {
			return nil, fmt.Errorf("the entry (%s): %w", cut(one), err)
		}
		list = append(list, a)
		after = strings.TrimSpace(after)
		if some = after != ""; some {
			if after[0] != '(' {
				return nil, fmt.Errorf("%q is between two entries", cut(after))
			}
			rest = after[1:]
		}
	}
	return list, nil
}

func sddlACE(s string) (a ACE, err error) {
	f := strings.Split(s, ";")
	for i := range f {
		f[i] = strings.TrimSpace(f[i])
	}
	if len(f) != 6 {
		return a, errors.New("it needs six fields")
	}
	kind := -1
	for _, t := range aceTypes {
		if strings.EqualFold(f[0], t.name) {
			kind = int(t.bits)
		}
	}
	if kind < 0 || f[3] != "" || f[4] != "" {
		return a, errors.New("Nimbus knows the kinds A, D, AU and ML, which name no object")
	}
	flags, err := words(f[1], aceFlags)
	if err != nil {
		return a, err
	}
	names := rights
	if kind == typeLabel {
		names = labels
	}
	a.Type, a.Flags = byte(kind), byte(flags)
	if n, nerr := strconv.ParseUint(f[2], 0, 32); nerr == nil {
		a.Mask = uint32(n)
	} else if a.Mask, err = words(f[2], names); err != nil {
		return a, err
	}
	a.SID, err = sddlSID(f[5])
	return a, err
}

// SDDL is the text form.
func (d *Descriptor) SDDL() (string, error) {
	out := ""
	if d.Owner != "" {
		out += "O:" + d.Owner.sddl()
	}
	if d.Group != "" {
		out += "G:" + d.Group.sddl()
	}
	for _, l := range []struct {
		name string
		list []ACE
		bits [4]uint16
	}{{"D:", d.dacl, [4]uint16{ctlDACL, ctlDACLKept, ctlDACLReq, ctlDACLAuto}},
		{"S:", d.sacl, [4]uint16{ctlSACL, ctlSACLKept, ctlSACLReq, ctlSACLAuto}}} {
		if d.control&l.bits[0] == 0 {
			continue
		}
		out += l.name
		if l.list == nil {
			out += "NO_ACCESS_CONTROL"
			continue
		}
		for i, w := range []string{"P", "AR", "AI"} {
			if d.control&l.bits[i+1] != 0 {
				out += w
			}
		}
		for _, a := range l.list {
			if !known(a.Type) {
				return "", ErrCustomACE
			}
			out += "(" + a.sddl() + ")"
		}
	}
	return out, nil
}

func (a ACE) sddl() string {
	kind, flags := "", ""
	for _, t := range aceTypes {
		if byte(t.bits) == a.Type {
			kind = t.name
		}
	}
	for _, f := range aceFlags {
		if a.Flags&byte(f.bits) != 0 {
			flags += f.name
		}
	}
	return kind + ";" + flags + ";" + a.may() + ";;;" + a.SID.sddl()
}

// may writes a mask in words where a word or some say all of it, and in
// numbers otherwise, as Windows does.
func (a ACE) may() string {
	list := rights
	if a.Type == typeLabel {
		list = labels
	}
	for _, w := range list {
		if w.bits == a.Mask {
			return w.name
		}
	}
	left, out := a.Mask, ""
	for _, w := range list[:min(4, len(list))] {
		if left&w.bits != 0 {
			left, out = left&^w.bits, out+w.name
		}
	}
	if left != 0 || out == "" {
		return "0x" + strconv.FormatUint(uint64(a.Mask), 16)
	}
	return out
}
