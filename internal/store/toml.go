//go:build unix

package store

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Pure-Go TOML parser and serializer (zero external dependencies) supporting
// Mixtape's placements.toml, hook.toml, mcp.toml, dream.toml, and Codex config.toml.

type tomlKind uint8

const (
	tomlString tomlKind = iota + 1
	tomlBool
	tomlInt
	tomlFloat
	tomlDatetime
	tomlArray
	tomlTable
)

type tomlValue struct {
	kind     tomlKind
	str      string
	boolVal  bool
	intVal   int64
	floatVal float64
	raw      string
	arr      []tomlValue
	table    *tomlTableMap
}

// tomlTableMap preserves key insertion order for deterministic editing and error messages.
type tomlTableMap struct {
	keys []string
	vals map[string]tomlValue
}

func newTOMLTable() *tomlTableMap {
	return &tomlTableMap{vals: make(map[string]tomlValue)}
}

func (t *tomlTableMap) get(k string) (tomlValue, bool) {
	if t == nil {
		return tomlValue{}, false
	}
	v, ok := t.vals[k]
	return v, ok
}

func (t *tomlTableMap) set(k string, v tomlValue) {
	if t.vals == nil {
		t.vals = make(map[string]tomlValue)
	}
	if _, exists := t.vals[k]; !exists {
		t.keys = append(t.keys, k)
	}
	t.vals[k] = v
}

func (t *tomlTableMap) has(k string) bool {
	if t == nil {
		return false
	}
	_, ok := t.vals[k]
	return ok
}

func (t *tomlTableMap) remove(k string) bool {
	if t == nil {
		return false
	}
	if _, ok := t.vals[k]; !ok {
		return false
	}
	delete(t.vals, k)
	for i, existing := range t.keys {
		if existing == k {
			t.keys = append(t.keys[:i], t.keys[i+1:]...)
			break
		}
	}
	return true
}

func (v tomlValue) asString() (string, bool) {
	if v.kind != tomlString {
		return "", false
	}
	return v.str, true
}

func (v tomlValue) asBool() (bool, bool) {
	if v.kind != tomlBool {
		return false, false
	}
	return v.boolVal, true
}

func (v tomlValue) asInt() (int64, bool) {
	if v.kind != tomlInt {
		return 0, false
	}
	return v.intVal, true
}

func (v tomlValue) asArray() ([]tomlValue, bool) {
	if v.kind != tomlArray {
		return nil, false
	}
	return v.arr, true
}

func (v tomlValue) asTable() (*tomlTableMap, bool) {
	if v.kind != tomlTable || v.table == nil {
		return nil, false
	}
	return v.table, true
}

func (v tomlValue) displayScalar() string {
	switch v.kind {
	case tomlString:
		return v.str
	case tomlBool:
		if v.boolVal {
			return "true"
		}
		return "false"
	case tomlInt:
		return strconv.FormatInt(v.intVal, 10)
	case tomlFloat, tomlDatetime:
		return v.raw
	case tomlArray, tomlTable:
		return formatTOMLValue(v)
	}
	return v.raw
}

func tomlValuesEqual(a, b tomlValue) bool {
	if a.kind != b.kind {
		return false
	}
	switch a.kind {
	case tomlString:
		return a.str == b.str
	case tomlBool:
		return a.boolVal == b.boolVal
	case tomlInt:
		return a.intVal == b.intVal
	case tomlFloat:
		return a.raw == b.raw || a.floatVal == b.floatVal
	case tomlDatetime:
		return a.raw == b.raw
	case tomlArray:
		if len(a.arr) != len(b.arr) {
			return false
		}
		for i := range a.arr {
			if !tomlValuesEqual(a.arr[i], b.arr[i]) {
				return false
			}
		}
		return true
	case tomlTable:
		if a.table == nil && b.table == nil {
			return true
		}
		if a.table == nil || b.table == nil || len(a.table.vals) != len(b.table.vals) {
			return false
		}
		for k, av := range a.table.vals {
			bv, ok := b.table.vals[k]
			if !ok || !tomlValuesEqual(av, bv) {
				return false
			}
		}
		return true
	}
	return false
}

