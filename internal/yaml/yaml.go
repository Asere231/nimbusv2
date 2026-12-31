// Package yaml reads the YAML people write by hand and Terraform's yamlencode
// writes: mappings, sequences, quoted, plain and block scalars, and the flow
// forms. Go's standard library has no YAML.
//
// Every scalar comes back as the text that was written, so 0644 stays 0644 and a
// version 1.10 does not become 1.1. What it cannot read is an error with its
// line, never a guess: anchors, tags other than !!str and !!binary, and "? "
// keys.
package yaml

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxDepth is how deep a document may nest.
const maxDepth = 100

type parser struct {
	lines []string
	pos   int
	depth int
}

// failure is what a parser panics with; Parse returns it.
type failure struct{ error }

func (p *parser) fail(format string, args ...any) {
	panic(failure{fmt.Errorf("line %d: %s", min(p.pos, len(p.lines)-1)+1, fmt.Sprintf(format, args...))})
}

// Parse reads one document: a map[string]any, a []any, a string, or nil.
func Parse(doc string) (out any, err error) {
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(failure)
			if !ok {
				panic(r)
			}
			out, err = nil, f.error
		}
	}()
	doc = strings.TrimPrefix(doc, "\ufeff")
	p := &parser{lines: strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")}
	for p.more() && strings.HasPrefix(p.lines[p.pos], "%") {
		p.pos++
	}
	if p.more() && isMarker(p.lines[p.pos], "---") {
		// What follows the marker on its own line is part of the document.
		p.lines[p.pos] = "   " + p.lines[p.pos][3:]
	}
	out = p.node(0, -1)
	if p.more() && !p.ended() {
		p.fail("this does not belong to what is above it")
	}
	return out, nil
}

func isMarker(line, marker string) bool {
	rest, ok := strings.CutPrefix(line, marker)
	return ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t')
}

// ended reports whether the current line starts another document.
func (p *parser) ended() bool {
	return isMarker(p.lines[p.pos], "---") || isMarker(p.lines[p.pos], "...")
}

// more moves to the next line that says something.
func (p *parser) more() bool {
	for ; p.pos < len(p.lines); p.pos++ {
		if t := strings.TrimLeft(p.lines[p.pos], " \t"); t != "" && t[0] != '#' {
			return true
		}
	}
	return false
}

// here is the current line's indentation and what follows it. ok is false at
// the end of the document.
func (p *parser) here() (indent int, text string, ok bool) {
	if !p.more() || p.ended() {
		return 0, "", false
	}
	line := p.lines[p.pos]
	text = strings.TrimLeft(line, " ")
	if text[0] == '\t' {
		p.fail("a tab in the indentation")
	}
	return len(line) - len(text), strings.TrimRight(text, " \t"), true
}

func isItem(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ") || strings.HasPrefix(text, "-\t")
}

// node reads what starts at the current line if it is indented by at least
// least. parent is the indentation of what holds it: a scalar goes on for as
// long as its lines are indented further than that.
func (p *parser) node(least, parent int) any {
	if p.depth++; p.depth > maxDepth {
		p.fail("nested too deeply")
	}
	defer func() { p.depth-- }()
	indent, text, ok := p.here()
	switch {
	case !ok || indent < least:
		return nil
	case isItem(text):
		return p.sequence(indent)
	}
	if _, _, ok := p.key(text); ok {
		return p.mapping(indent)
	}
	return p.scalar(text, parent)
}

func (p *parser) sequence(indent int) any {
	out := []any{}
	for {
		at, text, ok := p.here()
		if !ok || at != indent || !isItem(text) {
			if ok && at > indent {
				p.fail("this is indented further than the item it follows")
			}
			return out
		}
		rest := strings.TrimLeft(text[1:], " \t")
		if rest == "" || rest[0] == '#' {
			p.pos++
			out = append(out, p.node(indent+1, indent))
			continue
		}
		// "- name: x" is a mapping whose keys stand where "name" does.
		in := indent + len(text) - len(rest)
		p.lines[p.pos] = strings.Repeat(" ", in) + rest
		out = append(out, p.node(in, indent))
	}
}

