package harness

import (
	"strings"
	"unicode/utf8"
)

// maxJSONDepth caps JSON and JSONC nesting depth so hostile inputs cannot exhaust the stack.
const maxJSONDepth = 128

type jsoncKind int

const (
	jsoncObject jsoncKind = iota
	jsoncArray
	jsoncString
	jsoncOther
)

type jsoncValue struct {
	end  int
	kind jsoncKind
	obj  *jsoncObj
	str  string
}

type jsoncObj struct {
	open    int
	close   int
	members []jsoncMember
}

type jsoncMember struct {
	key       string
	start     int
	value     jsoncValue
	comma     int
	hasComma  bool
	noteStart int
	noteEnd   int
	hasNote   bool
}

func (v *jsoncValue) asObject() *jsoncObj {
	if v == nil || v.kind != jsoncObject {
		return nil
	}
	return v.obj
}

func (v *jsoncValue) asArray() *jsoncObj {
	if v == nil || v.kind != jsoncArray {
		return nil
	}
	return v.obj
}

func (v *jsoncValue) asStr() (string, bool) {
	if v == nil || v.kind != jsoncString {
		return "", false
	}
	return v.str, true
}

func (o *jsoncObj) get(key string) *jsoncMember {
	for i := len(o.members) - 1; i >= 0; i-- {
		if o.members[i].key == key {
			return &o.members[i]
		}
	}
	return nil
}

func (o *jsoncObj) position(key string) (int, bool) {
	for i := len(o.members) - 1; i >= 0; i-- {
		if o.members[i].key == key {
			return i, true
		}
	}
	return -1, false
}

func (o *jsoncObj) isBare(text string) bool {
	return len(o.members) == 0 && strings.TrimSpace(text[o.open+1:o.close]) == ""
}

func (m *jsoncMember) end() int {
	e := m.value.end
	if m.hasComma && m.comma+1 > e {
		e = m.comma + 1
	}
	if m.hasNote && m.noteEnd > e {
		e = m.noteEnd
	}
	return e
}

func (m *jsoncMember) note(text string) (string, bool) {
	if !m.hasNote {
		return "", false
	}
	return strings.TrimRight(text[m.noteStart:m.noteEnd], " \t\r\n"), true
}