// tomlSyntaxError reports a syntax error with 1-based line and column (never repeating raw values).
type tomlSyntaxError struct {
	line int
	col  int
	msg  string
}

func (e *tomlSyntaxError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return fmt.Sprintf("not valid TOML at line %d, column %d", e.line, e.col)
}

const maxTOMLDepth = 128

func parseTOML(text string) (*tomlTableMap, error) {
	p := &tomlParser{text: text}
	return p.parse()
}

type tomlParser struct {
	text  string
	pos   int
	depth int
}

func (p *tomlParser) lineCol(at int) (int, int) {
	if at > len(p.text) {
		at = len(p.text)
	}
	before := p.text[:at]
	line := strings.Count(before, "\n") + 1
	col := 1
	if idx := strings.LastIndexByte(before, '\n'); idx >= 0 {
		col = utf8.RuneCountInString(before[idx+1:]) + 1
	} else {
		col = utf8.RuneCountInString(before) + 1
	}
	return line, col
}

func (p *tomlParser) syntaxErr(at int, msg string) error {
	l, c := p.lineCol(at)
	return &tomlSyntaxError{line: l, col: c, msg: msg}
}

func (p *tomlParser) skipSpaces() {
	for p.pos < len(p.text) && (p.text[p.pos] == ' ' || p.text[p.pos] == '\t') {
		p.pos++
	}
}

func (p *tomlParser) skipComment() {
	if p.pos < len(p.text) && p.text[p.pos] == '#' {
		for p.pos < len(p.text) && p.text[p.pos] != '\n' {
			p.pos++
		}
	}
}

func (p *tomlParser) skipWSAndComments() {
	for p.pos < len(p.text) {
		switch p.text[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		case '#':
			p.skipComment()
		default:
			return
		}
	}
}

func (p *tomlParser) consumeEOL() error {
	p.skipSpaces()
	if p.pos < len(p.text) && p.text[p.pos] == '#' {
		p.skipComment()
	}
	if p.pos >= len(p.text) {
		return nil
	}
	if p.text[p.pos] == '\r' && p.pos+1 < len(p.text) && p.text[p.pos+1] == '\n' {
		p.pos += 2
		return nil
	}
	if p.text[p.pos] == '\n' {
		p.pos++
		return nil
	}
	return p.syntaxErr(p.pos, "")
}

func (p *tomlParser) parse() (*tomlTableMap, error) {
	root := newTOMLTable()
	cur := root
	explicit := make(map[string]bool)

	for p.pos < len(p.text) {
		p.skipSpaces()
		if p.pos >= len(p.text) {
			break
		}
		c := p.text[p.pos]
		if c == '\n' || c == '\r' || c == '#' {
			if eolErr := p.consumeEOL(); eolErr != nil {
				return nil, eolErr
			}
			continue
		}
		if c == '[' {
			start := p.pos
			isArray := false
			p.pos++
			if p.pos < len(p.text) && p.text[p.pos] == '[' {
				isArray = true
				p.pos++
			}
			path, err := p.parseKeyPath()
			if err != nil {
				return nil, err
			}
			p.skipSpaces()
			if isArray {
				if p.pos+1 >= len(p.text) || p.text[p.pos] != ']' || p.text[p.pos+1] != ']' {
					return nil, p.syntaxErr(p.pos, "")
				}
				p.pos += 2
			} else {
				if p.pos >= len(p.text) || p.text[p.pos] != ']' {
					return nil, p.syntaxErr(p.pos, "")
				}
				p.pos++
			}
			if eolErr := p.consumeEOL(); eolErr != nil {
				return nil, eolErr
			}
			target, err := navigateTOMLHeader(root, path, isArray, explicit)
			if err != nil {
				return nil, p.syntaxErr(start, err.Error())
			}
			cur = target
			continue
		}

		start := p.pos
		path, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipSpaces()
		if p.pos >= len(p.text) || p.text[p.pos] != '=' {
			return nil, p.syntaxErr(p.pos, "")
		}
		p.pos++
		p.skipSpaces()
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		if err := p.consumeEOL(); err != nil {
			return nil, err
		}
		if err := setTOMLPath(cur, path, val); err != nil {
			return nil, p.syntaxErr(start, err.Error())
		}
	}
	return root, nil
}