func (p *parser) mapping(indent int) any {
	out := map[string]any{}
	for {
		at, text, ok := p.here()
		if !ok || at < indent {
			return out
		}
		if at > indent {
			p.fail("this is indented further than the key it follows")
		}
		key, rest, ok := p.key(text)
		if !ok {
			if isItem(text) {
				p.fail("a list item among the keys")
			}
			p.fail("this is not a key")
		}
		if rest != "" && rest[0] != '#' {
			out[key] = p.scalar(rest, indent)
			continue
		}
		p.pos++
		// A list may stand under its key without being indented.
		if at, text, ok := p.here(); ok && at == indent && isItem(text) {
			out[key] = p.sequence(indent)
		} else {
			out[key] = p.node(indent+1, indent)
		}
	}
}

// key splits "key: rest". ok is false for text that is no key.
func (p *parser) key(text string) (key, rest string, ok bool) {
	switch text[0] {
	case '"', '\'':
		end := closing(text)
		if end < 0 {
			return "", "", false
		}
		rest = strings.TrimLeft(text[end+1:], " \t")
		if rest == "" || rest[0] != ':' || (len(rest) > 1 && rest[1] != ' ' && rest[1] != '\t') {
			return "", "", false
		}
		return p.unquote(text[:end+1]), strings.TrimLeft(rest[1:], " \t"), true
	case '[', '{', ']', '}', ',', '|', '>', '!', '&', '*', '#', '%', '@', '`':
		return "", "", false
	case ':':
		if len(text) == 1 || text[1] == ' ' || text[1] == '\t' {
			p.fail("a key is missing before the colon")
		}
	}
	if text == "?" || strings.HasPrefix(text, "? ") {
		p.fail(`a "? " key is not supported`)
	}
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == ':' && (i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\t'):
			return strings.TrimRight(text[:i], " \t"), strings.TrimLeft(text[i+1:], " \t"), true
		case text[i] == '#' && i > 0 && (text[i-1] == ' ' || text[i-1] == '\t'):
			return "", "", false
		}
	}
	return "", "", false
}

// closing is where the quoted scalar that text starts with ends, or -1.
func closing(text string) int {
	for i := 1; i < len(text); i++ {
		switch {
		case text[0] == '"' && text[i] == '\\':
			i++
		case text[i] != text[0]:
		case text[0] == '\'' && i+1 < len(text) && text[i+1] == '\'':
			i++
		default:
			return i
		}
	}
	return -1
}

// scalar reads the value that text begins, and leaves the parser on the line
// after it. A flow collection is one too: it also ends where it closes.
func (p *parser) scalar(text string, parent int) any {
	switch text[0] {
	case '|', '>':
		return p.block(text, parent)
	case '"', '\'':
		return p.closed(text, closing, func(s string) any { return p.unquote(s) })
	case '[', '{':
		return p.closed(text, flowEnd, func(s string) any {
			f := flow{p: p, s: s}
			return f.value()
		})
	case '!':
		tag, rest, _ := strings.Cut(text, " ")
		rest = strings.TrimLeft(rest, " \t")
		if (tag != "!!str" && tag != "!!binary") || rest == "" || rest[0] == '#' || rest[0] == '!' {
			p.fail("the tag %s is not supported", tag)
		}
		s, _ := p.scalar(rest, parent).(string)
		if tag == "!!str" {
			return s
		}
		b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
		if err != nil {
			p.fail("!!binary is not base64")
		}
		return string(b)
	case '&', '*':
		p.fail("anchors and aliases are not supported")
	case '%', '@', '`', ']', '}', ',':
		p.fail("a plain value cannot start with %q", text[:1])
	}
	return p.plain(text, parent)
}

func uncomment(s string) string {
	for i := 1; i < len(s); i++ {
		if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
			s = s[:i]
			break
		}
	}
	return strings.TrimRight(s, " \t")
}

