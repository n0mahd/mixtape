package harness

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// JSONKind classifies a parsed JSONValue.
type JSONKind int

const (
	// JSONNull is JSON null.
	JSONNull JSONKind = iota
	// JSONBool is JSON true or false.
	JSONBool
	// JSONNumber is a JSON number preserving exact raw representation.
	JSONNumber
	// JSONString is a JSON string.
	JSONString
	// JSONArray is a JSON array.
	JSONArray
	// JSONObject is an order-preserving JSON object.
	JSONObject
)

// JSONMember is one key-value pair inside an OrderedObject.
type JSONMember struct {
	Key   string
	Value *JSONValue
}

// OrderedObject is a JSON object that preserves exact key insertion order,
// matching Rust serde_json's preserve_order (IndexMap) semantics.
type OrderedObject struct {
	Members []JSONMember
}

// NewOrderedObject creates an empty OrderedObject.
func NewOrderedObject() *OrderedObject {
	return &OrderedObject{}
}

// Len returns the number of entries in the object.
func (o *OrderedObject) Len() int {
	if o == nil {
		return 0
	}
	return len(o.Members)
}

// IsEmpty reports whether the object has zero entries.
func (o *OrderedObject) IsEmpty() bool {
	return o.Len() == 0
}

// Get returns the value for key, or nil if absent.
func (o *OrderedObject) Get(key string) *JSONValue {
	if o == nil {
		return nil
	}
	for i := range o.Members {
		if o.Members[i].Key == key {
			return o.Members[i].Value
		}
	}
	return nil
}

// Has reports whether key is present in the object.
func (o *OrderedObject) Has(key string) bool {
	return o.Get(key) != nil
}

// Set updates key in place if it exists, or appends it at the end otherwise.
func (o *OrderedObject) Set(key string, val *JSONValue) {
	for i := range o.Members {
		if o.Members[i].Key == key {
			o.Members[i].Value = val
			return
		}
	}
	o.Members = append(o.Members, JSONMember{Key: key, Value: val})
}

// Delete removes key while preserving the order of remaining keys (matching IndexMap::shift_remove).
func (o *OrderedObject) Delete(key string) (*JSONValue, bool) {
	if o == nil {
		return nil, false
	}
	for i := range o.Members {
		if o.Members[i].Key == key {
			old := o.Members[i].Value
			o.Members = append(o.Members[:i], o.Members[i+1:]...)
			return old, true
		}
	}
	return nil, false
}

// Keys returns the keys in order.
func (o *OrderedObject) Keys() []string {
	if o == nil {
		return nil
	}
	out := make([]string, len(o.Members))
	for i, m := range o.Members {
		out[i] = m.Key
	}
	return out
}

// Clone returns a deep copy of the object.
func (o *OrderedObject) Clone() *OrderedObject {
	if o == nil {
		return nil
	}
	cp := &OrderedObject{Members: make([]JSONMember, len(o.Members))}
	for i, m := range o.Members {
		cp.Members[i] = JSONMember{Key: m.Key, Value: m.Value.Clone()}
	}
	return cp
}

// Equal compares two OrderedObjects by key-value set equality (order-independent,
// matching Rust IndexMap::eq / serde_json::Map::eq).
func (o *OrderedObject) Equal(other *OrderedObject) bool {
	if o == nil && other == nil {
		return true
	}
	if o == nil || other == nil {
		return false
	}
	if len(o.Members) != len(other.Members) {
		return false
	}
	for _, m := range o.Members {
		ov := other.Get(m.Key)
		if ov == nil || !m.Value.Equal(ov) {
			return false
		}
	}
	return true
}

// JSONValue is a pure-Go JSON AST node preserving object key order and exact number syntax.
type JSONValue struct {
	Kind   JSONKind
	Bool   bool
	Num    string
	Str    string
	Array  []*JSONValue
	Object *OrderedObject
}

// JSONNullVal constructs a JSON null value.
func JSONNullVal() *JSONValue {
	return &JSONValue{Kind: JSONNull}
}

