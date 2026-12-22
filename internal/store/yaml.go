//go:build unix

package store

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/harness"
)

// Pure-Go YAML frontmatter parser for SKILL.md, memory/*.md, and agents/*.md
// supporting scalars, single/double-quoted strings, block folded/literal scalars,
// sequences (flow and block), nested mappings, and QuotePlainValues fallback.

type yamlKind uint8

const (
	yamlNull yamlKind = iota
	yamlString
	yamlBool
	yamlNumber
	yamlSeq
	yamlMap
)

type yamlVal struct {
	kind yamlKind
	str  string
	seq  []yamlVal
	keys []string
	vals map[string]yamlVal
}

const maxYAMLDepth = 128

func parseYAMLMapping(src string) (*yamlVal, error) {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	p := &yamlParser{lines: lines}
	p.skipBlankAndComments()
	if p.pos >= len(p.lines) {
		return &yamlVal{kind: yamlMap, vals: make(map[string]yamlVal)}, nil
	}
	first := p.lines[p.pos]
	trimmed := strings.TrimLeft(first, " ")
	if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
		return nil, fmt.Errorf("not a mapping")
	}
	indent := len(first) - len(trimmed)
	m, err := p.parseMapping(indent)
	if err != nil {
		return nil, err
	}
	p.skipBlankAndComments()
	if p.pos < len(p.lines) {
		return nil, fmt.Errorf("unexpected trailing content at line %d", p.pos+1)
	}
	return m, nil
}

// parseYAMLMappingLenient parses YAML frontmatter, retrying with harness.QuotePlainValues
// when an unquoted scalar contains colons (matching crates/mixtape-fs/src/catalog.rs).
func parseYAMLMappingLenient(src string) (*yamlVal, error) {
	m, err := parseYAMLMapping(src)
	if err == nil {
		return m, nil
	}
	quoted := harness.QuotePlainValues(src)
	if m2, err2 := parseYAMLMapping(quoted); err2 == nil {
		return m2, nil
	}
	return nil, err
}

type yamlParser struct {
	lines []string
	pos   int
	depth int
}

func (p *yamlParser) skipBlankAndComments() {
	for p.pos < len(p.lines) {
		t := strings.TrimSpace(p.lines[p.pos])
		if t == "" || strings.HasPrefix(t, "#") {
			p.pos++
			continue
		}
		break
	}
}

func (p *yamlParser) parseMapping(baseIndent int) (*yamlVal, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxYAMLDepth {
		return nil, fmt.Errorf("yaml nesting exceeds maximum depth of %d", maxYAMLDepth)
	}
	out := &yamlVal{kind: yamlMap, vals: make(map[string]yamlVal)}
	for {
		p.skipBlankAndComments()
		if p.pos >= len(p.lines) {
			break
		}
		line := p.lines[p.pos]
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		if indent < baseIndent {
			break
		}
		if indent > baseIndent {
			return nil, fmt.Errorf("unexpected indentation at line %d", p.pos+1)
		}
		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			break
		}
		key, rest, ok := splitYAMLKV(trimmed)
		if !ok {
			return nil, fmt.Errorf("expected key: value at line %d", p.pos+1)
		}
		p.pos++
		val, err := p.parseValueAfterKey(rest, baseIndent)
		if err != nil {
			return nil, err
		}
		if _, exists := out.vals[key]; !exists {
			out.keys = append(out.keys, key)
		}
		out.vals[key] = val
	}
	return out, nil
}

