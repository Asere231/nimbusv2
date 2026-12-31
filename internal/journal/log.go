package journal

import (
	"encoding/json"
	"sync"
)

// Log is a journal of things that each have a key, whose last line counts: the
// long-running operations of a cloud. It holds the file open for no longer than
// a write takes, so nothing has to close it. A nil Log keeps nothing.
type Log[T any] struct {
	mu   sync.Mutex
	file *File
}

// OpenLog calls load with each line of path that can be read, in order.
func OpenLog[T any](path string, load func(T)) *Log[T] {
	return &Log[T]{file: Open(path, func(line []byte) {
		var one T
		if json.Unmarshal(line, &one) == nil {
			load(one)
		}
	})}
}

// Put writes one down. live is what the caller still knows, for when the file is
// mostly about others; it is called only then, and must not call Put.
func (l *Log[T]) Put(one T, live func() []T) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.file.Add(one)
	if l.file.Stale(0) {
		var all []any
		for _, o := range live() {
			all = append(all, o)
		}
		if l.file.Stale(len(all)) {
			l.file.Rewrite(all...)
		}
	}
	l.file.Close()
}
