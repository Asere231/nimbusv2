package smb

import (
	"github.com/Asere231/nimbusv2/internal/winsec"
	"math"
	"strings"
	"time"
)

// What is known of files, directories and the share, and setting it.

// answer is a reply that is a buffer, cut to what the client has room for. A
// fixed structure that does not fit is refused; only a name may be cut.
func bufferReply(data []byte, room uint32, least int) ([]byte, status) {
	st := statusOK
	if len(data) > int(room) {
		if int(room) < least {
			return nil, statusInfoLengthMismatch
		}
		data, st = data[:room], statusBufferOverflow
	}
	out := make([]byte, 8, 8+len(data))
	le.PutUint16(out, 9)
	le.PutUint16(out[2:], headerLen+8)
	le.PutUint32(out[4:], uint32(len(data)))
	return append(out, data...), st
}

func (c *conn) queryDirectory(q *request, o *open) ([]byte, status) {
	b := q.body
	raw, ok := part(q.msg, int(le.Uint16(b[24:])), int(le.Uint16(b[26:])))
	room := int(le.Uint32(b[28:]))
	switch {
	case !ok || room > maxIO:
		return nil, statusInvalidParameter
	case !o.dir:
		return nil, statusInvalidParameter
	case o.access&accessRead == 0:
		return nil, statusAccessDenied
	}
	const restart, single = 0x11, 2
	if o.entries == nil || b[3]&restart != 0 {
		self, err := o.file.Info()
		if err != nil {
			return nil, statusOf(err)
		}
		list, err := o.file.Entries()
		if err != nil {
			return nil, statusOf(err)
		}
		dot, dots := self, self
		dot.Name, dots.Name = ".", ".."
		o.entries, o.at, o.begun = append([]Info{dot, dots}, list...), 0, false
		if p := fromUTF16(raw); p != "" || o.pattern == "" {
			o.pattern = p
		}
		if o.pattern == "" {
			o.pattern = "*"
		}
	}
	var out []byte
	last := -1
	for ; o.at < len(o.entries); o.at++ {
		in := o.entries[o.at]
		if !matches(o.pattern, in.Name) {
			continue
		}
		e, ok := dirEntry(b[2], in)
		if !ok {
			return nil, statusInvalidInfoClass
		}
		from := (len(out) + 7) &^ 7
		if from+len(e) > room {
			if last < 0 {
				return nil, statusInfoLengthMismatch
			}
			break
		}
		out = pad8(out)
		if last >= 0 {
			le.PutUint32(out[last:], uint32(from-last))
		}
		out, last = append(out, e...), from
		if b[3]&single != 0 {
			o.at++
			break
		}
	}
	if last < 0 {
		if !o.begun {
			o.begun = true
			return nil, statusNoSuchFile
		}
		return nil, statusNoMoreFiles
	}
	o.begun = true
	return bufferReply(out, uint32(room), 0)
}

// matches is a DOS pattern: * and ?, and the three characters that Windows
// sends for their older meanings.
func matches(pattern, name string) bool {
	if pattern == "*" || pattern == "*.*" {
		return true
	}
	p, n := []rune(strings.ToUpper(pattern)), []rune(strings.ToUpper(name))
	star, mark := -1, 0
	i, j := 0, 0
	for j < len(n) {
		switch {
		case i < len(p) && (p[i] == '*' || p[i] == '<'):
			star, mark = i, j
			i++
		case i < len(p) && (p[i] == n[j] || p[i] == '?' || p[i] == '>' || p[i] == '"' && n[j] == '.'):
			i, j = i+1, j+1
		case star >= 0:
			mark++
			i, j = star+1, mark
		default:
			return false
		}
	}
	for i < len(p) && strings.ContainsRune(`*<>"`, p[i]) {
		i++
	}
	return i == len(p)
}