func (p *yamlParser) parseSequence(baseIndent int) (yamlVal, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxYAMLDepth {
		return yamlVal{}, fmt.Errorf("yaml nesting exceeds maximum depth of %d", maxYAMLDepth)
	}
	var items []yamlVal
	for {
		p.skipBlankAndComments()
		if p.pos >= len(p.lines) {
			break
		}
		line := p.lines[p.pos]
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		if indent < baseIndent {
			break
		}
		if indent > baseIndent {
			return yamlVal{}, fmt.Errorf("unexpected sequence indentation at line %d", p.pos+1)
		}
		var rest string
		if after, ok := strings.CutPrefix(trimmed, "- "); ok {
			rest = after
		} else if trimmed == "-" {
			rest = ""
		} else {
			break
		}
		p.pos++
		restTrim := strings.TrimSpace(rest)
		if restTrim == "" {
			sub, err := p.parseNested(baseIndent)
			if err != nil {
				return yamlVal{}, err
			}
			items = append(items, sub)
			continue
		}
		if key, afterKey, ok := splitYAMLKV(restTrim); ok {
			itemIndent := indent + 2
			val, err := p.parseValueAfterKey(afterKey, itemIndent)
			if err != nil {
				return yamlVal{}, err
			}
			m := &yamlVal{
				kind: yamlMap,
				keys: []string{key},
				vals: map[string]yamlVal{key: val},
			}
			sub, err := p.parseMapping(itemIndent)
			if err != nil {
				return yamlVal{}, err
			}
			for _, k := range sub.keys {
				if _, exists := m.vals[k]; !exists {
					m.keys = append(m.keys, k)
				}
				m.vals[k] = sub.vals[k]
			}
			items = append(items, *m)
			continue
		}
		if hdr, okHdr := parseYAMLBlockHeader(restTrim); okHdr {
			items = append(items, p.parseBlockScalar(indent, hdr))
			continue
		}
		v, err := p.parsePlainOrFlow(restTrim, indent)
		if err != nil {
			return yamlVal{}, err
		}
		items = append(items, v)
	}
	return yamlVal{kind: yamlSeq, seq: items}, nil
}

func (p *yamlParser) parseValueAfterKey(rest string, parentIndent int) (yamlVal, error) {
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return p.parseNested(parentIndent)
	}
	if hdr, ok := parseYAMLBlockHeader(trimmed); ok {
		return p.parseBlockScalar(parentIndent, hdr), nil
	}
	return p.parsePlainOrFlow(trimmed, parentIndent)
}

func (p *yamlParser) parsePlainOrFlow(trimmed string, parentIndent int) (yamlVal, error) {
	if trimmed == "" {
		return yamlVal{kind: yamlNull}, nil
	}
	switch trimmed[0] {
	case '[', '{', '"', '\'':
		return parseYAMLScalarOrFlow(trimmed, p.depth)
	}
	combined, continued := p.collectPlainContinuation(trimmed, parentIndent)
	if !continued {
		return parseYAMLScalarOrFlow(trimmed, p.depth)
	}
	if strings.Contains(combined, ": ") || strings.HasSuffix(combined, ":") {
		return yamlVal{}, fmt.Errorf("mapping values are not allowed in this context")
	}
	return yamlVal{kind: yamlString, str: combined}, nil
}

func (p *yamlParser) collectPlainContinuation(first string, parentIndent int) (string, bool) {
	firstVal, hadComment := stripYAMLCommentFlag(first)
	if hadComment {
		return firstVal, false
	}
	var b strings.Builder
	b.WriteString(firstVal)
	continued := false
	for p.pos < len(p.lines) {
		look := p.pos
		blanks := 0
		for look < len(p.lines) && strings.TrimSpace(p.lines[look]) == "" {
			blanks++
			look++
		}
		if look >= len(p.lines) {
			break
		}
		nextLine := p.lines[look]
		nextTrimmed := strings.TrimLeft(nextLine, " ")
		nextIndent := len(nextLine) - len(nextTrimmed)
		if strings.HasPrefix(nextTrimmed, "#") || nextIndent <= parentIndent {
			break
		}
		p.pos = look + 1
		continued = true
		if blanks == 0 {
			b.WriteByte(' ')
		} else {
			for range blanks {
				b.WriteByte('\n')
			}
		}
		part, partComment := stripYAMLCommentFlag(nextTrimmed)
		b.WriteString(part)
		if partComment {
			break
		}
	}
	return b.String(), continued
}