// JSONBoolVal constructs a JSON boolean value.
func JSONBoolVal(b bool) *JSONValue {
	return &JSONValue{Kind: JSONBool, Bool: b}
}

// JSONIntVal constructs a JSON signed integer value.
func JSONIntVal(n int64) *JSONValue {
	return &JSONValue{Kind: JSONNumber, Num: strconv.FormatInt(n, 10)}
}

// JSONUintVal constructs a JSON unsigned integer value.
func JSONUintVal(n uint64) *JSONValue {
	return &JSONValue{Kind: JSONNumber, Num: strconv.FormatUint(n, 10)}
}

// JSONStringVal constructs a JSON string value.
func JSONStringVal(s string) *JSONValue {
	return &JSONValue{Kind: JSONString, Str: s}
}

// JSONArrayVal constructs a JSON array value.
func JSONArrayVal(items []*JSONValue) *JSONValue {
	if items == nil {
		items = []*JSONValue{}
	}
	return &JSONValue{Kind: JSONArray, Array: items}
}

// JSONObjectVal constructs a JSON object value.
func JSONObjectVal(obj *OrderedObject) *JSONValue {
	if obj == nil {
		obj = NewOrderedObject()
	}
	return &JSONValue{Kind: JSONObject, Object: obj}
}

// AsString returns the string value if v is a JSONString.
func (v *JSONValue) AsString() (string, bool) {
	if v == nil || v.Kind != JSONString {
		return "", false
	}
	return v.Str, true
}

// AsBool returns the bool value if v is a JSONBool.
func (v *JSONValue) AsBool() (bool, bool) {
	if v == nil || v.Kind != JSONBool {
		return false, false
	}
	return v.Bool, true
}