func (p *parser) plain(text string, parent int) any {
	var out strings.Builder
	out.WriteString(uncomment(text))
	more := uncomment(text) == text
	if _, _, ok := p.key(text); ok {
		p.fail("a key inside a value; quote the value if the colon belongs to it")
	}
	for p.pos++; more; p.pos++ {
		breaks := 0
		at := p.pos
		for at < len(p.lines) && strings.TrimSpace(p.lines[at]) == "" {
			at, breaks = at+1, breaks+1
		}
		if at == len(p.lines) {
			break
		}
		next := strings.TrimLeft(p.lines[at], " ")
		if len(p.lines[at])-len(next) <= parent || isMarker(p.lines[at], "---") || isMarker(p.lines[at], "...") {
			break
		}
		if next = strings.Trim(next, " \t"); next[0] == '#' {
			break
		}
		p.pos = at
		if _, _, ok := p.key(next); ok {
			p.fail("a key inside a value; quote the value if the colon belongs to it")
		}
		more = uncomment(next) == next
		if breaks == 0 {
			out.WriteByte(' ')
		}
		out.WriteString(strings.Repeat("\n", breaks) + uncomment(next))
	}
	return null(out.String())
}

// null is a plain scalar's value: the text, or nil for the words for nothing.
func null(s string) any {
	switch s {
	case "", "~", "null", "Null", "NULL":
		return nil
	}
	return s
}

// closed reads what ends at a mark of its own, over as many lines as it takes.
// It looks at twice as many each time, so that a long value is not read again
// for every line of it.
func (p *parser) closed(text string, end func(string) int, value func(string) any) any {
	last := p.pos // the last line in text
	for more := 1; ; more *= 2 {
		if at := end(text); at >= 0 {
			rest, _, _ := strings.Cut(text[at+1:], "\n")
			out := value(text[:at+1])
			p.pos += strings.Count(text[:at+1], "\n")
			if rest = strings.TrimLeft(rest, " \t"); rest != "" && rest[0] != '#' {
				p.fail("%q after the end of the value", rest)
			}
			p.pos++
			return out
		}
		from := last + 1
		for last+1 < len(p.lines) && last+1 < from+more && !isMarker(p.lines[last+1], "---") && !isMarker(p.lines[last+1], "...") {
			last++
		}
		if last < from {
			p.fail("this value is never closed")
		}
		text += "\n" + strings.Join(p.lines[from:last+1], "\n")
	}
}

// flowEnd is where the flow collection s starts with ends, or -1.
func flowEnd(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[', '{':
			depth++
		case ']', '}':
			if depth--; depth == 0 {
				return i
			}
		case '#':
			if strings.IndexByte(" \t\n,[]{}", s[i-1]) >= 0 {
				n := strings.IndexByte(s[i:], '\n')
				if n < 0 {
					return -1
				}
				i += n
			}
		case '"', '\'':
			// A quote opens only where a value can start.
			if t := strings.TrimRight(s[:i], " \t\n"); strings.IndexByte("[{,:", t[len(t)-1]) >= 0 {
				n := closing(s[i:])
				if n < 0 {
					return -1
				}
				i += n
			}
		}
	}
	return -1
}

// flow reads a flow collection, whose end is known to be there.
type flow struct {
	p     *parser
	s     string
	i     int
	depth int
}

func (f *flow) skip() {
	for f.i < len(f.s) {
		switch c := f.s[f.i]; {
		case c == ' ' || c == '\t' || c == '\n':
			f.i++
		case c == '#':
			n := strings.IndexByte(f.s[f.i:], '\n')
			if n < 0 {
				n = len(f.s) - f.i
			}
			f.i += n
		default:
			return
		}
	}
}

// at is the next byte that matters; the text ends in a bracket, so there is one
// until the last has been read.
func (f *flow) at() byte {
	f.skip()
	if f.i >= len(f.s) {
		f.p.fail("this value is never closed")
	}
	return f.s[f.i]
}