func (p *yamlParser) parseNested(parentIndent int) (yamlVal, error) {
	if p.depth >= maxYAMLDepth {
		return yamlVal{}, fmt.Errorf("yaml nesting exceeds maximum depth of %d", maxYAMLDepth)
	}
	p.skipBlankAndComments()
	if p.pos >= len(p.lines) {
		return yamlVal{kind: yamlNull}, nil
	}
	line := p.lines[p.pos]
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	if indent < parentIndent {
		return yamlVal{kind: yamlNull}, nil
	}
	if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
		return p.parseSequence(indent)
	}
	if indent == parentIndent {
		return yamlVal{kind: yamlNull}, nil
	}
	if _, _, isKV := splitYAMLKV(trimmed); !isKV {
		p.pos++
		return p.parsePlainOrFlow(trimmed, parentIndent)
	}
	m, err := p.parseMapping(indent)
	if err != nil {
		return yamlVal{}, err
	}
	return *m, nil
}

type yamlChomp uint8

const (
	yamlChompClip yamlChomp = iota
	yamlChompStrip
	yamlChompKeep
)

type yamlBlockHeader struct {
	folded bool
	chomp  yamlChomp
	indent int
}

func parseYAMLBlockHeader(trimmed string) (yamlBlockHeader, bool) {
	if trimmed == "" || (trimmed[0] != '|' && trimmed[0] != '>') {
		return yamlBlockHeader{}, false
	}
	hdr := yamlBlockHeader{folded: trimmed[0] == '>'}
	rest := trimmed[1:]
	hasChomp := false
	hasIndent := false
	i := 0
	for i < len(rest) {
		c := rest[i]
		if (c == '-' || c == '+') && !hasChomp {
			hasChomp = true
			if c == '-' {
				hdr.chomp = yamlChompStrip
			} else {
				hdr.chomp = yamlChompKeep
			}
			i++
			continue
		}
		if c >= '1' && c <= '9' && !hasIndent {
			hasIndent = true
			hdr.indent = int(c - '0')
			i++
			continue
		}
		break
	}
	tail := rest[i:]
	if tail != "" {
		if tail[0] != ' ' && tail[0] != '\t' {
			return yamlBlockHeader{}, false
		}
		afterWS := strings.TrimLeft(tail, " \t")
		if afterWS != "" && !strings.HasPrefix(afterWS, "#") {
			return yamlBlockHeader{}, false
		}
	}
	return hdr, true
}

func (p *yamlParser) parseBlockScalar(parentIndent int, hdr yamlBlockHeader) yamlVal {
	var collected []string
	blockIndent := -1
	if hdr.indent > 0 {
		blockIndent = parentIndent + hdr.indent
	}
	for p.pos < len(p.lines) {
		line := p.lines[p.pos]
		if strings.TrimSpace(line) == "" {
			if blockIndent >= 0 && len(line) > blockIndent {
				collected = append(collected, line[blockIndent:])
			} else {
				collected = append(collected, "")
			}
			p.pos++
			continue
		}
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		if blockIndent >= 0 {
			if indent < blockIndent {
				break
			}
		} else if indent <= parentIndent {
			break
		}
		if blockIndent < 0 {
			blockIndent = indent
		}
		if len(line) >= blockIndent {
			collected = append(collected, line[blockIndent:])
		} else {
			collected = append(collected, trimmed)
		}
		p.pos++
	}

	trailingBlanks := 0
	for len(collected) > 0 && collected[len(collected)-1] == "" {
		collected = collected[:len(collected)-1]
		trailingBlanks++
	}

	if len(collected) == 0 {
		if hdr.chomp == yamlChompKeep {
			return yamlVal{kind: yamlString, str: strings.Repeat("\n", trailingBlanks)}
		}
		return yamlVal{kind: yamlString, str: ""}
	}

	var res string
	if !hdr.folded {
		res = strings.Join(collected, "\n")
	} else {
		res = foldYAMLBlockLines(collected)
	}

	switch hdr.chomp {
	case yamlChompStrip:
		// No trailing newline.
	case yamlChompClip:
		res += "\n"
	case yamlChompKeep:
		res += "\n" + strings.Repeat("\n", trailingBlanks)
	}
	return yamlVal{kind: yamlString, str: res}
}