func dirEntry(class byte, in Info) ([]byte, bool) {
	name := toUTF16(in.Name)
	size := map[byte]int{1: 64, 2: 68, 3: 94, 12: 12, 37: 104, 38: 80}[class]
	if size == 0 {
		return nil, false
	}
	b := make([]byte, size, size+len(name))
	if class == 12 {
		le.PutUint32(b[8:], uint32(len(name)))
		return append(b, name...), true
	}
	putTimes(b[8:], in)
	le.PutUint64(b[40:], uint64(in.Size))
	le.PutUint64(b[48:], uint64(allocated(in)))
	le.PutUint32(b[56:], attributes(in))
	le.PutUint32(b[60:], uint32(len(name)))
	switch class {
	case 37:
		le.PutUint64(b[96:], in.ID)
	case 38:
		le.PutUint64(b[72:], in.ID)
	}
	return append(b, name...), true
}

const (
	infoFile = iota + 1
	infoShare
	infoSecurity
	infoQuota
)

func (c *conn) queryInfo(q *request, o *open) ([]byte, status) {
	b := q.body
	class, room := b[3], le.Uint32(b[4:])
	if room > maxIO {
		return nil, statusInvalidParameter
	}
	switch b[2] {
	case infoFile:
		in, err := o.file.Info()
		if err != nil {
			return nil, statusOf(err)
		}
		if q.ses.who != nil && o.access&winsec.ReadAttrs == 0 && (class == 4 || class == 18 || class == 34 || class == 35) {
			return nil, statusAccessDenied
		}
		return c.fileInfo(o, in, class, room)
	case infoShare:
		return shareInfo(q.tree, class, room)
	case infoSecurity:
		return c.querySecurity(o, le.Uint32(b[16:]), room)
	}
	return nil, statusNotSupported
}