func (f *flow) value() any {
	if f.depth++; f.depth > maxDepth {
		f.p.fail("nested too deeply")
	}
	defer func() { f.depth-- }()
	switch f.at() {
	case '[':
		out := []any{}
		for f.i++; f.at() != ']'; {
			out = append(out, f.value())
			if f.at() == ':' {
				f.p.fail("a key in a [ ] list needs { } around it")
			}
			f.comma(']')
		}
		f.i++
		return out
	case '{':
		out := map[string]any{}
		for f.i++; f.at() != '}'; {
			quoted := f.at() == '"' || f.at() == '\''
			k := f.value()
			key, ok := k.(string)
			if !ok && k != nil {
				f.p.fail("a key must be text")
			}
			out[key] = nil
			if f.at() == ':' && (quoted || f.breaks(f.i+1)) {
				f.i++
				if c := f.at(); c != ',' && c != '}' {
					out[key] = f.value()
				}
			}
			f.comma('}')
		}
		f.i++
		return out
	case '"', '\'':
		n := closing(f.s[f.i:])
		if n < 0 {
			f.p.fail("a quote is never closed")
		}
		out := f.p.unquote(f.s[f.i : f.i+n+1])
		f.i += n + 1
		return out
	case ',', ']', '}':
		f.p.fail("a value is missing before %q", f.s[f.i:f.i+1])
	case '&', '*', '!':
		f.p.fail("anchors, aliases and tags are not supported")
	}
	from := f.i
	for f.i < len(f.s) && strings.IndexByte(",[]{}", f.s[f.i]) < 0 && !(f.s[f.i] == ':' && f.breaks(f.i+1)) &&
		!(f.s[f.i] == '#' && f.i > from && strings.IndexByte(" \t\n", f.s[f.i-1]) >= 0) {
		f.i++
	}
	lines := strings.Split(strings.TrimRight(f.s[from:f.i], " \t\n"), "\n")
	for i := range lines {
		lines[i] = strings.Trim(lines[i], " \t")
	}
	return null(foldLines(lines))
}

// breaks reports whether a colon before i ends a key.
func (f *flow) breaks(i int) bool {
	return i >= len(f.s) || strings.IndexByte(" \t\n,[]{}", f.s[i]) >= 0
}

func (f *flow) comma(end byte) {
	switch f.at() {
	case ',':
		f.i++
	case end:
	default:
		f.p.fail("a comma is missing before %q", f.s[f.i:f.i+1])
	}
}

// unquote reads a quoted scalar, quotes and all.
func (p *parser) unquote(s string) string {
	double := s[0] == '"'
	s = s[1 : len(s)-1]
	b := make([]byte, 0, len(s))
	kept := 0 // up to here a line break takes no spaces away: they were escaped
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\n':
			b = fold(b, s, &i, kept)
		case !double && s[i] == '\'':
			b = append(b, '\'')
			i++
		case double && s[i] == '\\':
			i++
			b = p.escape(b, s, &i)
			kept = len(b)
		default:
			b = append(b, s[i])
		}
	}
	return string(b)
}

// fold turns a line break in a quoted scalar into a space, and one with empty
// lines after it into as many breaks as there are empty lines.
func fold(b []byte, s string, i *int, kept int) []byte {
	b = b[:kept+len(bytes.TrimRight(b[kept:], " \t"))]
	breaks := 0
	for *i < len(s) && strings.IndexByte(" \t\n", s[*i]) >= 0 {
		if s[*i] == '\n' {
			breaks++
		}
		*i++
	}
	*i--
	if breaks == 1 {
		return append(b, ' ')
	}
	return append(b, strings.Repeat("\n", breaks-1)...)
}