// AsUint64 returns the uint64 value if v is a non-negative integer JSONNumber without
// a decimal point or exponent (matching serde_json::Value::as_u64).
func (v *JSONValue) AsUint64() (uint64, bool) {
	if v == nil || v.Kind != JSONNumber {
		return 0, false
	}
	if strings.ContainsAny(v.Num, ".-eE") {
		return 0, false
	}
	n, err := strconv.ParseUint(v.Num, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// AsObject returns the OrderedObject if v is a JSONObject.
func (v *JSONValue) AsObject() (*OrderedObject, bool) {
	if v == nil || v.Kind != JSONObject || v.Object == nil {
		return nil, false
	}
	return v.Object, true
}

// AsArray returns the element slice if v is a JSONArray.
func (v *JSONValue) AsArray() ([]*JSONValue, bool) {
	if v == nil || v.Kind != JSONArray {
		return nil, false
	}
	return v.Array, true
}

// Clone returns a deep copy of v.
func (v *JSONValue) Clone() *JSONValue {
	if v == nil {
		return nil
	}
	switch v.Kind {
	case JSONNull:
		return JSONNullVal()
	case JSONBool:
		return JSONBoolVal(v.Bool)
	case JSONNumber:
		return &JSONValue{Kind: JSONNumber, Num: v.Num}
	case JSONString:
		return JSONStringVal(v.Str)
	case JSONArray:
		cp := make([]*JSONValue, len(v.Array))
		for i, elem := range v.Array {
			cp[i] = elem.Clone()
		}
		return &JSONValue{Kind: JSONArray, Array: cp}
	case JSONObject:
		return &JSONValue{Kind: JSONObject, Object: v.Object.Clone()}
	}
	return nil
}

// Equal reports deep equality matching serde_json::Value::eq.
func (v *JSONValue) Equal(other *JSONValue) bool {
	if v == nil && other == nil {
		return true
	}
	if v == nil || other == nil || v.Kind != other.Kind {
		return false
	}
	switch v.Kind {
	case JSONNull:
		return true
	case JSONBool:
		return v.Bool == other.Bool
	case JSONNumber:
		return jsonNumbersEqual(v.Num, other.Num)
	case JSONString:
		return v.Str == other.Str
	case JSONArray:
		if len(v.Array) != len(other.Array) {
			return false
		}
		for i := range v.Array {
			if !v.Array[i].Equal(other.Array[i]) {
				return false
			}
		}
		return true
	case JSONObject:
		return v.Object.Equal(other.Object)
	}
	return false
}

func jsonNumbersEqual(a, b string) bool {
	if a == b {
		return true
	}
	// Match serde_json: integer vs float are unequal; otherwise compare numeric value.
	aFloat := strings.ContainsAny(a, ".eE")
	bFloat := strings.ContainsAny(b, ".eE")
	if aFloat != bFloat {
		return false
	}
	if !aFloat {
		if au, errA := strconv.ParseUint(a, 10, 64); errA == nil {
			bu, errB := strconv.ParseUint(b, 10, 64)
			return errB == nil && au == bu
		}
		if ai, errA := strconv.ParseInt(a, 10, 64); errA == nil {
			bi, errB := strconv.ParseInt(b, 10, 64)
			return errB == nil && ai == bi
		}
	}
	af, errA := strconv.ParseFloat(a, 64)
	bf, errB := strconv.ParseFloat(b, 64)
	return errA == nil && errB == nil && af == bf
}

// EncodePretty renders v as two-space pretty JSON without HTML escaping and without a trailing newline,
// matching serde_json::to_string_pretty.
func (v *JSONValue) EncodePretty() string {
	var buf bytes.Buffer
	writeJSONPretty(&buf, v, 0)
	return buf.String()
}

// EncodeCompact renders v as compact single-line JSON without HTML escaping,
// matching serde_json::to_string.
func (v *JSONValue) EncodeCompact() string {
	var buf bytes.Buffer
	writeJSONCompact(&buf, v)
	return buf.String()
}

// EncodePrettyBytes renders v as two-space pretty JSON with a trailing newline.
func (v *JSONValue) EncodePrettyBytes() []byte {
	var buf bytes.Buffer
	writeJSONPretty(&buf, v, 0)
	buf.WriteByte('\n')
	return buf.Bytes()
}

func writeJSONString(buf *bytes.Buffer, s string) {
	// Match serde_json string escaping: no HTML escaping, minimal standard escapes.
	buf.WriteByte('"')
	for i := 0; i < len(s); {
		b := s[i]
		if b < 0x20 {
			switch b {
			case '\b':
				buf.WriteString(`\b`)
			case '\f':
				buf.WriteString(`\f`)
			case '\n':
				buf.WriteString(`\n`)
			case '\r':
				buf.WriteString(`\r`)
			case '\t':
				buf.WriteString(`\t`)
			default:
				const hex = "0123456789abcdef"
				buf.WriteString(`\u00`)
				buf.WriteByte(hex[b>>4])
				buf.WriteByte(hex[b&0xf])
			}
			i++
			continue
		}
		if b == '"' {
			buf.WriteString(`\"`)
			i++
			continue
		}
		if b == '\\' {
			buf.WriteString(`\\`)
			i++
			continue
		}
		if b < 0x80 {
			buf.WriteByte(b)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		buf.WriteRune(r)
		i += size
	}
	buf.WriteByte('"')
}

func writeJSONPretty(buf *bytes.Buffer, v *JSONValue, depth int) {
	if v == nil {
		buf.WriteString("null")
		return
	}
	switch v.Kind {
	case JSONNull:
		buf.WriteString("null")
	case JSONBool:
		if v.Bool {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case JSONNumber:
		buf.WriteString(v.Num)
	case JSONString:
		writeJSONString(buf, v.Str)
	case JSONArray:
		if len(v.Array) == 0 {
			buf.WriteString("[]")
			return
		}
		buf.WriteString("[\n")
		for i, elem := range v.Array {
			writeIndent(buf, depth+1)
			writeJSONPretty(buf, elem, depth+1)
			if i+1 < len(v.Array) {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		writeIndent(buf, depth)
		buf.WriteByte(']')
	case JSONObject:
		if v.Object == nil || len(v.Object.Members) == 0 {
			buf.WriteString("{}")
			return
		}
		buf.WriteString("{\n")
		for i, m := range v.Object.Members {
			writeIndent(buf, depth+1)
			writeJSONString(buf, m.Key)
			buf.WriteString(": ")
			writeJSONPretty(buf, m.Value, depth+1)
			if i+1 < len(v.Object.Members) {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		writeIndent(buf, depth)
		buf.WriteByte('}')
	}
}

func writeJSONCompact(buf *bytes.Buffer, v *JSONValue) {
	if v == nil {
		buf.WriteString("null")
		return
	}
	switch v.Kind {
	case JSONNull:
		buf.WriteString("null")
	case JSONBool:
		if v.Bool {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case JSONNumber:
		buf.WriteString(v.Num)
	case JSONString:
		writeJSONString(buf, v.Str)
	case JSONArray:
		buf.WriteByte('[')
		for i, elem := range v.Array {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeJSONCompact(buf, elem)
		}
		buf.WriteByte(']')
	case JSONObject:
		buf.WriteByte('{')
		if v.Object != nil {
			for i, m := range v.Object.Members {
				if i > 0 {
					buf.WriteByte(',')
				}
				writeJSONString(buf, m.Key)
				buf.WriteByte(':')
				writeJSONCompact(buf, m.Value)
			}
		}
		buf.WriteByte('}')
	}
}

func writeIndent(buf *bytes.Buffer, depth int) {
	for range depth {
		buf.WriteString("  ")
	}
}

// ParseStrictJSON parses strict RFC 8259 JSON into a key-order-preserving JSONValue.
func ParseStrictJSON(data []byte) (*JSONValue, error) {
	if !utf8.Valid(data) {
		return nil, invalidJSONErr(1, 1)
	}
	p := &strictJSONParser{
		text: string(data),
		b:    data,
	}
	p.ws()
	v, err := p.parseValue()
	if err != nil {
		return nil, err
	}
	p.ws()
	if p.i != len(p.b) {
		return nil, p.errHere()
	}
	return v, nil
}

type strictJSONParser struct {
	text  string
	b     []byte
	i     int
	depth int
}

func (p *strictJSONParser) errHere() *FormatError {
	line, col := lineColAt(p.text, p.i)
	return invalidJSONErr(line, col)
}

func (p *strictJSONParser) peek() (byte, bool) {
	if p.i >= len(p.b) {
		return 0, false
	}
	return p.b[p.i], true
}

func (p *strictJSONParser) ws() {
	for p.i < len(p.b) {
		switch p.b[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *strictJSONParser) parseValue() (*JSONValue, error) {
	c, ok := p.peek()
	if !ok {
		return nil, p.errHere()
	}
	switch c {
	case '{':
		return p.parseObject()
	case '[':
		return p.parseArray()
	case '"':
		s, err := p.parseString()
		if err != nil {
			return nil, err
		}
		return JSONStringVal(s), nil
	case 't':
		if bytes.HasPrefix(p.b[p.i:], []byte("true")) {
			p.i += 4
			return JSONBoolVal(true), nil
		}
		return nil, p.errHere()
	case 'f':
		if bytes.HasPrefix(p.b[p.i:], []byte("false")) {
			p.i += 5
			return JSONBoolVal(false), nil
		}
		return nil, p.errHere()
	case 'n':
		if bytes.HasPrefix(p.b[p.i:], []byte("null")) {
			p.i += 4
			return JSONNullVal(), nil
		}
		return nil, p.errHere()
	default:
		if c == '-' || (c >= '0' && c <= '9') {
			return p.parseNumber()
		}
		return nil, p.errHere()
	}
}

func (p *strictJSONParser) parseObject() (*JSONValue, error) {
	p.depth++
	if p.depth > maxJSONDepth {
		return nil, p.errHere()
	}
	p.i++ // '{'
	obj := NewOrderedObject()
	p.ws()
	if c, ok := p.peek(); ok && c == '}' {
		p.i++
		p.depth--
		return JSONObjectVal(obj), nil
	}
	for {
		p.ws()
		c, ok := p.peek()
		if !ok || c != '"' {
			return nil, p.errHere()
		}
		key, err := p.parseString()
		if err != nil {
			return nil, err
		}
		p.ws()
		c, ok = p.peek()
		if !ok || c != ':' {
			return nil, p.errHere()
		}
		p.i++
		p.ws()
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		obj.Set(key, val)
		p.ws()
		c, ok = p.peek()
		if !ok {
			return nil, p.errHere()
		}
		if c == ',' {
			p.i++
			continue
		}
		if c == '}' {
			p.i++
			break
		}
		return nil, p.errHere()
	}
	p.depth--
	return JSONObjectVal(obj), nil
}

func (p *strictJSONParser) parseArray() (*JSONValue, error) {
	p.depth++
	if p.depth > maxJSONDepth {
		return nil, p.errHere()
	}
	p.i++ // '['
	items := []*JSONValue{}
	p.ws()
	if c, ok := p.peek(); ok && c == ']' {
		p.i++
		p.depth--
		return JSONArrayVal(items), nil
	}
	for {
		p.ws()
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		items = append(items, val)
		p.ws()
		c, ok := p.peek()
		if !ok {
			return nil, p.errHere()
		}
		if c == ',' {
			p.i++
			continue
		}
		if c == ']' {
			p.i++
			break
		}
		return nil, p.errHere()
	}
	p.depth--
	return JSONArrayVal(items), nil
}

func (p *strictJSONParser) parseNumber() (*JSONValue, error) {
	start := p.i
	if p.b[p.i] == '-' {
		p.i++
	}
	c, ok := p.peek()
	if !ok {
		return nil, p.errHere()
	}
	switch {
	case c == '0':
		p.i++
	case c >= '1' && c <= '9':
		for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
			p.i++
		}
	default:
		return nil, p.errHere()
	}
	if p.i < len(p.b) && p.b[p.i] == '.' {
		p.i++
		fracStart := p.i
		for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
			p.i++
		}
		if p.i == fracStart {
			return nil, p.errHere()
		}
	}
	if p.i < len(p.b) && (p.b[p.i] == 'e' || p.b[p.i] == 'E') {
		p.i++
		if p.i < len(p.b) && (p.b[p.i] == '+' || p.b[p.i] == '-') {
			p.i++
		}
		expStart := p.i
		for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
			p.i++
		}
		if p.i == expStart {
			return nil, p.errHere()
		}
	}
	raw := p.text[start:p.i]
	// Validate finite float for floating-point numbers.
	if strings.ContainsAny(raw, ".eE") {
		if _, err := strconv.ParseFloat(raw, 64); err != nil {
			return nil, p.errHere()
		}
	}
	return &JSONValue{Kind: JSONNumber, Num: raw}, nil
}

func (p *strictJSONParser) parseString() (string, error) {
	start := p.i
	p.i++ // '"'
	var out strings.Builder
	for p.i < len(p.b) {
		run := p.i
		for p.i < len(p.b) {
			b := p.b[p.i]
			if b == '"' || b == '\\' || b < 0x20 {
				break
			}
			p.i++
		}
		out.WriteString(p.text[run:p.i])
		if p.i >= len(p.b) {
			return "", p.errHere()
		}
		b := p.b[p.i]
		if b == '"' {
			p.i++
			return out.String(), nil
		}
		if b < 0x20 {
			return "", p.errHere()
		}
		// Backslash escape.
		p.i++
		if p.i >= len(p.b) {
			return "", p.errHere()
		}
		esc := p.b[p.i]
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
			r, err := p.parseUnicodeEscape()
			if err != nil {
				return "", err
			}
			out.WriteRune(r)
		default:
			_ = start
			return "", p.errHere()
		}
	}
	return "", p.errHere()
}

func (p *strictJSONParser) parseHex4() (uint32, error) {
	if p.i+4 > len(p.b) {
		return 0, p.errHere()
	}
	digits := p.text[p.i : p.i+4]
	for i := range 4 {
		if !isASCIIHexDigit(digits[i]) {
			return 0, p.errHere()
		}
	}
	p.i += 4
	n, err := strconv.ParseUint(digits, 16, 32)
	if err != nil {
		return 0, p.errHere()
	}
	return uint32(n), nil
}

func (p *strictJSONParser) parseUnicodeEscape() (rune, error) {
	hi, err := p.parseHex4()
	if err != nil {
		return 0, err
	}
	if hi >= 0xD800 && hi < 0xDC00 {
		if !bytes.HasPrefix(p.b[p.i:], []byte(`\u`)) {
			return 0, p.errHere()
		}
		p.i += 2
		lo, errLo := p.parseHex4()
		if errLo != nil {
			return 0, errLo
		}
		if lo < 0xDC00 || lo >= 0xE000 {
			return 0, p.errHere()
		}
		code := 0x10000 + ((hi - 0xD800) << 10) + (lo - 0xDC00)
		return rune(code), nil
	}
	if hi >= 0xDC00 && hi < 0xE000 {
		return 0, p.errHere()
	}
	return rune(hi), nil // #nosec G115 -- hi is 4 hex digits (0..0xFFFF)
}

func isASCIIHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isAllASCIIWhitespace(b []byte) bool {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\n', '\r', '\f':
		default:
			return false
		}
	}
	return true
}

func parseJSONObject(current []byte) (*OrderedObject, error) {
	if len(current) == 0 || isAllASCIIWhitespace(current) {
		return NewOrderedObject(), nil
	}
	val, err := ParseStrictJSON(current)
	if err != nil {
		return nil, err
	}
	obj, ok := val.AsObject()
	if !ok {
		return nil, shapeErr("the top level", "an object")
	}
	return obj, nil
}

func recordedNames(doc *OrderedObject, key, expected string) (map[string]struct{}, error) {
	out := make(map[string]struct{})
	val := doc.Get(key)
	if val == nil {
		return out, nil
	}
	arr, ok := val.AsArray()
	if !ok {
		return nil, shapeErr(key, expected)
	}
	for _, item := range arr {
		s, okStr := item.AsString()
		if !okStr {
			return nil, shapeErr(key, expected)
		}
		out[s] = struct{}{}
	}
	return out, nil
}

func setRecordedNames(doc *OrderedObject, key string, names map[string]struct{}) {
	if len(names) == 0 {
		doc.Delete(key)
		return
	}
	sorted := sortedKeys(names)
	list := make([]*JSONValue, len(sorted))
	for i, n := range sorted {
		list[i] = JSONStringVal(n)
	}
	doc.Set(key, JSONArrayVal(list))
}

func sortedKeys(m map[string]struct{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// InMixtapeLayout reports whether bytes is a strict JSON object already formatted
// in Mixtape's canonical two-space pretty layout with trailing newline, or blank.
func InMixtapeLayout(data []byte) bool {
	if isAllASCIIWhitespace(data) {
		return true
	}
	val, err := ParseStrictJSON(data)
	if err != nil || val.Kind != JSONObject {
		return false
	}
	return bytes.Equal(val.EncodePrettyBytes(), data)
}

func finishJSON(original, edited *OrderedObject) Change {
	if edited.Equal(original) {
		return Unchanged()
	}
	if edited.IsEmpty() {
		return RemoveChange()
	}
	return WriteChange(JSONObjectVal(edited).EncodePrettyBytes())
}

func finishJSONKeepEmpty(original, edited *OrderedObject) Change {
	if edited.Equal(original) {
		return Unchanged()
	}
	return WriteChange(JSONObjectVal(edited).EncodePrettyBytes())
}

// quoteJSONString returns a JSON-quoted string literal without HTML escaping.
func quoteJSONString(s string) string {
	var buf bytes.Buffer
	writeJSONString(&buf, s)
	return buf.String()
}