// StripJSONC converts JSONC text into strict JSON by stripping // and /* */ comments
// and trailing commas while stepping whole UTF-8 runes inside strings.
func StripJSONC(text string) string {
	b := text
	var out strings.Builder
	out.Grow(len(text))
	i := 0
	inString := false
	for i < len(b) {
		c := b[i]
		if inString {
			if c == '\\' && i+1 < len(b) {
				_, nextSize := utf8.DecodeRuneInString(b[i+1:])
				if nextSize == 0 {
					nextSize = 1
				}
				out.WriteString(b[i : i+1+nextSize])
				i += 1 + nextSize
				continue
			}
			if c == '"' {
				inString = false
			}
			r, size := utf8.DecodeRuneInString(b[i:])
			if size == 0 {
				out.WriteByte(' ')
				i++
			} else {
				out.WriteRune(r)
				i += size
			}
			continue
		}
		switch {
		case c == '"':
			inString = true
			out.WriteByte('"')
			i++
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			for i < len(b) && b[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			i += 2
			for i+1 < len(b) && (b[i] != '*' || b[i+1] != '/') {
				i++
			}
			i += 2
			out.WriteByte(' ')
		case c == ',':
			rest := strings.TrimLeft(b[i+1:], " \t\n\r\f\v")
			for {
				if after, ok := strings.CutPrefix(rest, "//"); ok {
					if _, next, hasNL := strings.Cut(after, "\n"); hasNL {
						rest = strings.TrimLeft(next, " \t\n\r\f\v")
					} else {
						rest = ""
					}
				} else if after, ok := strings.CutPrefix(rest, "/*"); ok {
					if _, next, hasEnd := strings.Cut(after, "*/"); hasEnd {
						rest = strings.TrimLeft(next, " \t\n\r\f\v")
					} else {
						rest = ""
					}
				} else {
					break
				}
			}
			if !strings.HasPrefix(rest, "}") && !strings.HasPrefix(rest, "]") {
				out.WriteByte(',')
			}
			i++
		default:
			r, size := utf8.DecodeRuneInString(b[i:])
			if size == 0 {
				out.WriteByte(' ')
				i++
			} else {
				out.WriteRune(r)
				i += size
			}
		}
	}
	return out.String()
}

// JSONCToValue parses JSONC text and returns its ordered JSONValue.
func JSONCToValue(text string) (*JSONValue, error) {
	if _, err := parseJSONC(text); err != nil {
		return nil, err
	}
	return ParseStrictJSON([]byte(StripJSONC(text)))
}

func jsoncValueOf(text string, start int, v *jsoncValue) *JSONValue {
	parsed, err := ParseStrictJSON([]byte(StripJSONC(text[start:v.end])))
	if err != nil {
		return nil
	}
	return parsed
}

func parseJSONC(text string) (*jsoncValue, error) {
	p := &jsoncParser{text: text}
	if err := p.trivia(); err != nil {
		return nil, err
	}
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	if err := p.trivia(); err != nil {
		return nil, err
	}
	if p.i != len(p.text) {
		return nil, p.err("the end of the file")
	}
	return &v, nil
}

type jsoncParser struct {
	text  string
	i     int
	depth int
}

func lineColAt(text string, pos int) (int, int) {
	if pos > len(text) {
		pos = len(text)
	}
	if pos < len(text) {
		for pos > 0 && !utf8.RuneStart(text[pos]) {
			pos--
		}
	}
	before := text[:pos]
	line := strings.Count(before, "\n") + 1
	lastNL := strings.LastIndexByte(before, '\n')
	var linePart string
	if lastNL < 0 {
		linePart = before
	} else {
		linePart = before[lastNL+1:]
	}
	col := utf8.RuneCountInString(linePart) + 1
	return line, col
}

func (p *jsoncParser) err(expected string) *FormatError {
	line, col := lineColAt(p.text, p.i)
	return invalidJSONCErr(line, col, expected)
}

func (p *jsoncParser) peek() (byte, bool) {
	if p.i >= len(p.text) {
		return 0, false
	}
	return p.text[p.i], true
}

func (p *jsoncParser) trivia() error {
	for {
		c, ok := p.peek()
		if !ok {
			return nil
		}
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			p.i++
		case c == '/' && p.i+1 < len(p.text) && p.text[p.i+1] == '/':
			for p.i < len(p.text) && p.text[p.i] != '\n' {
				p.i++
			}
		case c == '/' && p.i+1 < len(p.text) && p.text[p.i+1] == '*':
			from := p.i + 2
			at := strings.Index(p.text[from:], "*/")
			if at < 0 {
				return p.err("the end of a /* comment */")
			}
			p.i = from + at + 2
		default:
			return nil
		}
	}
}

func (p *jsoncParser) enter() error {
	p.depth++
	if p.depth > maxJSONDepth {
		return p.err("nesting no deeper than 128")
	}
	return nil
}

func (p *jsoncParser) value() (jsoncValue, error) {
	c, ok := p.peek()
	if !ok {
		return jsoncValue{}, p.err("a value")
	}
	switch c {
	case '{':
		obj, err := p.object()
		if err != nil {
			return jsoncValue{}, err
		}
		return jsoncValue{end: p.i, kind: jsoncObject, obj: obj}, nil
	case '[':
		arr, err := p.array()
		if err != nil {
			return jsoncValue{}, err
		}
		return jsoncValue{end: p.i, kind: jsoncArray, obj: arr}, nil
	case '"':
		s, err := p.stringVal()
		if err != nil {
			return jsoncValue{}, err
		}
		return jsoncValue{end: p.i, kind: jsoncString, str: s}, nil
	case 't':
		if err := p.literal("true"); err != nil {
			return jsoncValue{}, err
		}
		return jsoncValue{end: p.i, kind: jsoncOther}, nil
	case 'f':
		if err := p.literal("false"); err != nil {
			return jsoncValue{}, err
		}
		return jsoncValue{end: p.i, kind: jsoncOther}, nil
	case 'n':
		if err := p.literal("null"); err != nil {
			return jsoncValue{}, err
		}
		return jsoncValue{end: p.i, kind: jsoncOther}, nil
	default:
		if c == '-' || (c >= '0' && c <= '9') {
			if err := p.number(); err != nil {
				return jsoncValue{}, err
			}
			return jsoncValue{end: p.i, kind: jsoncOther}, nil
		}
		return jsoncValue{}, p.err("a value")
	}
}

