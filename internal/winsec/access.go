package winsec

import "slices"

// Who may do what to a file, for a user that a domain has named. The package
// decides nothing for anybody else: whoever has an account's key may do all.

// Rights that Allows looks at by themselves.
const (
	List       = 0x1  // of a directory
	AddFile    = 0x2  // to a directory
	AddDir     = 0x4  // to a directory
	DropBelow  = 0x40 // delete what is in a directory
	ReadAttrs  = 0x80
	Delete     = 0x10000
	ReadList   = 0x20000 // the descriptor
	WriteList  = 0x40000
	Everything = fullAccess
)

// Everyone that a user of a domain is, beside their own groups, on the computer
// that serves the file (storage-files-identity-configure-file-level-permissions,
// read 2026-12-29): Users holds Authenticated Users, and Administrators nobody.
var Domain = []SID{aliases["WD"], aliases["AU"], aliases["NU"], aliases["BU"]}

// With is the SID of a member of a domain.
func (s SID) With(rid uint32) SID {
	if len(s) < 8 || s[1] >= 15 {
		return ""
	}
	b := []byte(s)
	b[1]++
	return SID(le.AppendUint32(b, rid))
}

// ParseSID reads the text of one.
func ParseSID(s string) (SID, error) { return parseSID(s) }

// Allows says what somebody who is all of these may do (MS-DTYP 2.5.3.2). The
// first line that speaks of a right decides it, and the owner may always read
// and change the list unless a line speaks of the owner's rights.
func (d *Descriptor) Allows(who []SID) uint32 {
	if d.control&ctlDACL == 0 || d.dacl == nil {
		return fullAccess
	}
	owner := d.Owner != "" && slices.Contains(who, d.Owner)
	var allowed, denied uint32
	if owner && !slices.ContainsFunc(d.dacl, func(a ACE) bool { return a.SID == aliases["OW"] && a.Flags&flagOnlyBelow == 0 }) {
		allowed = ReadList | WriteList
	}
	for _, a := range d.dacl {
		if a.Flags&flagOnlyBelow != 0 {
			continue
		}
		switch {
		case !known(a.Type):
			// A line of a kind that is not read allows nothing, and one that
			// denies (with a condition, or for an object) denies everybody.
			if (a.Type == 6 || a.Type == 0xa || a.Type == 0xc) && len(a.raw) >= 4 {
				denied |= files(le.Uint32([]byte(a.raw))) &^ allowed
			}
		case !slices.Contains(who, a.SID) && !(owner && a.SID == aliases["OW"]):
		case a.Type == typeAllow:
			allowed |= files(a.Mask) &^ denied
		case a.Type == typeDeny:
			denied |= files(a.Mask) &^ allowed
		}
	}
	return allowed & fullAccess
}
