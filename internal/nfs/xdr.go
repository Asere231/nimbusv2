package nfs

import "encoding/binary"

// XDR is big-endian numbers of four and eight bytes, and byte strings with
// their length before them and zeros after them up to a multiple of four.

var be = binary.BigEndian

// reader takes one message apart. After something that is not there it reads
// zeros, and bad says so: whoever uses what was read asks first.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) take(n int) []byte {
	if r.bad || n < 0 || n > len(r.b) {
		r.bad = true
		return nil
	}
	p := r.b[:n:n]
	r.b = r.b[n:]
	return p
}

func (r *reader) u32() uint32 {
	if p := r.take(4); p != nil {
		return be.Uint32(p)
	}
	return 0
}

func (r *reader) u64() uint64 {
	if p := r.take(8); p != nil {
		return be.Uint64(p)
	}
	return 0
}

func (r *reader) yes() bool { return r.u32() != 0 }

func (r *reader) opaque(limit uint32) []byte {
	n := r.u32()
	if n > limit {
		r.bad = true
		return nil
	}
	p := r.take(int(n))
	r.take(int(-n & 3))
	return p
}

func (r *reader) text(limit uint32) string { return string(r.opaque(limit)) }

// bitmap is a set of small numbers, in words of 32.
type bitmap []uint32

func (b bitmap) has(n int) bool { return n/32 < len(b) && b[n/32]&(1<<(n%32)) != 0 }

func bits(of ...int) bitmap {
	var b bitmap
	for _, n := range of {
		for len(b) <= n/32 {
			b = append(b, 0)
		}
		b[n/32] |= 1 << (n % 32)
	}
	return b
}

func (r *reader) bitmap() bitmap {
	n := r.u32()
	if n > 8 {
		r.bad = true
		return nil
	}
	b := make(bitmap, n)
	for i := range b {
		b[i] = r.u32()
	}
	return b
}

type writer struct{ b []byte }

func (w *writer) u32(v ...uint32) {
	for _, n := range v {
		w.b = be.AppendUint32(w.b, n)
	}
}
func (w *writer) u64(v uint64) { w.b = be.AppendUint64(w.b, v) }
func (w *writer) yes(v bool) {
	if v {
		w.u32(1)
	} else {
		w.u32(0)
	}
}
func (w *writer) raw(p []byte) { w.b = append(w.b, p...) }
func (w *writer) opaque(p []byte) {
	w.u32(uint32(len(p)))
	w.b = append(w.b, p...)
	w.b = append(w.b, make([]byte, -len(p)&3)...)
}
func (w *writer) text(s string) { w.opaque([]byte(s)) }
func (w *writer) bitmap(b bitmap) {
	w.u32(uint32(len(b)))
	w.u32(b...)
}