func (p *jsoncParser) object() (*jsoncObj, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	openPos := p.i
	p.i++
	var members []jsoncMember
	for {
		if err := p.trivia(); err != nil {
			return nil, err
		}
		c, ok := p.peek()
		if ok && c == '}' {
			break
		}
		if !ok || c != '"' {
			return nil, p.err("a key in quotes or '}'")
		}
		start := p.i
		key, err := p.stringVal()
		if err != nil {
			return nil, err
		}
		if errT := p.trivia(); errT != nil {
			return nil, errT
		}
		c, ok = p.peek()
		if !ok || c != ':' {
			return nil, p.err("':'")
		}
		p.i++
		if errT := p.trivia(); errT != nil {
			return nil, errT
		}
		val, err := p.value()
		if err != nil {
			return nil, err
		}
		after := p.i
		if err := p.trivia(); err != nil {
			return nil, err
		}
		c, ok = p.peek()
		hasComma := ok && c == ','
		commaPos := 0
		if hasComma {
			commaPos = p.i
		}
		ns, ne, hasNote := sameLineNote(p.text, after)
		members = append(members, jsoncMember{
			key:       key,
			start:     start,
			value:     val,
			comma:     commaPos,
			hasComma:  hasComma,
			noteStart: ns,
			noteEnd:   ne,
			hasNote:   hasNote,
		})
		if hasComma {
			p.i++
			continue
		}
		if ok && c == '}' {
			break
		}
		return nil, p.err("',' or '}'")
	}
	closePos := p.i
	p.i++
	p.depth--
	return &jsoncObj{open: openPos, close: closePos, members: members}, nil
}

func (p *jsoncParser) array() (*jsoncObj, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	openPos := p.i
	p.i++
	var members []jsoncMember
	for {
		if err := p.trivia(); err != nil {
			return nil, err
		}
		c, ok := p.peek()
		if ok && c == ']' {
			break
		}
		start := p.i
		val, err := p.value()
		if err != nil {
			return nil, err
		}
		after := p.i
		if err := p.trivia(); err != nil {
			return nil, err
		}
		c, ok = p.peek()
		hasComma := ok && c == ','
		commaPos := 0
		if hasComma {
			commaPos = p.i
		}
		ns, ne, hasNote := sameLineNote(p.text, after)
		members = append(members, jsoncMember{
			start:     start,
			value:     val,
			comma:     commaPos,
			hasComma:  hasComma,
			noteStart: ns,
			noteEnd:   ne,
			hasNote:   hasNote,
		})
		if hasComma {
			p.i++
			continue
		}
		if ok && c == ']' {
			break
		}
		return nil, p.err("',' or ']'")
	}
	closePos := p.i
	p.i++
	p.depth--
	return &jsoncObj{open: openPos, close: closePos, members: members}, nil
}

func (p *jsoncParser) literal(word string) error {
	if strings.HasPrefix(p.text[p.i:], word) {
		p.i += len(word)
		return nil
	}
	return p.err("a value")
}

func (p *jsoncParser) digits() int {
	from := p.i
	for p.i < len(p.text) && p.text[p.i] >= '0' && p.text[p.i] <= '9' {
		p.i++
	}
	return p.i - from
}

func (p *jsoncParser) number() error {
	if c, ok := p.peek(); ok && c == '-' {
		p.i++
	}
	c, ok := p.peek()
	if !ok {
		return p.err("a digit")
	}
	switch {
	case c == '0':
		p.i++
	case c >= '1' && c <= '9':
		p.digits()
	default:
		return p.err("a digit")
	}
	if c2, ok2 := p.peek(); ok2 && c2 == '.' {
		p.i++
		if p.digits() == 0 {
			return p.err("a digit")
		}
	}
	if c3, ok3 := p.peek(); ok3 && (c3 == 'e' || c3 == 'E') {
		p.i++
		if c4, ok4 := p.peek(); ok4 && (c4 == '+' || c4 == '-') {
			p.i++
		}
		if p.digits() == 0 {
			return p.err("a digit")
		}
	}
	return nil
}

func (p *jsoncParser) hex4() (uint32, error) {
	if p.i+4 > len(p.text) {
		return 0, p.err("four hex digits")
	}
	digits := p.text[p.i : p.i+4]
	var val uint32
	for i := range 4 {
		b := digits[i]
		var nibble uint32
		switch {
		case b >= '0' && b <= '9':
			nibble = uint32(b - '0')
		case b >= 'a' && b <= 'f':
			nibble = uint32(b-'a') + 10
		case b >= 'A' && b <= 'F':
			nibble = uint32(b-'A') + 10
		default:
			return 0, p.err("four hex digits")
		}
		val = (val << 4) | nibble
	}
	p.i += 4
	return val, nil
}