func (c *conn) fileInfo(o *open, in Info, class byte, room uint32) ([]byte, status) {
	basic := make([]byte, 40)
	putTimes(basic, in)
	le.PutUint32(basic[32:], attributes(in))
	standard := make([]byte, 24)
	le.PutUint64(standard, uint64(allocated(in)))
	le.PutUint64(standard[8:], uint64(in.Size))
	le.PutUint32(standard[16:], 1)
	c.s.mu.Lock()
	if o.state.doomed {
		standard[20] = 1
	}
	c.s.mu.Unlock()
	if in.Dir {
		standard[21] = 1
	}
	u32 := func(v uint32) []byte { return le.AppendUint32(nil, v) }
	name := toUTF16(`\` + strings.ReplaceAll(in.Path, "/", `\`))
	named := append(u32(uint32(len(name))), name...)
	var out []byte
	switch class {
	case 4:
		out = basic
	case 5:
		out = standard
	case 6:
		out = le.AppendUint64(nil, in.ID)
	case 7: // no extended attributes
		out = u32(0)
	case 8:
		out = u32(o.access)
	case 14:
		out = make([]byte, 8)
	case 16, 17:
		out = u32(0)
	case 18:
		out = append(append(basic, standard...), le.AppendUint64(nil, in.ID)...)
		out = append(out, u32(0)...)
		out = append(out, u32(o.access)...)
		out = append(out, make([]byte, 16)...)
		return bufferReply(append(out, named...), room, len(out)+4)
	case 22: // one stream, the content
		if in.Dir {
			return bufferReply(nil, room, 0)
		}
		stream := toUTF16("::$DATA")
		out = make([]byte, 24, 24+len(stream))
		le.PutUint32(out[4:], uint32(len(stream)))
		le.PutUint64(out[8:], uint64(in.Size))
		le.PutUint64(out[16:], uint64(allocated(in)))
		out = append(out, stream...)
	case 34:
		out = make([]byte, 56)
		putFacts(out, in)
	case 35:
		out = append(u32(attributes(in)), 0, 0, 0, 0)
	case 48:
		return bufferReply(named, room, 4)
	case 15:
		return nil, statusNoEAs
	case 21:
		return nil, statusNameNotFound // no 8.3 name
	default:
		return nil, statusNotSupported
	}
	return bufferReply(out, room, len(out))
}

const unit = 4096

func shareInfo(t *tree, class byte, room uint32) ([]byte, status) {
	total, free := t.share.Space()
	var out []byte
	switch class {
	case 1:
		label := toUTF16(t.name)
		out = make([]byte, 18, 18+len(label))
		le.PutUint32(out[8:], serial(t.name))
		le.PutUint32(out[12:], uint32(len(label)))
		return bufferReply(append(out, label...), room, 18)
	case 3, 7:
		out = le.AppendUint64(nil, uint64(total/unit))
		out = le.AppendUint64(out, uint64(free/unit))
		if class == 7 {
			out = le.AppendUint64(out, uint64(free/unit))
		}
		out = le.AppendUint32(out, 1)
		out = le.AppendUint32(out, unit)
	case 4: // a disk that is elsewhere
		out = le.AppendUint32(le.AppendUint32(nil, 7), 0x10)
	case 5: // keeps a name's case, takes any letter, and keeps permissions
		name := toUTF16("NTFS")
		out = le.AppendUint32(nil, 0x2|0x4|0x8|0x40)
		out = le.AppendUint32(out, 255)
		out = le.AppendUint32(out, uint32(len(name)))
		return bufferReply(append(out, name...), room, 12)
	case 11:
		for _, v := range []uint32{512, unit, unit, unit, 0, 0, 0} {
			out = le.AppendUint32(out, v)
		}
	default:
		return nil, statusNotSupported
	}
	return bufferReply(out, room, len(out))
}

func serial(name string) uint32 {
	h := md4([]byte(strings.ToLower(name)))
	return le.Uint32(h[:])
}

// The rights a handle needs for each part of a security descriptor.
const (
	rightRead     = 0x20000
	rightDACL     = 0x40000
	rightOwner    = 0x80000
	rightSACL     = 0x1000000
	labelAndNames = winsec.Owner | winsec.Group | winsec.DACL | winsec.Label
)

func (c *conn) querySecurity(o *open, parts, room uint32) ([]byte, status) {
	if parts&labelAndNames != 0 && o.access&rightRead == 0 || parts&winsec.SACL != 0 && o.access&rightSACL == 0 {
		return nil, statusAccessDenied
	}
	d, err := o.file.Security()
	if err != nil {
		return nil, statusOf(err)
	}
	b := d.Part(parts)
	if len(b) > int(room) {
		// The client asks first how much room it needs (MS-SMB2 2.2.2): the
		// answer is a number, in 3.1.1 inside an error context.
		need := le.AppendUint32(nil, uint32(len(b)))
		out := []byte{9, 0, 0, 0, 4, 0, 0, 0}
		if c.dialect == dialect311 {
			out = []byte{9, 0, 1, 0, 12, 0, 0, 0, 4, 0, 0, 0, 0, 0, 0, 0}
		}
		return append(out, need...), statusBufferTooSmall
	}
	return bufferReply(b, room, len(b))
}

func setSecurity(ses *session, o *open, parts uint32, b []byte) status {
	for _, p := range [][2]uint32{{winsec.DACL, rightDACL}, {winsec.Owner | winsec.Group | winsec.Label, rightOwner}, {winsec.SACL, rightSACL}} {
		if parts&p[0] != 0 && o.access&p[1] == 0 {
			return statusAccessDenied
		}
	}
	d, err := winsec.Parse(b)
	if err != nil {
		return statusInvalidSecurity
	}
	if parts&winsec.Owner != 0 && !ses.mayOwn(d) {
		return statusInvalidOwner
	}
	if err := o.file.SetSecurity(d, parts&(labelAndNames|winsec.SACL)); err != nil {
		return statusOf(err)
	}
	return statusOK
}

// ---- setting ----

func (c *conn) setInfo(q *request, o *open) ([]byte, status) {
	b := q.body
	in, ok := part(q.msg, int(le.Uint16(b[8:])), int(le.Uint32(b[4:])))
	if !ok {
		return nil, statusInvalidParameter
	}
	if b[2] == infoSecurity {
		if st := setSecurity(q.ses, o, le.Uint32(b[12:]), in); st != statusOK {
			return nil, st
		}
		return []byte{2, 0}, statusOK
	}
	if b[2] != infoFile {
		return nil, statusNotSupported
	}
	need := map[byte]int{4: 36, 10: 20, 65: 20, 13: 1, 64: 4, 19: 8, 20: 8}[b[3]]
	if need == 0 {
		if b[3] == 15 {
			return nil, statusEASNotSupported
		}
		return nil, statusNotSupported
	}
	if len(in) < need {
		return nil, statusInfoLengthMismatch
	}
	st := statusOK
	switch b[3] {
	case 4:
		st = setBasic(o, in)
	case 10, 65:
		st = c.rename(q.ses, o, in)
	case 13:
		st = c.s.doom(o, in[0]&1 != 0)
	case 64:
		st = c.s.doom(o, in[0]&1 != 0)
	case 19, 20:
		size := le.Uint64(in)
		switch cur, err := o.file.Info(); {
		case err != nil:
			st = statusOf(err)
		case o.dir || size > math.MaxInt64:
			st = statusInvalidParameter
		case o.access&accessWrite == 0:
			st = statusAccessDenied
		case b[3] == 19 && int64(size) >= cur.Size: // room for it is no promise here
		default:
			if from, to := min(int64(size), cur.Size), max(int64(size), cur.Size); c.s.blocked(o, from, to-from, true) {
				st = statusLockConflict
			} else {
				st = statusOf(o.file.Truncate(int64(size)))
			}
		}
	}
	if st != statusOK {
		return nil, st
	}
	return []byte{2, 0}, statusOK
}

func setBasic(o *open, in []byte) status {
	if o.access&accessAttrs == 0 {
		return statusAccessDenied
	}
	when := func(at int) *time.Time {
		v := int64(le.Uint64(in[at:]))
		if v <= 0 { // 0 is no change, and -1 and -2 are about later changes
			return nil
		}
		t := fromFileTime(uint64(v))
		return &t
	}
	ch := Change{Created: when(0), LastWrite: when(16), Changed: when(24)}
	if a := le.Uint32(in[32:]); a != 0 {
		a &= attrSettable
		ch.Attributes = &a
	}
	return statusOf(o.file.Set(ch))
}

func (c *conn) rename(ses *session, o *open, in []byte) status {
	n := int(le.Uint32(in[16:]))
	if n > len(in)-20 || n == 0 || le.Uint64(in[8:]) != 0 {
		return statusInvalidParameter
	}
	if o.access&accessDelete == 0 {
		return statusAccessDenied
	}
	to := cleanPath(fromUTF16(in[20 : 20+n]))
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if st := ses.mayAdd(o.tree, to, o.dir); st != statusOK {
		return st
	}
	if there, err := o.tree.share.Open(to); err == nil && there.Key() != o.file.Key() {
		if in[0]&1 == 0 {
			return statusNameCollision
		}
		if may, st := ses.may(o.tree, to, there); st != statusOK || may&accessDelete == 0 {
			return statusAccessDenied
		}
		if info, err := there.Info(); err == nil && info.Attributes&AttrReadOnly != 0 {
			return statusAccessDenied
		}
		if st := c.s.files[there.Key()]; st != nil {
			return statusAccessDenied // somebody has it open
		}
	}
	return statusOf(o.file.Rename(to, in[0]&1 != 0))
}

// doom marks a file to go with its last handle, or takes that back.
func (s *Server) doom(o *open, yes bool) status {
	if o.access&accessDelete == 0 {
		return statusAccessDenied
	}
	if yes {
		in, err := o.file.Info()
		if err != nil {
			return statusOf(err)
		}
		if in.Attributes&AttrReadOnly != 0 && !in.Dir {
			return statusCannotDelete
		}
		if err := o.file.MayRemove(); err != nil {
			return statusOf(err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o.state.doomed = yes
	return statusOK
}