func foldYAMLBlockLines(lines []string) string {
	var b strings.Builder
	i := 0
	for i < len(lines) && lines[i] == "" {
		b.WriteByte('\n')
		i++
	}
	if i >= len(lines) {
		return b.String()
	}
	prev := lines[i]
	b.WriteString(prev)
	i++
	for i < len(lines) {
		blanks := 0
		for i < len(lines) && lines[i] == "" {
			blanks++
			i++
		}
		if i >= len(lines) {
			for range blanks {
				b.WriteByte('\n')
			}
			break
		}
		cur := lines[i]
		prevMoreIndented := len(prev) > 0 && (prev[0] == ' ' || prev[0] == '\t')
		curMoreIndented := len(cur) > 0 && (cur[0] == ' ' || cur[0] == '\t')
		if blanks == 0 {
			if prevMoreIndented || curMoreIndented {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		} else {
			nlCount := blanks
			if prevMoreIndented || curMoreIndented {
				nlCount++
			}
			for range nlCount {
				b.WriteByte('\n')
			}
		}
		b.WriteString(cur)
		prev = cur
		i++
	}
	return b.String()
}

func splitYAMLKV(line string) (key, rest string, ok bool) {
	if line == "" {
		return "", "", false
	}
	if line[0] == '"' || line[0] == '\'' {
		q := line[0]
		i := 1
		for i < len(line) {
			if q == '"' && line[i] == '\\' && i+1 < len(line) {
				i += 2
				continue
			}
			if line[i] == q {
				break
			}
			i++
		}
		if i >= len(line) {
			return "", "", false
		}
		rawKey := line[:i+1]
		after := strings.TrimLeft(line[i+1:], " \t")
		if !strings.HasPrefix(after, ":") {
			return "", "", false
		}
		afterColon := after[1:]
		if afterColon != "" && afterColon[0] != ' ' && afterColon[0] != '\t' {
			return "", "", false
		}
		unq, err := unquoteYAML(rawKey)
		if err != nil {
			return "", "", false
		}
		return unq, afterColon, true
	}
	for i := range len(line) {
		if line[i] == ':' && (i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t') {
			k := strings.TrimSpace(line[:i])
			if k == "" {
				return "", "", false
			}
			return k, line[i+1:], true
		}
	}
	return "", "", false
}

func parseYAMLScalarOrFlow(s string, depth int) (yamlVal, error) {
	if depth > maxYAMLDepth {
		return yamlVal{}, fmt.Errorf("yaml nesting exceeds maximum depth of %d", maxYAMLDepth)
	}
	if s == "" {
		return yamlVal{kind: yamlNull}, nil
	}
	switch s[0] {
	case '[':
		return parseYAMLFlowSeq(s, depth+1)
	case '{':
		return parseYAMLFlowMap(s, depth+1)
	case '"':
		str, err := parseYAMLDouble(s)
		if err != nil {
			return yamlVal{}, err
		}
		return yamlVal{kind: yamlString, str: str}, nil
	case '\'':
		str, err := parseYAMLSingle(s)
		if err != nil {
			return yamlVal{}, err
		}
		return yamlVal{kind: yamlString, str: str}, nil
	}
	val := stripYAMLComment(s)
	if strings.Contains(val, ": ") || strings.HasSuffix(val, ":") {
		return yamlVal{}, fmt.Errorf("mapping values are not allowed in this context")
	}
	switch val {
	case "null", "~":
		return yamlVal{kind: yamlNull}, nil
	case "true", "True", "TRUE":
		return yamlVal{kind: yamlBool, str: "true"}, nil
	case "false", "False", "FALSE":
		return yamlVal{kind: yamlBool, str: "false"}, nil
	}
	if _, err := strconv.ParseInt(val, 10, 64); err == nil {
		return yamlVal{kind: yamlNumber, str: val}, nil
	}
	if _, err := strconv.ParseFloat(val, 64); err == nil {
		return yamlVal{kind: yamlNumber, str: val}, nil
	}
	return yamlVal{kind: yamlString, str: val}, nil
}

func stripYAMLComment(s string) string {
	val, _ := stripYAMLCommentFlag(s)
	return val
}

func stripYAMLCommentFlag(s string) (string, bool) {
	for i := 1; i < len(s); i++ {
		if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i]), true
		}
	}
	return strings.TrimSpace(s), false
}