func (p *jsoncParser) stringVal() (string, error) {
	p.i++ // '"'
	var out strings.Builder
	for {
		run := p.i
		for p.i < len(p.text) {
			b := p.text[p.i]
			if b == '"' || b == '\\' || b < 0x20 {
				break
			}
			p.i++
		}
		out.WriteString(p.text[run:p.i])
		c, ok := p.peek()
		if !ok {
			return "", p.err("the end of the string")
		}
		if c == '"' {
			p.i++
			return out.String(), nil
		}
		if c == '\\' {
			p.i++
			esc, okEsc := p.peek()
			if !okEsc {
				return "", p.err("an escape such as \\n")
			}
			switch esc {
			case '"':
				out.WriteByte('"')
				p.i++
			case '\\':
				out.WriteByte('\\')
				p.i++
			case '/':
				out.WriteByte('/')
				p.i++
			case 'b':
				out.WriteByte('\b')
				p.i++
			case 'f':
				out.WriteByte('\f')
				p.i++
			case 'n':
				out.WriteByte('\n')
				p.i++
			case 'r':
				out.WriteByte('\r')
				p.i++
			case 't':
				out.WriteByte('\t')
				p.i++
			case 'u':
				p.i++
				r, err := p.unicodeEscape()
				if err != nil {
					return "", err
				}
				out.WriteRune(r)
			default:
				return "", p.err("an escape such as \\n")
			}
			continue
		}
		return "", p.err("the end of the string")
	}
}

func (p *jsoncParser) unicodeEscape() (rune, error) {
	hi, err := p.hex4()
	if err != nil {
		return 0, err
	}
	if hi >= 0xD800 && hi < 0xDC00 {
		if !strings.HasPrefix(p.text[p.i:], `\u`) {
			return 0, p.err("the second half of a surrogate pair")
		}
		p.i += 2
		lo, errLo := p.hex4()
		if errLo != nil {
			return 0, errLo
		}
		if lo < 0xDC00 || lo >= 0xE000 {
			return 0, p.err("the second half of a surrogate pair")
		}
		return rune(0x10000 + ((hi - 0xD800) << 10) + (lo - 0xDC00)), nil
	}
	if hi >= 0xDC00 && hi < 0xE000 {
		return 0, p.err("a character, not half a surrogate pair")
	}
	return rune(hi), nil // #nosec G115 -- hi is 4 hex digits (0..0xFFFF)
}

func sameLineNote(text string, from int) (int, int, bool) {
	rest := text[from:]
	skipped := len(rest) - len(strings.TrimLeft(rest, " \t"))
	at := from + skipped
	if strings.HasPrefix(text[at:], ",") {
		at++
		rest2 := text[at:]
		at += len(rest2) - len(strings.TrimLeft(rest2, " \t"))
	}
	if strings.HasPrefix(text[at:], "//") {
		return at, lineEnd(text, at), true
	}
	return 0, 0, false
}

func lineStart(text string, at int) int {
	nl := strings.LastIndexByte(text[:at], '\n')
	if nl < 0 {
		return 0
	}
	return nl + 1
}

func lineEnd(text string, at int) int {
	nl := strings.IndexByte(text[at:], '\n')
	var end int
	if nl < 0 {
		end = len(text)
	} else {
		end = at + nl
	}
	if end > at && text[end-1] == '\r' {
		return end - 1
	}
	return end
}

func indentOf(text string, at int) string {
	line := text[lineStart(text, at):]
	return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
}

func jsoncIndentUnit(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		w := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		if w != "" {
			if strings.HasPrefix(w, "\t") {
				return "\t"
			}
			n := len(w)
			if n < 1 {
				n = 1
			}
			if n > 8 {
				n = 8
			}
			return strings.Repeat(" ", n)
		}
	}
	return "  "
}

