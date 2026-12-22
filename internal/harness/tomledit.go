package harness

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

type tomlValKind int

const (
	tomlString tomlValKind = iota
	tomlBool
	tomlInt
	tomlFloat
	tomlDatetime
	tomlArray
	tomlInlineTable
)

type tomlVal struct {
	kind  tomlValKind
	str   string
	boolV bool
	raw   string
	arr   []tomlVal
	table []tomlKV
}

func (v tomlVal) asStr() (string, bool) {
	if v.kind != tomlString {
		return "", false
	}
	return v.str, true
}

func (v tomlVal) asBool() (bool, bool) {
	if v.kind != tomlBool {
		return false, false
	}
	return v.boolV, true
}

func (v tomlVal) asArray() ([]tomlVal, bool) {
	if v.kind != tomlArray {
		return nil, false
	}
	return v.arr, true
}

func (v tomlVal) asInlineTable() ([]tomlKV, bool) {
	if v.kind != tomlInlineTable {
		return nil, false
	}
	return v.table, true
}

func (v tomlVal) displayString() string {
	if v.kind == tomlString {
		return v.str
	}
	return strings.TrimSpace(v.raw)
}

type tomlKV struct {
	key []string // dotted key segments
	val tomlVal
	raw string // original raw chunk (including preceding trivia) when parsed
}

type tomlSection struct {
	isArray    bool
	path       []string
	rawHeader  string // inside [...] or [[...]]
	prefix     string // leading blank lines / comments before header
	autoPrefix bool   // true for newly inserted sections without explicit prefix
	suffix     string // trailing comment/whitespace on header line (excluding \n)
	rawBody    string // original body text when dirty == false
	dirty      bool
	entries    []tomlKV
	lineEnding string
}

func kvsGetKey(entries []tomlKV, k string) (tomlVal, bool) {
	for _, e := range entries {
		if len(e.key) == 1 && e.key[0] == k {
			return e.val, true
		}
	}
	return tomlVal{}, false
}

func kvsGetSubtableKeys(entries []tomlKV, prefixKey string) ([]tomlKV, bool) {
	// Check direct inline table value first.
	if v, ok := kvsGetKey(entries, prefixKey); ok {
		if tbl, okTbl := v.asInlineTable(); okTbl {
			return tbl, true
		}
		return nil, false
	}
	// Check dotted keys like `env.FOO = "bar"`.
	var out []tomlKV
	for _, e := range entries {
		if len(e.key) >= 2 && e.key[0] == prefixKey {
			out = append(out, tomlKV{key: e.key[1:], val: e.val})
		}
	}
	if len(out) > 0 {
		return out, true
	}
	return nil, false
}

func kvsTopKeys(entries []tomlKV) []string {
	var keys []string
	seen := make(map[string]struct{})
	for _, e := range entries {
		if len(e.key) > 0 {
			if _, ok := seen[e.key[0]]; !ok {
				seen[e.key[0]] = struct{}{}
				keys = append(keys, e.key[0])
			}
		}
	}
	return keys
}

func (s *tomlSection) getKey(k string) (tomlVal, bool) {
	return kvsGetKey(s.entries, k)
}

func (s *tomlSection) getSubtableKeys(prefixKey string) ([]tomlKV, bool) {
	return kvsGetSubtableKeys(s.entries, prefixKey)
}

func (s *tomlSection) topKeys() []string {
	return kvsTopKeys(s.entries)
}

func (s *tomlSection) ownersComments() (string, bool) {
	for line := range strings.SplitSeq(s.prefix, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			return s.prefix, true
		}
	}
	return "", false
}

type tomlDoc struct {
	rootRaw     string // raw text of root section (before first header)
	rootEntries []tomlKV
	sections    []*tomlSection
	trailing    string // blank lines / comments after last entry of last section (or end of root)
}

// rootHasScalarOrNonTable reports whether key is assigned directly as a root
// value (scalar, array, or inline table). None of these can be reopened with
// [key.*] or [[key.*]] table headers in TOML 1.0.
func (d *tomlDoc) rootHasScalarOrNonTable(key string) bool {
	for _, e := range d.rootEntries {
		if len(e.key) == 1 && e.key[0] == key {
			return true
		}
	}
	return false
}