var escapes = map[byte]string{
	'0': "\x00", 'a': "\a", 'b': "\b", 't': "\t", '\t': "\t", 'n': "\n", 'v': "\v", 'f': "\f",
	'r': "\r", 'e': "\x1b", ' ': " ", '"': `"`, '/': "/", '\\': `\`, 'N': "\u0085", '_': "\u00a0",
	'L': "\u2028", 'P': "\u2029",
}

func (p *parser) escape(b []byte, s string, i *int) []byte {
	if s[*i] == '\n' { // the break is left out, and what indents the next line
		for *i+1 < len(s) && strings.IndexByte(" \t\n", s[*i+1]) >= 0 {
			if *i++; s[*i] == '\n' {
				b = append(b, '\n')
			}
		}
		return b
	}
	if out, ok := escapes[s[*i]]; ok {
		return append(b, out...)
	}
	n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[s[*i]]
	if n == 0 || *i+n >= len(s) {
		p.fail(`\%c is no escape`, s[*i])
	}
	v, err := strconv.ParseUint(s[*i+1:*i+1+n], 16, 32)
	if err != nil || v > utf8.MaxRune {
		p.fail(`\%s is no character`, s[*i:*i+1+n])
	}
	*i += n
	// JSON, which is YAML too, writes a character past U+FFFF as two halves.
	if v >= 0xd800 && v < 0xdc00 && n == 4 && *i+6 < len(s) && s[*i+1] == '\\' && s[*i+2] == 'u' {
		if low, err := strconv.ParseUint(s[*i+3:*i+7], 16, 32); err == nil && low >= 0xdc00 && low < 0xe000 {
			v = 0x10000 + (v-0xd800)<<10 + (low - 0xdc00)
			*i += 6
		}
	}
	return utf8.AppendRune(b, rune(v))
}

// block reads a | or > scalar.
func (p *parser) block(head string, parent int) any {
	folded, keep, strip, indent := head[0] == '>', false, false, 0
	for _, c := range uncomment(head)[1:] {
		switch {
		case c == '+':
			keep = true
		case c == '-':
			strip = true
		case c >= '1' && c <= '9' && indent == 0:
			indent = max(parent, 0) + int(c-'0')
		default:
			p.fail("%q does not start a block", head)
		}
	}
	var lines []string
	for p.pos++; p.pos < len(p.lines); p.pos++ {
		line := p.lines[p.pos]
		text := strings.TrimLeft(line, " ")
		in := len(line) - len(text)
		if text == "" {
			if indent > 0 && in > indent {
				lines = append(lines, line[indent:])
			} else {
				lines = append(lines, "")
			}
			continue
		}
		if in <= parent || (indent > 0 && in < indent) || (in == 0 && p.ended()) {
			break
		}
		if indent == 0 {
			indent = in
		}
		lines = append(lines, line[indent:])
	}
	end := len(lines)
	for end > 0 && lines[end-1] == "" {
		end--
	}
	blank := len(lines) - end
	if p.pos == len(p.lines) && blank > 0 {
		blank-- // what follows the last line break of the document is no line
	}
	out := strings.Join(lines[:end], "\n")
	if folded {
		out = foldLines(lines[:end])
	}
	switch {
	case strip, end > 0 && end == len(lines) && p.pos == len(p.lines): // or the document ends without a line break
		return out
	case keep:
		if end == 0 {
			return strings.Repeat("\n", blank)
		}
		return out + "\n" + strings.Repeat("\n", blank)
	case end == 0:
		return ""
	}
	return out + "\n"
}

// foldLines joins the lines of a > scalar: one break is a space, and lines that
// are indented further keep theirs.
func foldLines(lines []string) string {
	var b strings.Builder
	more := func(s string) bool { return s != "" && (s[0] == ' ' || s[0] == '\t') }
	last := -1 // the last line with text
	for i, line := range lines {
		if line == "" {
			continue
		}
		if last < 0 {
			b.WriteString(strings.Repeat("\n", i))
		} else {
			breaks := i - last
			switch {
			case more(line) || more(lines[last]):
				b.WriteString(strings.Repeat("\n", breaks))
			case breaks == 1:
				b.WriteByte(' ')
			default:
				b.WriteString(strings.Repeat("\n", breaks-1))
			}
		}
		b.WriteString(line)
		last = i
	}
	return b.String()
}