func unquoteYAML(s string) (string, error) {
	if strings.HasPrefix(s, `"`) {
		return parseYAMLDouble(s)
	}
	if strings.HasPrefix(s, `'`) {
		return parseYAMLSingle(s)
	}
	return s, nil
}

func parseYAMLDouble(s string) (string, error) {
	var out strings.Builder
	i := 1
	closed := false
	for i < len(s) {
		c := s[i]
		if c == '"' {
			i++
			closed = true
			break
		}
		if c == '\\' {
			i++
			if i >= len(s) {
				return "", fmt.Errorf("unterminated escape")
			}
			switch s[i] {
			case '"':
				out.WriteByte('"')
			case '\\':
				out.WriteByte('\\')
			case '/':
				out.WriteByte('/')
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			case 'b':
				out.WriteByte('\b')
			case 'f':
				out.WriteByte('\f')
			default:
				out.WriteByte(s[i])
			}
			i++
			continue
		}
		out.WriteByte(c)
		i++
	}
	if !closed {
		return "", fmt.Errorf("unclosed double-quoted string")
	}
	rest := strings.TrimSpace(s[i:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return "", fmt.Errorf("unexpected trailing characters after string")
	}
	return out.String(), nil
}

func parseYAMLSingle(s string) (string, error) {
	var out strings.Builder
	i := 1
	closed := false
	for i < len(s) {
		if s[i] == '\'' {
			if i+1 < len(s) && s[i+1] == '\'' {
				out.WriteByte('\'')
				i += 2
				continue
			}
			i++
			closed = true
			break
		}
		out.WriteByte(s[i])
		i++
	}
	if !closed {
		return "", fmt.Errorf("unclosed single-quoted string")
	}
	rest := strings.TrimSpace(s[i:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return "", fmt.Errorf("unexpected trailing characters after string")
	}
	return out.String(), nil
}

func stripYAMLFlowComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if quote == '"' && c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if quote == '\'' && c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				quote = 0
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

func parseYAMLFlowSeq(s string, depth int) (yamlVal, error) {
	if depth > maxYAMLDepth {
		return yamlVal{}, fmt.Errorf("yaml nesting exceeds maximum depth of %d", maxYAMLDepth)
	}
	trimmed := stripYAMLFlowComment(s)
	if !strings.HasSuffix(trimmed, "]") {
		return yamlVal{}, fmt.Errorf("unclosed flow sequence")
	}
	inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	if inner == "" {
		return yamlVal{kind: yamlSeq}, nil
	}
	parts, err := splitYAMLFlowItems(inner)
	if err != nil {
		return yamlVal{}, err
	}
	items := make([]yamlVal, 0, len(parts))
	for _, part := range parts {
		v, err := parseYAMLScalarOrFlow(strings.TrimSpace(part), depth)
		if err != nil {
			return yamlVal{}, err
		}
		items = append(items, v)
	}
	return yamlVal{kind: yamlSeq, seq: items}, nil
}

func parseYAMLFlowMap(s string, depth int) (yamlVal, error) {
	if depth > maxYAMLDepth {
		return yamlVal{}, fmt.Errorf("yaml nesting exceeds maximum depth of %d", maxYAMLDepth)
	}
	trimmed := stripYAMLFlowComment(s)
	if !strings.HasSuffix(trimmed, "}") {
		return yamlVal{}, fmt.Errorf("unclosed flow mapping")
	}
	inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	out := yamlVal{kind: yamlMap, vals: make(map[string]yamlVal)}
	if inner == "" {
		return out, nil
	}
	parts, err := splitYAMLFlowItems(inner)
	if err != nil {
		return yamlVal{}, err
	}
	for _, part := range parts {
		k, rest, ok := splitYAMLKV(strings.TrimSpace(part))
		if !ok {
			return yamlVal{}, fmt.Errorf("invalid flow mapping entry")
		}
		v, err := parseYAMLScalarOrFlow(strings.TrimSpace(rest), depth)
		if err != nil {
			return yamlVal{}, err
		}
		if _, exists := out.vals[k]; !exists {
			out.keys = append(out.keys, k)
		}
		out.vals[k] = v
	}
	return out, nil
}

func splitYAMLFlowItems(s string) ([]string, error) {
	var parts []string
	depth := 0
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if quote == '"' && c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '[', '{':
			depth++
		case ']', '}':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("mismatched closing bracket")
			}
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	if quote != 0 || depth != 0 {
		return nil, fmt.Errorf("unclosed flow container")
	}
	last := strings.TrimSpace(s[start:])
	if last != "" {
		parts = append(parts, last)
	}
	return parts, nil
}

func yamlOneLine(v yamlVal) string {
	switch v.kind {
	case yamlString, yamlBool, yamlNumber:
		return v.str
	case yamlNull:
		return ""
	case yamlSeq:
		simple := true
		for _, item := range v.seq {
			if item.kind == yamlMap || item.kind == yamlSeq {
				simple = false
				break
			}
		}
		if simple {
			parts := make([]string, len(v.seq))
			for i, item := range v.seq {
				parts[i] = yamlOneLine(item)
			}
			return strings.Join(parts, ", ")
		}
		var parts []string
		for _, item := range v.seq {
			parts = append(parts, yamlOneLine(item))
		}
		return strings.Join(parts, " ")
	case yamlMap:
		var parts []string
		for _, k := range v.keys {
			parts = append(parts, k+": "+yamlOneLine(v.vals[k]))
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func yamlValStrings(v yamlVal) []string {
	switch v.kind {
	case yamlString:
		if s := strings.TrimSpace(v.str); s != "" {
			return []string{s}
		}
		return nil
	case yamlSeq:
		var out []string
		for _, item := range v.seq {
			if item.kind == yamlString {
				if s := strings.TrimSpace(item.str); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	case yamlNull, yamlBool, yamlNumber, yamlMap:
		return nil
	}
	return nil
}

func skillFrontmatterFromYAML(m *yamlVal) catalog.SkillFrontmatter {
	var out catalog.SkillFrontmatter
	if m == nil || m.kind != yamlMap {
		return out
	}
	optStr := func(vals map[string]yamlVal, key string) *string {
		v, ok := vals[key]
		if !ok || v.kind != yamlString {
			return nil
		}
		s := v.str
		return &s
	}
	out.Name = optStr(m.vals, "name")
	if v, ok := m.vals["description"]; ok && v.kind == yamlString {
		out.Description = v.str
	}
	if v, ok := m.vals["requires"]; ok {
		out.Requires = yamlValStrings(v)
	}
	out.Author = optStr(m.vals, "author")
	out.Homepage = optStr(m.vals, "homepage")
	out.Source = optStr(m.vals, "source")

	if meta, ok := m.vals["metadata"]; ok && meta.kind == yamlMap {
		out.Metadata.Author = optStr(meta.vals, "author")
		out.Metadata.Homepage = optStr(meta.vals, "homepage")
		out.Metadata.Source = optStr(meta.vals, "source")
		if oc, okOC := meta.vals["openclaw"]; okOC && oc.kind == yamlMap {
			out.Metadata.OpenClaw.Homepage = optStr(oc.vals, "homepage")
			if req, okReq := oc.vals["requires"]; okReq && req.kind == yamlMap {
				if bins, okBins := req.vals["bins"]; okBins {
					out.Metadata.OpenClaw.Requires.Bins = yamlValStrings(bins)
				}
			}
		}
	}
	return out
}

func memoryFrontmatterFromYAML(m *yamlVal) catalog.MemoryFrontmatter {
	var out catalog.MemoryFrontmatter
	if m == nil || m.kind != yamlMap {
		return out
	}
	optStr := func(vals map[string]yamlVal, key string) *string {
		v, ok := vals[key]
		if !ok || v.kind != yamlString {
			return nil
		}
		s := v.str
		return &s
	}
	out.Name = optStr(m.vals, "name")
	if v, ok := m.vals["description"]; ok && v.kind == yamlString {
		out.Description = v.str
	}
	if meta, ok := m.vals["metadata"]; ok && meta.kind == yamlMap {
		out.Metadata.Kind = optStr(meta.vals, "type")
		out.Metadata.Host = optStr(meta.vals, "host")
	}
	return out
}