func (d *tomlDoc) rootGet(key string) (tomlVal, bool) {
	for _, e := range d.rootEntries {
		if len(e.key) == 1 && e.key[0] == key {
			return e.val, true
		}
	}
	return tomlVal{}, false
}

func (d *tomlDoc) rebuildRootRaw() {
	var b strings.Builder
	for i, e := range d.rootEntries {
		chunk := e.raw
		if chunk == "" {
			chunk = formatTOMLKeyPath(e.key) + " = " + formatTOMLVal(e.val) + "\n"
		}
		if i == 0 {
			chunk = strings.TrimLeft(chunk, "\r\n")
		}
		b.WriteString(chunk)
	}
	d.rootRaw = b.String()
}

func (d *tomlDoc) render() string {
	var out strings.Builder
	if d.rootRaw != "" {
		out.WriteString(d.rootRaw)
	}
	for _, sec := range d.sections {
		prefix := sec.prefix
		if sec.autoPrefix {
			if out.Len() == 0 {
				prefix = ""
			} else {
				prefix = "\n"
			}
		} else if out.Len() == 0 && prefix == "\n" {
			prefix = ""
		}
		out.WriteString(prefix)
		if sec.isArray {
			out.WriteString("[[")
			out.WriteString(sec.rawHeader)
			out.WriteString("]]")
		} else {
			out.WriteByte('[')
			out.WriteString(sec.rawHeader)
			out.WriteByte(']')
		}
		out.WriteString(sec.suffix)
		nl := sec.lineEnding
		if nl == "" {
			nl = "\n"
		}
		out.WriteString(nl)
		if !sec.dirty {
			out.WriteString(sec.rawBody)
		} else {
			for _, e := range sec.entries {
				out.WriteString(formatTOMLKeyPath(e.key))
				out.WriteString(" = ")
				out.WriteString(formatTOMLVal(e.val))
				out.WriteString(nl)
			}
		}
	}
	out.WriteString(d.trailing)
	return out.String()
}

// formatTOMLKey formats a single TOML key segment (bare if valid bare key, else quoted).
func formatTOMLKey(k string) string {
	if isTOMLBareKey(k) {
		return k
	}
	return formatTOMLBasicString(k)
}

func formatTOMLKeyPath(path []string) string {
	parts := make([]string, len(path))
	for i, seg := range path {
		parts[i] = formatTOMLKey(seg)
	}
	return strings.Join(parts, ".")
}

func isTOMLBareKey(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		b := k[i]
		ok := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
		if !ok {
			return false
		}
	}
	return true
}

// formatTOMLString matches toml_edit's default string formatting:
// - multiline strings (containing '\n') use """\n..."""
// - single-line strings containing '"' (and no '\” or control chars) use literal '...'
// - otherwise basic double-quoted "..."
func formatTOMLString(s string) string {
	if strings.ContainsRune(s, '\n') {
		return formatTOMLMultilineBasic(s)
	}
	if strings.ContainsRune(s, '"') && !strings.ContainsRune(s, '\'') && isTOMLLiteralSafe(s) {
		return "'" + s + "'"
	}
	return formatTOMLBasicString(s)
}

func isTOMLLiteralSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b < 0x20 && b != '\t') || b == 0x7f || b == '\'' {
			return false
		}
	}
	return true
}