func navigateTOMLHeader(root *tomlTableMap, path []string, isArray bool, explicit map[string]bool) (*tomlTableMap, error) {
	if len(path) == 0 {
		return nil, fmt.Errorf("empty table header")
	}
	cur := root
	for i := 0; i < len(path)-1; i++ {
		seg := path[i]
		v, ok := cur.get(seg)
		if !ok {
			sub := newTOMLTable()
			cur.set(seg, tomlValue{kind: tomlTable, table: sub})
			cur = sub
			continue
		}
		switch v.kind {
		case tomlTable:
			cur = v.table
		case tomlArray:
			if len(v.arr) == 0 || v.arr[len(v.arr)-1].kind != tomlTable {
				return nil, fmt.Errorf("cannot traverse non-table array %q", seg)
			}
			cur = v.arr[len(v.arr)-1].table
		case tomlString, tomlBool, tomlInt, tomlFloat, tomlDatetime:
			return nil, fmt.Errorf("key %q is already defined as a scalar", seg)
		}
	}
	last := path[len(path)-1]
	fullKey := strings.Join(path, "\x00")
	if isArray {
		newElem := newTOMLTable()
		v, ok := cur.get(last)
		if !ok {
			cur.set(last, tomlValue{kind: tomlArray, arr: []tomlValue{{kind: tomlTable, table: newElem}}})
			return newElem, nil
		}
		if v.kind != tomlArray {
			return nil, fmt.Errorf("key %q is not an array of tables", last)
		}
		v.arr = append(v.arr, tomlValue{kind: tomlTable, table: newElem})
		cur.set(last, v)
		return newElem, nil
	}
	if explicit[fullKey] {
		return nil, fmt.Errorf("duplicate table %q", strings.Join(path, "."))
	}
	explicit[fullKey] = true
	v, ok := cur.get(last)
	if !ok {
		sub := newTOMLTable()
		cur.set(last, tomlValue{kind: tomlTable, table: sub})
		return sub, nil
	}
	if v.kind != tomlTable || v.table == nil {
		return nil, fmt.Errorf("key %q is already defined", last)
	}
	return v.table, nil
}

func setTOMLPath(cur *tomlTableMap, path []string, val tomlValue) error {
	for i := 0; i < len(path)-1; i++ {
		seg := path[i]
		v, ok := cur.get(seg)
		if !ok {
			sub := newTOMLTable()
			cur.set(seg, tomlValue{kind: tomlTable, table: sub})
			cur = sub
			continue
		}
		if v.kind != tomlTable || v.table == nil {
			return fmt.Errorf("key %q is not a table", seg)
		}
		cur = v.table
	}
	last := path[len(path)-1]
	if cur.has(last) {
		return fmt.Errorf("duplicate key %q", last)
	}
	cur.set(last, val)
	return nil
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
		if len(parts) > maxTOMLDepth {
			return nil, p.syntaxErr(p.pos, "TOML nesting too deep")
		}
		p.skipSpaces()
		if p.pos < len(p.text) && p.text[p.pos] == '.' {
			p.pos++
			continue
		}
		break
	}
	return parts, nil
}

func (p *tomlParser) parseKeySegment() (string, error) {
	if p.pos >= len(p.text) {
		return "", p.syntaxErr(p.pos, "")
	}
	switch p.text[p.pos] {
	case '"':
		return p.parseBasicString()
	case '\'':
		return p.parseLiteralString()
	default:
		start := p.pos
		for p.pos < len(p.text) {
			b := p.text[p.pos]
			if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-' {
				p.pos++
				continue
			}
			break
		}
		if p.pos == start {
			return "", p.syntaxErr(p.pos, "")
		}
		return p.text[start:p.pos], nil
	}
}

