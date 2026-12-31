package csi

import (
	"encoding/binary"
	"errors"
	"maps"
	"slices"
)

// The little of protocol buffers that the kubelet's messages need. A message is
// a row of fields, each a key (its number and its wire type) and a value: a
// varint, or a length and as many bytes. Text, a message inside and an entry of
// a map are all the second kind.

type message []byte

func (m *message) bytes(field int, v []byte) {
	*m = binary.AppendUvarint(*m, uint64(field)<<3|2)
	*m = binary.AppendUvarint(*m, uint64(len(v)))
	*m = append(*m, v...)
}

func (m *message) text(field int, v string) {
	if v != "" {
		m.bytes(field, []byte(v))
	}
}

func (m *message) number(field int, v uint64) {
	*m = binary.AppendUvarint(*m, uint64(field)<<3)
	*m = binary.AppendUvarint(*m, v)
}

func (m *message) entries(field int, v map[string]string) {
	for _, k := range slices.Sorted(maps.Keys(v)) {
		var e message
		e.text(1, k)
		e.text(2, v[k])
		m.bytes(field, e)
	}
}

var errMessage = errors.New("not a protocol buffers message")

// fields is a message taken apart, by field number.
type fields struct {
	numbers map[int]uint64
	parts   map[int][][]byte
}

func parse(raw []byte) (fields, error) {
	f := fields{map[int]uint64{}, map[int][][]byte{}}
	for len(raw) > 0 {
		key, n := binary.Uvarint(raw)
		if n <= 0 || key>>3 == 0 || key>>3 > 1<<29 {
			return f, errMessage
		}
		raw = raw[n:]
		field := int(key >> 3)
		skip := 0
		switch key & 7 {
		case 0:
			v, n := binary.Uvarint(raw)
			if n <= 0 {
				return f, errMessage
			}
			f.numbers[field], skip = v, n
		case 1:
			skip = 8
		case 5:
			skip = 4
		case 2:
			size, n := binary.Uvarint(raw)
			if n <= 0 || size > uint64(len(raw)-n) {
				return f, errMessage
			}
			f.parts[field] = append(f.parts[field], raw[n:n+int(size)])
			skip = n + int(size)
		default:
			return f, errMessage
		}
		if skip > len(raw) {
			return f, errMessage
		}
		raw = raw[skip:]
	}
	return f, nil
}

// text is the last value given, as protocol buffers have it.
func (f fields) text(field int) string {
	if p := f.parts[field]; len(p) > 0 {
		return string(p[len(p)-1])
	}
	return ""
}

func (f fields) texts(field int) (out []string) {
	for _, p := range f.parts[field] {
		out = append(out, string(p))
	}
	return out
}

func (f fields) message(field int) (fields, bool) {
	p := f.parts[field]
	if len(p) == 0 {
		return fields{}, false
	}
	m, err := parse(p[len(p)-1])
	return m, err == nil
}

func (f fields) entries(field int) map[string]string {
	out := map[string]string{}
	for _, p := range f.parts[field] {
		if e, err := parse(p); err == nil {
			out[e.text(1)] = e.text(2)
		}
	}
	return out
}