func formatTOMLBasicString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		switch c {
		case '\b':
			b.WriteString(`\b`)
			i++
		case '\t':
			b.WriteString(`\t`)
			i++
		case '\n':
			b.WriteString(`\n`)
			i++
		case '\f':
			b.WriteString(`\f`)
			i++
		case '\r':
			b.WriteString(`\r`)
			i++
		case '"':
			b.WriteString(`\"`)
			i++
		case '\\':
			b.WriteString(`\\`)
			i++
		default:
			if c < 0x20 || c == 0x7f {
				const hex = "0123456789ABCDEF"
				b.WriteString(`\u00`)
				b.WriteByte(hex[c>>4])
				b.WriteByte(hex[c&0xf])
				i++
			} else if c < 0x80 {
				b.WriteByte(c)
				i++
			} else {
				r, size := utf8.DecodeRuneInString(s[i:])
				b.WriteRune(r)
				i += size
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func formatTOMLMultilineBasic(s string) string {
	var b strings.Builder
	b.WriteString("\"\"\"\n")
	quotes := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c == '"' {
			quotes++
			if quotes == 3 {
				b.WriteString(`\"`)
				quotes = 0
			} else {
				b.WriteByte('"')
			}
			i++
			continue
		}
		quotes = 0
		switch c {
		case '\b':
			b.WriteString(`\b`)
			i++
		case '\f':
			b.WriteString(`\f`)
			i++
		case '\r':
			b.WriteString(`\r`)
			i++
		case '\\':
			b.WriteString(`\\`)
			i++
		case '\n', '\t':
			b.WriteByte(c)
			i++
		default:
			if c < 0x20 || c == 0x7f {
				const hex = "0123456789ABCDEF"
				b.WriteString(`\u00`)
				b.WriteByte(hex[c>>4])
				b.WriteByte(hex[c&0xf])
				i++
			} else if c < 0x80 {
				b.WriteByte(c)
				i++
			} else {
				r, size := utf8.DecodeRuneInString(s[i:])
				b.WriteRune(r)
				i += size
			}
		}
	}
	b.WriteString("\"\"\"")
	return b.String()
}

func formatTOMLVal(v tomlVal) string {
	switch v.kind {
	case tomlString:
		return formatTOMLString(v.str)
	case tomlBool:
		if v.boolV {
			return "true"
		}
		return "false"
	case tomlInt, tomlFloat, tomlDatetime:
		return v.raw
	case tomlArray:
		var b strings.Builder
		b.WriteByte('[')
		for i, elem := range v.arr {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(formatTOMLVal(elem))
		}
		b.WriteByte(']')
		return b.String()
	case tomlInlineTable:
		var b strings.Builder
		b.WriteString("{ ")
		for i, kv := range v.table {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(formatTOMLKeyPath(kv.key))
			b.WriteString(" = ")
			b.WriteString(formatTOMLVal(kv.val))
		}
		b.WriteString(" }")
		return b.String()
	}
	return v.raw
}

// maxTOMLDepth caps TOML array and inline-table nesting depth so hostile inputs
// cannot exhaust the stack.
const maxTOMLDepth = 128

func parseTOMLDoc(text string) (*tomlDoc, error) {
	p := &tomlParser{text: text}
	return p.parseDocument()
}

type tomlParser struct {
	text  string
	i     int
	depth int
}

func (p *tomlParser) errAt(pos int) *FormatError {
	line, col := lineColAt(p.text, pos)
	return invalidTOMLErr(line, col)
}

func (p *tomlParser) errHere() *FormatError {
	return p.errAt(p.i)
}

func (p *tomlParser) peek() (byte, bool) {
	if p.i >= len(p.text) {
		return 0, false
	}
	return p.text[p.i], true
}

func (p *tomlParser) skipSpaces() {
	for p.i < len(p.text) && (p.text[p.i] == ' ' || p.text[p.i] == '\t') {
		p.i++
	}
}

func (p *tomlParser) skipComment() {
	if p.i < len(p.text) && p.text[p.i] == '#' {
		for p.i < len(p.text) && p.text[p.i] != '\n' {
			p.i++
		}
	}
}

func (p *tomlParser) skipWSAndComments() {
	for p.i < len(p.text) {
		switch p.text[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		case '#':
			p.skipComment()
		default:
			return
		}
	}
}

func (p *tomlParser) consumeLineEnding() (string, error) {
	if p.i >= len(p.text) {
		return "", nil
	}
	if p.text[p.i] == '\r' && p.i+1 < len(p.text) && p.text[p.i+1] == '\n' {
		p.i += 2
		return "\r\n", nil
	}
	if p.text[p.i] == '\n' {
		p.i++
		return "\n", nil
	}
	return "", p.errHere()
}

func (p *tomlParser) parseDocument() (*tomlDoc, error) {
	doc := &tomlDoc{}
	var curSection *tomlSection
	var rootBuf strings.Builder
	var pendingTrivia strings.Builder

	for p.i < len(p.text) {
		lineStartPos := p.i
		p.skipSpaces()
		if p.i >= len(p.text) {
			pendingTrivia.WriteString(p.text[lineStartPos:p.i])
			break
		}
		c := p.text[p.i]
		// Blank line or comment-only line -> accumulate in pendingTrivia.
		if c == '\n' || c == '\r' || c == '#' {
			if c == '#' {
				p.skipComment()
			}
			nl, err := p.consumeLineEnding()
			if err != nil {
				return nil, err
			}
			_ = nl
			pendingTrivia.WriteString(p.text[lineStartPos:p.i])
			continue
		}

		// Table or array-of-tables header.
		if c == '[' {
			isArray := false
			p.i++
			if p.i < len(p.text) && p.text[p.i] == '[' {
				isArray = true
				p.i++
			}
			headerStart := p.i
			keyPath, err := p.parseKeyPath()
			if err != nil {
				return nil, err
			}
			p.skipSpaces()
			headerEnd := p.i
			if isArray {
				if p.i+1 >= len(p.text) || p.text[p.i] != ']' || p.text[p.i+1] != ']' {
					return nil, p.errHere()
				}
				p.i += 2
			} else {
				if p.i >= len(p.text) || p.text[p.i] != ']' {
					return nil, p.errHere()
				}
				p.i++
			}
			suffixStart := p.i
			p.skipSpaces()
			if p.i < len(p.text) && p.text[p.i] == '#' {
				p.skipComment()
			}
			if p.i < len(p.text) && p.text[p.i] != '\n' && p.text[p.i] != '\r' {
				return nil, p.errHere()
			}
			suffix := p.text[suffixStart:p.i]
			nl, err := p.consumeLineEnding()
			if err != nil {
				return nil, err
			}
			if nl == "" {
				nl = "\n"
			}
			prefix := pendingTrivia.String()
			pendingTrivia.Reset()
			sec := &tomlSection{
				isArray:    isArray,
				path:       keyPath,
				rawHeader:  strings.TrimSpace(p.text[headerStart:headerEnd]),
				prefix:     prefix,
				suffix:     suffix,
				lineEnding: nl,
			}
			doc.sections = append(doc.sections, sec)
			curSection = sec
			continue
		}

		// Key = value entry.
		keyPath, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipSpaces()
		if p.i >= len(p.text) || p.text[p.i] != '=' {
			return nil, p.errHere()
		}
		p.i++
		p.skipSpaces()
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		p.skipSpaces()
		if p.i < len(p.text) && p.text[p.i] == '#' {
			p.skipComment()
		}
		if p.i < len(p.text) && p.text[p.i] != '\n' && p.text[p.i] != '\r' {
			return nil, p.errHere()
		}
		if _, err := p.consumeLineEnding(); err != nil {
			return nil, err
		}
		rawChunk := pendingTrivia.String() + p.text[lineStartPos:p.i]
		pendingTrivia.Reset()
		kv := tomlKV{key: keyPath, val: val, raw: rawChunk}
		if curSection == nil {
			rootBuf.WriteString(rawChunk)
			doc.rootEntries = append(doc.rootEntries, kv)
		} else {
			curSection.rawBody += rawChunk
			curSection.entries = append(curSection.entries, kv)
		}
	}

	doc.rootRaw = rootBuf.String()
	doc.trailing = pendingTrivia.String()
	return doc, nil
}

func (p *tomlParser) parseKeyPath() ([]string, error) {
	var parts []string
	for {
		p.skipSpaces()
		seg, err := p.parseKeySegment()
		if err != nil {
			return nil, err
		}
		parts = append(parts, seg)
		p.skipSpaces()
		if p.i < len(p.text) && p.text[p.i] == '.' {
			p.i++
			continue
		}
		break
	}
	return parts, nil
}

func (p *tomlParser) parseKeySegment() (string, error) {
	c, ok := p.peek()
	if !ok {
		return "", p.errHere()
	}
	if c == '"' {
		return p.parseBasicString()
	}
	if c == '\'' {
		return p.parseLiteralString()
	}
	start := p.i
	for p.i < len(p.text) {
		b := p.text[p.i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-' {
			p.i++
			continue
		}
		break
	}
	if p.i == start {
		return "", p.errHere()
	}
	return p.text[start:p.i], nil
}

func (p *tomlParser) parseValue() (tomlVal, error) {
	c, ok := p.peek()
	if !ok {
		return tomlVal{}, p.errHere()
	}
	start := p.i
	switch c {
	case '"':
		if strings.HasPrefix(p.text[p.i:], `"""`) {
			s, err := p.parseMultilineBasicString()
			if err != nil {
				return tomlVal{}, err
			}
			return tomlVal{kind: tomlString, str: s, raw: p.text[start:p.i]}, nil
		}
		s, err := p.parseBasicString()
		if err != nil {
			return tomlVal{}, err
		}
		return tomlVal{kind: tomlString, str: s, raw: p.text[start:p.i]}, nil
	case '\'':
		if strings.HasPrefix(p.text[p.i:], `'''`) {
			s, err := p.parseMultilineLiteralString()
			if err != nil {
				return tomlVal{}, err
			}
			return tomlVal{kind: tomlString, str: s, raw: p.text[start:p.i]}, nil
		}
		s, err := p.parseLiteralString()
		if err != nil {
			return tomlVal{}, err
		}
		return tomlVal{kind: tomlString, str: s, raw: p.text[start:p.i]}, nil
	case '[':
		return p.parseArray()
	case '{':
		return p.parseInlineTable()
	default:
		return p.parseBareValue()
	}
}

func (p *tomlParser) parseBasicString() (string, error) {
	p.i++ // '"'
	var out strings.Builder
	for p.i < len(p.text) {
		c := p.text[p.i]
		if c == '"' {
			p.i++
			return out.String(), nil
		}
		if c == '\n' || c == '\r' || (c < 0x20 && c != '\t') || c == 0x7f {
			return "", p.errHere()
		}
		if c == '\\' {
			p.i++
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			out.WriteRune(r)
			continue
		}
		r, size := utf8.DecodeRuneInString(p.text[p.i:])
		out.WriteRune(r)
		p.i += size
	}
	return "", p.errHere()
}

func (p *tomlParser) parseMultilineBasicString() (string, error) {
	p.i += 3 // `"""`
	// TOML spec: trim immediate newline right after opening delimiter.
	if strings.HasPrefix(p.text[p.i:], "\r\n") {
		p.i += 2
	} else if strings.HasPrefix(p.text[p.i:], "\n") {
		p.i++
	}
	var out strings.Builder
	for p.i < len(p.text) {
		if strings.HasPrefix(p.text[p.i:], `"""`) {
			// Up to two extra quotes before closing `"""` are part of the string.
			qCount := 0
			for p.i+qCount < len(p.text) && p.text[p.i+qCount] == '"' {
				qCount++
			}
			if qCount > 5 {
				return "", p.errHere()
			}
			extra := qCount - 3
			for range extra {
				out.WriteByte('"')
			}
			p.i += qCount
			return out.String(), nil
		}
		c := p.text[p.i]
		if c == '\\' {
			p.i++
			// Line-ending backslash trims whitespace and newlines.
			wsPos := p.i
			for wsPos < len(p.text) && (p.text[wsPos] == ' ' || p.text[wsPos] == '\t') {
				wsPos++
			}
			if wsPos < len(p.text) && (p.text[wsPos] == '\n' || p.text[wsPos] == '\r') {
				p.i = wsPos
				for p.i < len(p.text) && (p.text[p.i] == ' ' || p.text[p.i] == '\t' || p.text[p.i] == '\n' || p.text[p.i] == '\r') {
					p.i++
				}
				continue
			}
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			out.WriteRune(r)
			continue
		}
		r, size := utf8.DecodeRuneInString(p.text[p.i:])
		out.WriteRune(r)
		p.i += size
	}
	return "", p.errHere()
}

func (p *tomlParser) parseEscape() (rune, error) {
	if p.i >= len(p.text) {
		return 0, p.errHere()
	}
	esc := p.text[p.i]
	p.i++
	switch esc {
	case 'b':
		return '\b', nil
	case 't':
		return '\t', nil
	case 'n':
		return '\n', nil
	case 'f':
		return '\f', nil
	case 'r':
		return '\r', nil
	case '"':
		return '"', nil
	case '\\':
		return '\\', nil
	case 'u':
		return p.parseTOMLHex(4)
	case 'U':
		return p.parseTOMLHex(8)
	default:
		return 0, p.errAt(p.i - 1)
	}
}

func (p *tomlParser) parseTOMLHex(n int) (rune, error) {
	if p.i+n > len(p.text) {
		return 0, p.errHere()
	}
	digits := p.text[p.i : p.i+n]
	for i := range n {
		if !isASCIIHexDigit(digits[i]) {
			return 0, p.errHere()
		}
	}
	p.i += n
	v, err := strconv.ParseUint(digits, 16, 32)
	if err != nil || v > uint64(utf8.MaxRune) {
		return 0, p.errHere()
	}
	r := rune(v) // #nosec G115 -- bounded by utf8.MaxRune above
	if !utf8.ValidRune(r) {
		return 0, p.errHere()
	}
	return r, nil
}

func (p *tomlParser) parseLiteralString() (string, error) {
	p.i++ // '\''
	start := p.i
	for p.i < len(p.text) {
		c := p.text[p.i]
		if c == '\'' {
			s := p.text[start:p.i]
			p.i++
			return s, nil
		}
		if c == '\n' || c == '\r' || (c < 0x20 && c != '\t') || c == 0x7f {
			return "", p.errHere()
		}
		p.i++
	}
	return "", p.errHere()
}

func (p *tomlParser) parseMultilineLiteralString() (string, error) {
	p.i += 3 // `'''`
	if strings.HasPrefix(p.text[p.i:], "\r\n") {
		p.i += 2
	} else if strings.HasPrefix(p.text[p.i:], "\n") {
		p.i++
	}
	start := p.i
	for p.i < len(p.text) {
		if strings.HasPrefix(p.text[p.i:], `'''`) {
			qCount := 0
			for p.i+qCount < len(p.text) && p.text[p.i+qCount] == '\'' {
				qCount++
			}
			if qCount > 5 {
				return "", p.errHere()
			}
			extra := qCount - 3
			s := p.text[start : p.i+extra]
			p.i += qCount
			return s, nil
		}
		p.i++
	}
	return "", p.errHere()
}

func (p *tomlParser) parseArray() (tomlVal, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxTOMLDepth {
		return tomlVal{}, p.errHere()
	}
	start := p.i
	p.i++ // '['
	var items []tomlVal
	for {
		p.skipWSAndComments()
		c, ok := p.peek()
		if !ok {
			return tomlVal{}, p.errHere()
		}
		if c == ']' {
			p.i++
			return tomlVal{kind: tomlArray, arr: items, raw: p.text[start:p.i]}, nil
		}
		elem, err := p.parseValue()
		if err != nil {
			return tomlVal{}, err
		}
		items = append(items, elem)
		p.skipWSAndComments()
		c, ok = p.peek()
		if !ok {
			return tomlVal{}, p.errHere()
		}
		if c == ',' {
			p.i++
			continue
		}
		if c == ']' {
			p.i++
			return tomlVal{kind: tomlArray, arr: items, raw: p.text[start:p.i]}, nil
		}
		return tomlVal{}, p.errHere()
	}
}

func (p *tomlParser) parseInlineTable() (tomlVal, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxTOMLDepth {
		return tomlVal{}, p.errHere()
	}
	start := p.i
	p.i++ // '{'
	var entries []tomlKV
	p.skipSpaces()
	if c, ok := p.peek(); ok && c == '}' {
		p.i++
		return tomlVal{kind: tomlInlineTable, table: entries, raw: p.text[start:p.i]}, nil
	}
	for {
		p.skipSpaces()
		keyPath, err := p.parseKeyPath()
		if err != nil {
			return tomlVal{}, err
		}
		p.skipSpaces()
		if p.i >= len(p.text) || p.text[p.i] != '=' {
			return tomlVal{}, p.errHere()
		}
		p.i++
		p.skipSpaces()
		val, err := p.parseValue()
		if err != nil {
			return tomlVal{}, err
		}
		entries = append(entries, tomlKV{key: keyPath, val: val})
		p.skipSpaces()
		c, ok := p.peek()
		if !ok {
			return tomlVal{}, p.errHere()
		}
		if c == ',' {
			p.i++
			continue
		}
		if c == '}' {
			p.i++
			return tomlVal{kind: tomlInlineTable, table: entries, raw: p.text[start:p.i]}, nil
		}
		return tomlVal{}, p.errHere()
	}
}

func (p *tomlParser) parseBareValue() (tomlVal, error) {
	start := p.i
	for p.i < len(p.text) {
		c := p.text[p.i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '#' || c == ',' || c == ']' || c == '}' {
			break
		}
		p.i++
	}
	tok := p.text[start:p.i]
	if tok == "" {
		return tomlVal{}, p.errAt(start)
	}
	if tok == "true" {
		return tomlVal{kind: tomlBool, boolV: true, raw: tok}, nil
	}
	if tok == "false" {
		return tomlVal{kind: tomlBool, boolV: false, raw: tok}, nil
	}
	// Check date/time (e.g. 1979-05-27, 1979-05-27T07:32:00Z, 1979-05-27 07:32:00Z, 07:32:00).
	if len(tok) == 10 && looksLikeTOMLDate(tok) && p.i < len(p.text) && p.text[p.i] == ' ' {
		timeStart := p.i + 1
		timeEnd := timeStart
		for timeEnd < len(p.text) {
			c := p.text[timeEnd]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '#' || c == ',' || c == ']' || c == '}' {
				break
			}
			timeEnd++
		}
		if looksLikeTOMLTime(p.text[timeStart:timeEnd]) {
			p.i = timeEnd
			tok = p.text[start:p.i]
		}
	}
	if looksLikeTOMLDatetime(tok) {
		return tomlVal{kind: tomlDatetime, raw: tok}, nil
	}
	if isValidTOMLInt(tok) {
		return tomlVal{kind: tomlInt, raw: tok}, nil
	}
	if isValidTOMLFloat(tok) {
		return tomlVal{kind: tomlFloat, raw: tok}, nil
	}
	return tomlVal{}, p.errAt(start)
}

func looksLikeTOMLDate(tok string) bool {
	return len(tok) >= 10 && tok[4] == '-' && tok[7] == '-' &&
		isAllDigits(tok[:4]) && isAllDigits(tok[5:7]) && isAllDigits(tok[8:10])
}

func looksLikeTOMLTime(tok string) bool {
	return len(tok) >= 8 && tok[2] == ':' && tok[5] == ':' &&
		isAllDigits(tok[:2]) && isAllDigits(tok[3:5]) && isAllDigits(tok[6:8])
}

func looksLikeTOMLDatetime(tok string) bool {
	return looksLikeTOMLDate(tok) || looksLikeTOMLTime(tok)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isValidTOMLInt(tok string) bool {
	s := tok
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0o") || strings.HasPrefix(s, "0b") {
		digits := strings.ReplaceAll(s[2:], "_", "")
		if digits == "" {
			return false
		}
		var base int
		switch s[1] {
		case 'x':
			base = 16
		case 'o':
			base = 8
		case 'b':
			base = 2
		}
		_, err := strconv.ParseUint(digits, base, 64)
		return err == nil
	}
	if strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") {
		s = s[1:]
	}
	if s == "" || strings.HasPrefix(s, "_") || strings.HasSuffix(s, "_") || strings.Contains(s, "__") {
		return false
	}
	clean := strings.ReplaceAll(s, "_", "")
	if len(clean) > 1 && clean[0] == '0' {
		return false
	}
	_, err := strconv.ParseInt(strings.ReplaceAll(tok, "_", ""), 10, 64)
	return err == nil
}

func isValidTOMLFloat(tok string) bool {
	switch tok {
	case "inf", "+inf", "-inf", "nan", "+nan", "-nan":
		return true
	}
	if !strings.ContainsAny(tok, ".eE") {
		return false
	}
	clean := strings.ReplaceAll(tok, "_", "")
	_, err := strconv.ParseFloat(clean, 64)
	return err == nil
}
