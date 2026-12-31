package krb

import (
	"crypto/hmac"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"slices"
	"strings"

	"github.com/Asere231/nimbusv2/internal/winsec"
)

// A ticket of Active Directory says who somebody is in its PAC (MS-PAC): their
// number and their groups', signed by the domain with the service's key.

var le = binary.LittleEndian

var errPAC = errors.New("its ticket does not say who the user is in the domain (it has no PAC that can be read)")

// person finds the PAC in a ticket's authorization data. The signature is
// checked although the ticket is the domain's: a client may ask the domain to put
// data of its own beside the domain's.
func person(authorization, key []byte) (Person, error) {
	pac := find(authorization, 0)
	if pac == nil {
		return Person{}, errPAC
	}
	return ReadPAC(pac, key)
}

// ReadPAC reads one, and writes over its signatures.
func ReadPAC(pac, key []byte) (Person, error) {
	parts, ok := pacParts(pac)
	if !ok {
		return Person{}, errPAC
	}
	signature := parts[6]
	if len(signature) < 4+macLen || len(parts[7]) < 4 || parts[1] == nil {
		return Person{}, errPAC
	}
	// Both signatures are zeros in what is signed.
	had := slices.Clone(signature[4:][:macLen])
	clear(signature[4:][:macLen])
	n := len(parts[7])
	switch le.Uint32(parts[7]) {
	case 0xffffff76: // HMAC-MD5
		n = min(n, 4+16)
	default:
		n = min(n, 4+macLen)
	}
	clear(parts[7][4:n])
	if !hmac.Equal(had, Checksum(key, usePAC, pac)) {
		return Person{}, errors.New("its ticket says who the user is, and the domain has not signed that")
	}
	return logonInfo(parts[1])
}

// find looks for the PAC, which is inside a list inside a list.
func find(list []byte, depth int) []byte {
	for rest := list; len(rest) > 0 && depth < 4; {
		var v asn1.RawValue
		var err error
		if rest, err = asn1.Unmarshal(rest, &v); err != nil {
			return nil
		}
		f, err := sequence(v.FullBytes, 0)
		if err != nil {
			return nil
		}
		switch data := f.octets(1); f.number(0) {
		case 128:
			return slices.Clone(data)
		case 1:
			var in asn1.RawValue
			if _, err := asn1.Unmarshal(data, &in); err == nil {
				if p := find(in.Bytes, depth+1); p != nil {
					return p
				}
			}
		}
	}
	return nil
}

func pacParts(b []byte) (map[uint32][]byte, bool) {
	if len(b) < 8 || le.Uint32(b) > 64 || len(b) < 8+16*int(le.Uint32(b)) {
		return nil, false
	}
	out := map[uint32][]byte{}
	for i := range int(le.Uint32(b)) {
		h := b[8+16*i:]
		kind, size, at := le.Uint32(h), uint64(le.Uint32(h[4:])), le.Uint64(h[8:])
		if at > uint64(len(b)) || size > uint64(len(b))-at {
			return nil, false
		}
		if _, twice := out[kind]; twice {
			return nil, false
		}
		out[kind] = b[at : at+size : at+size]
	}
	return out, true
}

// ndr reads a structure as Windows' remote calls write it: what is fixed first,
// and what its pointers mean after it, in their order. All of it is in fours.
type ndr struct {
	b   []byte
	bad bool
}

func (r *ndr) take(n int) []byte {
	if n < 0 || n > len(r.b) {
		r.bad, r.b = true, nil
		return make([]byte, min(max(n, 0), 64))
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *ndr) u32() uint32 { return le.Uint32(r.take(4)) }

// text steps over a string that a pointer meant, if it did.
func (r *ndr) text(pointer uint32) {
	if pointer == 0 {
		return
	}
	r.u32()
	r.u32()
	n := r.u32()
	if n > 1<<15 {
		r.bad = true
		return
	}
	r.take((2*int(n) + 3) &^ 3)
}

func (r *ndr) sid(pointer uint32) winsec.SID {
	if pointer == 0 {
		return ""
	}
	n := r.u32()
	if n > 15 {
		r.bad = true
		return ""
	}
	b := r.take(8 + 4*int(n))
	if r.bad || b[0] != 1 || uint32(b[1]) != n {
		r.bad = true
		return ""
	}
	return winsec.SID(b)
}

const (
	groupOn    = 0x4 // SE_GROUP_ENABLED
	maxPersons = 1024
)

type member struct{ rid, how uint32 }

func (r *ndr) members(pointer, count uint32) (out []member) {
	if pointer == 0 {
		return nil
	}
	if n := r.u32(); n != count || n > maxPersons {
		r.bad = true
		return nil
	}
	for range count {
		out = append(out, member{r.u32(), r.u32()})
	}
	return out
}

// logonInfo reads KERB_VALIDATION_INFO (MS-PAC 2.5).
func logonInfo(b []byte) (Person, error) {
	r := &ndr{b: b}
	if h := r.take(16); h[0] != 1 || h[1] != 0x10 { // little-endian, as every domain writes it
		return Person{}, errPAC
	}
	r.u32()    // the pointer to all of it
	r.take(48) // six times
	var texts [8]uint32
	for i := range 6 {
		r.u32()
		texts[i] = r.u32()
	}
	r.take(4) // how often they have logged in
	user, primary, groups, groupsAt := r.u32(), r.u32(), r.u32(), r.u32()
	flags := r.u32()
	r.take(16)
	for i := 6; i < 8; i++ {
		r.u32()
		texts[i] = r.u32()
	}
	domainAt := r.u32()
	r.take(8 + 4 + 4 + 8 + 8 + 4 + 4)
	others, othersAt := r.u32(), r.u32()
	localAt, locals, localsAt := r.u32(), r.u32(), r.u32()

	for i := range 6 {
		r.text(texts[i])
	}
	in := r.members(groupsAt, groups)
	r.text(texts[6])
	r.text(texts[7])
	domain := r.sid(domainAt)
	var extra []winsec.SID
	if othersAt != 0 {
		if n := r.u32(); n != others || n > maxPersons {
			return Person{}, errPAC
		}
		type entry struct{ at, how uint32 }
		var list []entry
		for range others {
			list = append(list, entry{r.u32(), r.u32()})
		}
		for _, e := range list {
			if s := r.sid(e.at); e.how&groupOn != 0 && s != "" {
				extra = append(extra, s)
			}
		}
	}
	local := r.sid(localAt)
	inLocal := r.members(localsAt, locals)
	if r.bad || domain == "" || user == 0 {
		return Person{}, errPAC
	}

	p := Person{SID: domain.With(user), Group: domain.With(primary)}
	add := func(s winsec.SID) {
		// The groups that every computer has are its own to fill, and the domain
		// cannot put anybody into this one's.
		if s != "" && !strings.HasPrefix(s.String(), "S-1-5-32-") && !slices.Contains(p.Groups, s) {
			p.Groups = append(p.Groups, s)
		}
	}
	add(p.Group)
	for _, m := range in {
		if m.how&groupOn != 0 {
			add(domain.With(m.rid))
		}
	}
	if flags&0x20 != 0 {
		for _, s := range extra {
			add(s)
		}
	}
	if flags&0x200 != 0 && local != "" {
		for _, m := range inLocal {
			if m.how&groupOn != 0 {
				add(local.With(m.rid))
			}
		}
	}
	return p, nil
}