func jsoncEOL(text string) string {
	if strings.Contains(text, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func jsoncRemoveMember(text string, obj *jsoncObj, index int) string {
	m := &obj.members[index]
	start := m.start
	end := m.end()
	ls := lineStart(text, start)
	le := lineEnd(text, end)
	wholeLine := strings.TrimSpace(text[ls:start]) == "" && strings.TrimSpace(text[end:le]) == ""
	if wholeLine {
		start = ls
		rest := text[le:]
		if strings.HasPrefix(rest, "\r\n") {
			end = le + 2
		} else if strings.HasPrefix(rest, "\n") {
			end = le + 1
		} else {
			end = le
		}
	} else {
		rest := text[end:]
		end += len(rest) - len(strings.TrimLeft(rest, " \t"))
	}

	var out strings.Builder
	out.Grow(len(text))
	if !m.hasComma && index+1 == len(obj.members) && index > 0 && obj.members[index-1].hasComma {
		c := obj.members[index-1].comma
		out.WriteString(text[:c])
		between := text[c+1 : start]
		if wholeLine {
			out.WriteString(between)
		} else {
			out.WriteString(strings.TrimRight(between, " \t"))
		}
	} else {
		out.WriteString(text[:start])
	}
	out.WriteString(text[end:])
	return out.String()
}

type jsoncNewMember struct {
	body    string
	note    string
	hasNote bool
}

func jsoncAppendMembers(text string, obj *jsoncObj, items []jsoncNewMember) string {
	unit := jsoncIndentUnit(text)
	nl := jsoncEOL(text)
	var memberIndent string
	if len(obj.members) == 0 {
		memberIndent = indentOf(text, obj.open) + unit
	} else {
		m := &obj.members[0]
		if strings.TrimSpace(text[lineStart(text, m.start):m.start]) == "" {
			memberIndent = indentOf(text, m.start)
		} else {
			memberIndent = indentOf(text, obj.open) + unit
		}
	}
	var closeIndent string
	if strings.TrimSpace(text[lineStart(text, obj.close):obj.close]) == "" {
		closeIndent = indentOf(text, obj.close)
	} else {
		closeIndent = indentOf(text, obj.open)
	}

	trailing := len(obj.members) > 0 && obj.members[len(obj.members)-1].hasComma
	var block strings.Builder
	for k, item := range items {
		block.WriteString(nl)
		lines := strings.Split(item.body, "\n")
		if len(lines) > 0 {
			block.WriteString(memberIndent)
			block.WriteString(lines[0])
		}
		for _, line := range lines[1:] {
			block.WriteString(nl)
			block.WriteString(memberIndent)
			block.WriteString(line)
		}
		if k+1 < len(items) || trailing {
			block.WriteByte(',')
		}
		if item.hasNote {
			block.WriteByte(' ')
			block.WriteString(item.note)
		}
	}

	var after int
	hasCommaAt := false
	commaAt := 0
	if len(obj.members) > 0 {
		last := &obj.members[len(obj.members)-1]
		after = last.end()
		if !last.hasComma {
			hasCommaAt = true
			commaAt = last.value.end
		}
	} else {
		after = obj.open + 1
	}

	rest := text[after:]
	gap := len(rest) - len(strings.TrimLeft(rest, " \t"))
	atLineEnd := after+gap < len(text) && (text[after+gap] == '\n' || text[after+gap] == '\r')
	insertAt := after
	if atLineEnd {
		insertAt = after + gap
	} else {
		block.WriteString(nl)
		block.WriteString(closeIndent)
	}

	var out strings.Builder
	out.Grow(len(text) + block.Len() + 1)
	if hasCommaAt {
		out.WriteString(text[:commaAt])
		out.WriteByte(',')
		out.WriteString(text[commaAt:insertAt])
	} else {
		out.WriteString(text[:insertAt])
	}
	out.WriteString(block.String())
	out.WriteString(text[insertAt:])
	return out.String()
}

func jsoncMixtapeNote(name string) string {
	return "// mixtape:" + name
}

func jsoncRootObject(parsed *jsoncValue) (*jsoncObj, error) {
	obj := parsed.asObject()
	if obj == nil {
		return nil, shapeErr("the top level", "an object")
	}
	return obj, nil
}

func jsoncChildObject(obj *jsoncObj, key, at string) (int, *jsoncObj, bool, error) {
	idx, ok := obj.position(key)
	if !ok {
		return -1, nil, false, nil
	}
	child := obj.members[idx].value.asObject()
	if child == nil {
		return -1, nil, false, shapeErr(at, "an object")
	}
	return idx, child, true, nil
}

type jsoncPathStep struct {
	index int
	obj   *jsoncObj
}

func jsoncWalkObjects(root *jsoncObj, path []string) ([]jsoncPathStep, error) {
	chain := make([]jsoncPathStep, 0, len(path))
	at := root
	for depth, key := range path {
		shown := strings.Join(path[:depth+1], ".")
		idx, child, ok, err := jsoncChildObject(at, key, shown)
		if err != nil {
			return nil, err
		}
		if !ok || child == nil {
			break
		}
		chain = append(chain, jsoncPathStep{index: idx, obj: child})
		at = child
	}
	return chain, nil
}

func jsoncLoadOrSkeleton(current []byte, skeleton string) (string, error) {
	if len(current) == 0 || isAllASCIIWhitespace(current) {
		return skeleton, nil
	}
	if !utf8.Valid(current) {
		return "", notTextErr()
	}
	return string(current), nil
}

func jsoncLoadOrEmpty(current []byte) (original, text string, blank bool, err error) {
	if current != nil {
		if !utf8.Valid(current) {
			return "", "", false, shapeErr("the file", "UTF-8 text")
		}
		original = string(current)
	}
	blank = strings.TrimSpace(original) == ""
	if blank {
		text = "{}\n"
	} else {
		text = original
	}
	return original, text, blank, nil
}

func jsoncFinishBlankOrBare(original, text string, blank bool) (Change, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return Unchanged(), err
	}
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return Unchanged(), err
	}
	bare := root.isBare(text)
	if (blank && bare) || text == original {
		return Unchanged(), nil
	}
	if bare {
		return RemoveChange(), nil
	}
	return WriteChange([]byte(text)), nil
}