func (p *tomlParser) parseValue() (tomlValue, error) {
	if p.pos >= len(p.text) {
		return tomlValue{}, p.syntaxErr(p.pos, "")
	}
	start := p.pos
	switch p.text[p.pos] {
	case '"':
		if strings.HasPrefix(p.text[p.pos:], `"""`) {
			s, err := p.parseMultilineBasicString()
			if err != nil {
				return tomlValue{}, err
			}
			return tomlValue{kind: tomlString, str: s, raw: p.text[start:p.pos]}, nil
		}
		s, err := p.parseBasicString()
		if err != nil {
			return tomlValue{}, err
		}
		return tomlValue{kind: tomlString, str: s, raw: p.text[start:p.pos]}, nil
	case '\'':
		if strings.HasPrefix(p.text[p.pos:], `'''`) {
			s, err := p.parseMultilineLiteralString()
			if err != nil {
				return tomlValue{}, err
			}
			return tomlValue{kind: tomlString, str: s, raw: p.text[start:p.pos]}, nil
		}
		s, err := p.parseLiteralString()
		if err != nil {
			return tomlValue{}, err
		}
		return tomlValue{kind: tomlString, str: s, raw: p.text[start:p.pos]}, nil
	case '[':
		return p.parseArray()
	case '{':
		return p.parseInlineTable()
	default:
		return p.parseBareValue()
	}
}

func (p *tomlParser) parseBasicString() (string, error) {
	p.pos++ // opening '"'
	var out strings.Builder
	for p.pos < len(p.text) {
		c := p.text[p.pos]
		if c == '"' {
			p.pos++
			return out.String(), nil
		}
		if c == '\n' || c == '\r' || (c < 0x20 && c != '\t') || c == 0x7f {
			return "", p.syntaxErr(p.pos, "")
		}
		if c == '\\' {
			p.pos++
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			out.WriteRune(r)
			continue
		}
		r, size := utf8.DecodeRuneInString(p.text[p.pos:])
		out.WriteRune(r)
		p.pos += size
	}
	return "", p.syntaxErr(p.pos, "")
}

