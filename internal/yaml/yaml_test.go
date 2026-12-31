package yaml

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

type (
	m = map[string]any
	l = []any
)

// The answers are PyYAML 6.0.3's, which is what cloud-init reads with, with
// every scalar left as text. This reader was compared with it on 160,000
// documents when it was written (2026-12-28): 40,000 it had dumped itself and
// 120,000 that a hand-written one was mangled into.
func TestParse(t *testing.T) {
	for doc, want := range map[string]any{
		"":                         nil,
		"# only this\n":            nil,
		"---\na: 1\n...\nb: 2":     m{"a": "1"},
		"--- [a, b]":               l{"a", "b"},
		"\ufeffa: 0644\r\nb: 1.10": m{"a": "0644", "b": "1.10"},
		"a: ~\nb:\nc: null\nd: ''": m{"a": nil, "b": nil, "c": nil, "d": ""},
		"runcmd:\n- echo a\n- [ ls, -l, \"/\" ]\n- 'it''s'\nx: y":   m{"runcmd": l{"echo a", l{"ls", "-l", "/"}, "it's"}, "x": "y"},
		"- - a\n  - b\n-\n  - c\n- k: v\n  l: w":                    l{l{"a", "b"}, l{"c"}, m{"k": "v", "l": "w"}},
		"a: |\n  one\n    two # kept\n\n  three\n\nb: c":            m{"a": "one\n  two # kept\n\nthree\n", "b": "c"},
		"a: |-\n  x\nb: |+\n  y\n\nc: |2\n    z\n":                  m{"a": "x", "b": "y\n\n", "c": "  z\n"},
		"a: >\n  one\n  two\n\n  three\n    four\n  five\n":         m{"a": "one two\nthree\n  four\nfive\n"},
		"a: |\n  no break at the end":                               m{"a": "no break at the end"},
		"a: this goes\n  on here\n\n  and here # not\nb: http://x/": m{"a": "this goes on here\nand here", "b": "http://x/"},
		"\"a b\": \"\\u00e9\\x41\\n\\ud83d\\ude00 \\\n   c\n   d\"": m{"a b": "éA\n😀 c d"},
		"{a: [1, {b: c}], \"q\": 'x, y', n: ,\n k: v } # tail":      m{"a": l{"1", m{"b": "c"}}, "q": "x, y", "n": nil, "k": "v"},
		"{\"a\":1,\"b\":[true,null]}":                               m{"a": "1", "b": l{"true", nil}},
		"a: !!binary |\n  aGVs\n  bG8=\nb: !!str 1":                 m{"a": "hello", "b": "1"},
		"a: []\nb: {}": m{"a": l{}, "b": m{}},
	} {
		if got, err := Parse(doc); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q\n got %#v %v\nwant %#v", doc, got, err, want)
		}
	}
}

func TestWhatIsNoYAMLIsRefusedByItsLine(t *testing.T) {
	for doc, want := range map[string]string{
		"a: b: c":                  "line 1: a key inside a value",
		"a: 1\n  b: 2":             "line 2",
		"a: 1\n\tb: 2":             "line 2: a tab",
		"a: *x":                    "line 1: anchors",
		"a: &x 1":                  "line 1: anchors",
		"a: !foo x":                "line 1: the tag !foo",
		"a: [1, 2":                 "line 1: this value is never closed",
		"x: 1\na: \"b":             "line 2: this value is never closed",
		"a: 1\njust text":          "line 2: this is not a key",
		"a:\n- 1\nb: 2\n- 3":       "line 4: a list item",
		"a: [1 2, ]x":              "line 1",
		"? a\n: b":                 `line 1: a "? " key`,
		"a: 'x' y":                 "line 1",
		"a: \"\\q\"":               "line 1",
		strings.Repeat("[", 5000):  "line 1",
		strings.Repeat("- ", 5000): "line 1: nested too deeply",
		"a: !!binary '%'":          "line 1: !!binary",
		"a: " + strings.Repeat("!!str ", 9000) + "x": "line 1: the tag !!str",
		"a: 1\n--- b\nc": "",
		"a: {" + strings.Repeat("[", 500) + strings.Repeat("]", 500) + "}": "line 1: nested too deeply",
	} {
		got, err := Parse(doc)
		if want == "" {
			if err != nil {
				t.Errorf("%q: %v", doc, err)
			}
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%.40q: %v %v, want %s", doc, got, err, want)
		}
	}
}

// A long document takes time by its length, and not by its square.
func TestALongDocumentIsReadOnce(t *testing.T) {
	const n = 200_000
	for what, doc := range map[string]string{
		"quoted": "a: \"" + strings.Repeat("x\n ", n) + "\"", "never closed": "a: \"" + strings.Repeat("x\n ", n), "plain": "a: x" + strings.Repeat("\n x", n),
		"flow": "a: [" + strings.Repeat("'x',\n ", n) + "]", "many": strings.Repeat("- \"x\n  y\"\n", n), "block": "a: >\n" + strings.Repeat(" x\n", n),
	} {
		start := time.Now()
		_, _ = Parse(doc)
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: %v", what, took)
		}
	}
}

// Whatever it is given, it answers or refuses.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"a:\n  - |\n    x\n  - {b: \"c\"}", "- >+\n\n- 'a\n\n  b'", "a: [b, {c: d}] # e", "!!str", "\"\\\n", "- -", ":", "[#"} {
		f.Add(s)
	}
	f.Fuzz(func(_ *testing.T, s string) { _, _ = Parse(s) })
}