func jsoncPretty(val *JSONValue, unit string) string {
	two := val.EncodePretty()
	lines := strings.Split(two, "\n")
	for i, line := range lines {
		body := strings.TrimLeft(line, " ")
		spaces := len(line) - len(body)
		lines[i] = strings.Repeat(unit, spaces/2) + body
	}
	return strings.Join(lines, "\n")
}

func jsoncPruneEmptyPath(text *string, path []string) error {
	for depth := len(path) - 1; depth >= 0; depth-- {
		parsed, err := parseJSONC(*text)
		if err != nil {
			return err
		}
		root, err := jsoncRootObject(parsed)
		if err != nil {
			return err
		}
		at := root
		var holder *jsoncObj
		holderIdx := -1
		var container *jsoncObj
		for k := 0; k <= depth; k++ {
			idx, ok := at.position(path[k])
			if !ok {
				holder = nil
				break
			}
			val := &at.members[idx].value
			if k == depth {
				c := val.asObject()
				if c == nil {
					c = val.asArray()
				}
				if c != nil {
					holder = at
					holderIdx = idx
					container = c
				}
			} else if nextObj := val.asObject(); nextObj != nil {
				at = nextObj
			} else {
				holder = nil
				break
			}
		}
		if holder != nil && container != nil && container.isBare(*text) {
			*text = jsoncRemoveMember(*text, holder, holderIdx)
		} else {
			break
		}
	}
	return nil
}

func jsoncAppendAtObjectPath(text string, path []string, items []jsoncNewMember) (string, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return "", err
	}
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return "", err
	}
	chain, err := jsoncWalkObjects(root, path)
	if err != nil {
		return "", err
	}
	if len(chain) == len(path) {
		target := root
		if len(chain) > 0 {
			target = chain[len(chain)-1].obj
		}
		return jsoncAppendMembers(text, target, items), nil
	}
	holder := root
	if len(chain) > 0 {
		holder = chain[len(chain)-1].obj
	}
	unit := jsoncIndentUnit(text)
	missing := path[len(chain):]
	innerIndent := strings.Repeat(unit, len(missing))
	lines := make([]string, 0, len(items))
	for k, item := range items {
		comma := ""
		if k+1 < len(items) {
			comma = ","
		}
		bodyLines := strings.Split(item.body, "\n")
		for i, l := range bodyLines {
			bodyLines[i] = innerIndent + l
		}
		entry := strings.Join(bodyLines, "\n") + comma
		if item.hasNote {
			entry += " " + item.note
		}
		lines = append(lines, entry)
	}
	block := strings.Join(lines, "\n")
	for depth := len(missing) - 1; depth >= 0; depth-- {
		indent := strings.Repeat(unit, depth)
		block = indent + quoteJSONString(missing[depth]) + ": {\n" + block + "\n" + indent + "}"
	}
	return jsoncAppendMembers(text, holder, []jsoncNewMember{{body: block}}), nil
}

func jsoncNestedArrayMember(path []string, leafItem, unit string) string {
	key := path[0]
	rest := path[1:]
	if len(rest) == 0 {
		return quoteJSONString(key) + ": [\n" + unit + leafItem + "\n]"
	}
	inner := jsoncNestedArrayMember(rest, leafItem, unit)
	lines := strings.Split(inner, "\n")
	for i, l := range lines {
		lines[i] = unit + l
	}
	return quoteJSONString(key) + ": {\n" + strings.Join(lines, "\n") + "\n}"
}