func (p *tomlParser) parseMultilineBasicString() (string, error) {
	p.pos += 3
	if strings.HasPrefix(p.text[p.pos:], "\r\n") {
		p.pos += 2
	} else if strings.HasPrefix(p.text[p.pos:], "\n") {
		p.pos++
	}
	var out strings.Builder
	for p.pos < len(p.text) {
		if strings.HasPrefix(p.text[p.pos:], `"""`) {
			q := 0
			for p.pos+q < len(p.text) && p.text[p.pos+q] == '"' {
				q++
			}
			if q > 5 {
				return "", p.syntaxErr(p.pos, "")
			}
			for range q - 3 {
				out.WriteByte('"')
			}
			p.pos += q
			return out.String(), nil
		}
		c := p.text[p.pos]
		if c == '\\' {
			p.pos++
			ws := p.pos
			for ws < len(p.text) && (p.text[ws] == ' ' || p.text[ws] == '\t') {
				ws++
			}
			if ws < len(p.text) && (p.text[ws] == '\n' || p.text[ws] == '\r') {
				p.pos = ws
				for p.pos < len(p.text) && (p.text[p.pos] == ' ' || p.text[p.pos] == '\t' || p.text[p.pos] == '\n' || p.text[p.pos] == '\r') {
					p.pos++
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
		r, size := utf8.DecodeRuneInString(p.text[p.pos:])
		out.WriteRune(r)
		p.pos += size
	}
	return "", p.syntaxErr(p.pos, "")
}

func (p *tomlParser) parseLiteralString() (string, error) {
	p.pos++ // opening '\''
	start := p.pos
	for p.pos < len(p.text) {
		c := p.text[p.pos]
		if c == '\'' {
			s := p.text[start:p.pos]
			p.pos++
			return s, nil
		}
		if c == '\n' || c == '\r' || (c < 0x20 && c != '\t') || c == 0x7f {
			return "", p.syntaxErr(p.pos, "")
		}
		p.pos++
	}
	return "", p.syntaxErr(p.pos, "")
}

func (p *tomlParser) parseMultilineLiteralString() (string, error) {
	p.pos += 3
	if strings.HasPrefix(p.text[p.pos:], "\r\n") {
		p.pos += 2
	} else if strings.HasPrefix(p.text[p.pos:], "\n") {
		p.pos++
	}
	var out strings.Builder
	for p.pos < len(p.text) {
		if strings.HasPrefix(p.text[p.pos:], `'''`) {
			q := 0
			for p.pos+q < len(p.text) && p.text[p.pos+q] == '\'' {
				q++
			}
			if q > 5 {
				return "", p.syntaxErr(p.pos, "")
			}
			for range q - 3 {
				out.WriteByte('\'')
			}
			p.pos += q
			return out.String(), nil
		}
		r, size := utf8.DecodeRuneInString(p.text[p.pos:])
		out.WriteRune(r)
		p.pos += size
	}
	return "", p.syntaxErr(p.pos, "")
}

func (p *tomlParser) parseEscape() (rune, error) {
	if p.pos >= len(p.text) {
		return 0, p.syntaxErr(p.pos, "")
	}
	esc := p.text[p.pos]
	p.pos++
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
		return p.parseHexRune(4)
	case 'U':
		return p.parseHexRune(8)
	default:
		return 0, p.syntaxErr(p.pos-1, "")
	}
}

func (p *tomlParser) parseHexRune(n int) (rune, error) {
	if p.pos+n > len(p.text) {
		return 0, p.syntaxErr(p.pos, "")
	}
	raw := p.text[p.pos : p.pos+n]
	v, err := strconv.ParseUint(raw, 16, 32)
	if err != nil || v > math.MaxInt32 {
		return 0, p.syntaxErr(p.pos, "")
	}
	r := rune(v)
	if !utf8.ValidRune(r) {
		return 0, p.syntaxErr(p.pos, "")
	}
	p.pos += n
	return r, nil
}

func (p *tomlParser) parseArray() (tomlValue, error) {
	if p.depth >= maxTOMLDepth {
		return tomlValue{}, p.syntaxErr(p.pos, "TOML nesting too deep")
	}
	p.depth++
	defer func() { p.depth-- }()
	start := p.pos
	p.pos++ // '['
	var items []tomlValue
	for {
		p.skipWSAndComments()
		if p.pos >= len(p.text) {
			return tomlValue{}, p.syntaxErr(p.pos, "")
		}
		if p.text[p.pos] == ']' {
			p.pos++
			return tomlValue{kind: tomlArray, arr: items, raw: p.text[start:p.pos]}, nil
		}
		v, err := p.parseValue()
		if err != nil {
			return tomlValue{}, err
		}
		items = append(items, v)
		p.skipWSAndComments()
		if p.pos >= len(p.text) {
			return tomlValue{}, p.syntaxErr(p.pos, "")
		}
		if p.text[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.text[p.pos] == ']' {
			p.pos++
			return tomlValue{kind: tomlArray, arr: items, raw: p.text[start:p.pos]}, nil
		}
		return tomlValue{}, p.syntaxErr(p.pos, "")
	}
}

func (p *tomlParser) parseInlineTable() (tomlValue, error) {
	if p.depth >= maxTOMLDepth {
		return tomlValue{}, p.syntaxErr(p.pos, "TOML nesting too deep")
	}
	p.depth++
	defer func() { p.depth-- }()
	start := p.pos
	p.pos++ // '{'
	tbl := newTOMLTable()
	for {
		p.skipSpaces()
		if p.pos >= len(p.text) {
			return tomlValue{}, p.syntaxErr(p.pos, "")
		}
		if p.text[p.pos] == '}' {
			p.pos++
			return tomlValue{kind: tomlTable, table: tbl, raw: p.text[start:p.pos]}, nil
		}
		keyStart := p.pos
		path, err := p.parseKeyPath()
		if err != nil {
			return tomlValue{}, err
		}
		p.skipSpaces()
		if p.pos >= len(p.text) || p.text[p.pos] != '=' {
			return tomlValue{}, p.syntaxErr(p.pos, "")
		}
		p.pos++
		p.skipSpaces()
		v, err := p.parseValue()
		if err != nil {
			return tomlValue{}, err
		}
		if err := setTOMLPath(tbl, path, v); err != nil {
			return tomlValue{}, p.syntaxErr(keyStart, err.Error())
		}
		p.skipSpaces()
		if p.pos >= len(p.text) {
			return tomlValue{}, p.syntaxErr(p.pos, "")
		}
		if p.text[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.text[p.pos] == '}' {
			p.pos++
			return tomlValue{kind: tomlTable, table: tbl, raw: p.text[start:p.pos]}, nil
		}
		return tomlValue{}, p.syntaxErr(p.pos, "")
	}
}

func (p *tomlParser) parseBareValue() (tomlValue, error) {
	start := p.pos
	for p.pos < len(p.text) {
		c := p.text[p.pos]
		if c == '\n' || c == '\r' || c == '#' || c == ',' || c == ']' || c == '}' {
			break
		}
		p.pos++
	}
	raw := strings.TrimSpace(p.text[start:p.pos])
	if raw == "" {
		return tomlValue{}, p.syntaxErr(start, "")
	}
	switch raw {
	case "true":
		return tomlValue{kind: tomlBool, boolVal: true, raw: raw}, nil
	case "false":
		return tomlValue{kind: tomlBool, boolVal: false, raw: raw}, nil
	}
	if looksLikeTOMLDatetime(raw) {
		return tomlValue{kind: tomlDatetime, raw: raw}, nil
	}
	cleanNum := strings.ReplaceAll(raw, "_", "")
	if strings.HasPrefix(cleanNum, "0x") || strings.HasPrefix(cleanNum, "0o") || strings.HasPrefix(cleanNum, "0b") {
		n, err := strconv.ParseInt(cleanNum, 0, 64)
		if err == nil {
			return tomlValue{kind: tomlInt, intVal: n, raw: raw}, nil
		}
	}
	if !strings.ContainsAny(cleanNum, ".eE") {
		if n, err := strconv.ParseInt(cleanNum, 10, 64); err == nil {
			return tomlValue{kind: tomlInt, intVal: n, raw: raw}, nil
		}
	}
	if f, err := strconv.ParseFloat(cleanNum, 64); err == nil {
		return tomlValue{kind: tomlFloat, floatVal: f, raw: raw}, nil
	}
	return tomlValue{}, p.syntaxErr(start, "")
}

func looksLikeTOMLDatetime(s string) bool {
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' && isASCIIDigit(s[0]) && isASCIIDigit(s[9]) {
		return true
	}
	if len(s) >= 8 && s[2] == ':' && s[5] == ':' && isASCIIDigit(s[0]) && isASCIIDigit(s[7]) {
		return true
	}
	return false
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isTOMLBareKey(k string) bool {
	if k == "" {
		return false
	}
	for i := range len(k) {
		b := k[i]
		ok := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
		if !ok {
			return false
		}
	}
	return true
}

func formatTOMLKey(k string) string {
	if isTOMLBareKey(k) {
		return k
	}
	return formatTOMLBasicString(k)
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
				const hexDigits = "0123456789ABCDEF"
				b.WriteString(`\u00`)
				b.WriteByte(hexDigits[c>>4])
				b.WriteByte(hexDigits[c&0xf])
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

func formatTOMLValue(v tomlValue) string {
	switch v.kind {
	case tomlString:
		return formatTOMLBasicString(v.str)
	case tomlBool:
		if v.boolVal {
			return "true"
		}
		return "false"
	case tomlInt:
		return strconv.FormatInt(v.intVal, 10)
	case tomlFloat, tomlDatetime:
		return v.raw
	case tomlArray:
		var b strings.Builder
		b.WriteByte('[')
		for i, elem := range v.arr {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(formatTOMLValue(elem))
		}
		b.WriteByte(']')
		return b.String()
	case tomlTable:
		if v.table == nil || len(v.table.keys) == 0 {
			return "{}"
		}
		var b strings.Builder
		b.WriteString("{ ")
		for i, k := range v.table.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(formatTOMLKey(k))
			b.WriteString(" = ")
			b.WriteString(formatTOMLValue(v.table.vals[k]))
		}
		b.WriteString(" }")
		return b.String()
	}
	return ""
}

func tomlStr(s string) tomlValue {
	return tomlValue{kind: tomlString, str: s}
}

func tomlStrArray(items []string) tomlValue {
	arr := make([]tomlValue, len(items))
	for i, s := range items {
		arr[i] = tomlStr(s)
	}
	return tomlValue{kind: tomlArray, arr: arr}
}
