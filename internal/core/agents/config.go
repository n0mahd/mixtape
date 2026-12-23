package agents

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// ParseWorkspaceConfig parses a flat workspace.toml document for slug into a
// validated WorkspaceConfig.
//
// It strictly rejects unknown keys, duplicate keys, nested tables, non-UTF-8 or
// NUL bytes, oversized input, and any secret-shaped content (via secret.FirstLine).
func ParseWorkspaceConfig(slug kernel.Slug, raw string) (WorkspaceConfig, error) {
	validSlug, err := kernel.NewSlug(string(slug))
	if err != nil {
		return WorkspaceConfig{}, fmt.Errorf("invalid workspace slug: %w", err)
	}
	if len(raw) > MaxConfigBytes {
		return WorkspaceConfig{}, fmt.Errorf("workspace.toml exceeds maximum size of %d bytes", MaxConfigBytes)
	}
	if !utf8.ValidString(raw) {
		return WorkspaceConfig{}, errors.New("workspace.toml must be valid UTF-8")
	}
	if strings.ContainsRune(raw, 0) {
		return WorkspaceConfig{}, errors.New("workspace.toml contains a NUL byte")
	}

	// Scan raw lines for secret-shaped content (comments or values), exempting
	// only well-formed `secret_key = "<keystore-name>"` reference lines whose
	// value is separately validated below.
	if line, hasSecret := firstConfigSecretLine(raw); hasSecret {
		return WorkspaceConfig{}, fmt.Errorf("workspace.toml line %d looks like a secret; store credentials in Mixtape's keystore instead", line)
	}

	entries, err := parseFlatTOML(raw)
	if err != nil {
		return WorkspaceConfig{}, err
	}

	cfg := WorkspaceConfig{
		Slug: validSlug,
		Mode: SyncModeBackup,
	}
	hasProvider := false

	for _, entry := range entries {
		switch entry.key {
		case "provider":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`provider` must be a string")
			}
			p, pErr := ParseProviderKind(s)
			if pErr != nil {
				return WorkspaceConfig{}, pErr
			}
			cfg.Provider = p
			hasProvider = true
		case "display_name":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`display_name` must be a string")
			}
			cfg.DisplayName = s
		case "mode":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`mode` must be a string")
			}
			m, mErr := ParseSyncMode(s)
			if mErr != nil {
				return WorkspaceConfig{}, mErr
			}
			cfg.Mode = m
		case "machine":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`machine` must be a string")
			}
			cfg.Machine = s
		case "endpoint":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`endpoint` must be a string")
			}
			cfg.Endpoint = s
		case "secret_key":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`secret_key` must be a string")
			}
			cfg.SecretKey = s
		case "external_id":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`external_id` must be a string")
			}
			cfg.ExternalID = s
		case "model":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`model` must be a string")
			}
			cfg.Model = s
		case "provider_name":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`provider_name` must be a string")
			}
			cfg.ProviderName = s
		case "poll_interval_secs":
			n, ok := entry.val.asUint32()
			if !ok {
				return WorkspaceConfig{}, errors.New("`poll_interval_secs` must be a non-negative integer")
			}
			cfg.PollIntervalSecs = n
		case "allow_tailnet":
			b, ok := entry.val.asBool()
			if !ok {
				return WorkspaceConfig{}, errors.New("`allow_tailnet` must be a boolean")
			}
			cfg.AllowTailnet = b
		case "paused":
			b, ok := entry.val.asBool()
			if !ok {
				return WorkspaceConfig{}, errors.New("`paused` must be a boolean")
			}
			cfg.Paused = b
		case "migrated_to":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`migrated_to` must be a string")
			}
			cfg.MigratedTo = s
		case "avatar_color":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`avatar_color` must be a string")
			}
			if s != "" {
				if err := ValidateAvatarColor(s); err != nil {
					return WorkspaceConfig{}, err
				}
				cfg.AvatarColor = strings.ToLower(s)
			}
		case "avatar_variant":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`avatar_variant` must be a string")
			}
			cfg.AvatarVariant = s
		case "avatar_file":
			s, ok := entry.val.asString()
			if !ok {
				return WorkspaceConfig{}, errors.New("`avatar_file` must be a string")
			}
			cfg.AvatarFile = s
		case "skills":
			arr, ok := entry.val.asStringSlice()
			if !ok {
				return WorkspaceConfig{}, errors.New("`skills` must be an array of strings")
			}
			if len(arr) > MaxSkills {
				return WorkspaceConfig{}, fmt.Errorf("`skills` exceeds maximum of %d entries", MaxSkills)
			}
			skills := make([]kernel.Slug, 0, len(arr))
			for _, rawSkill := range arr {
				sk, skErr := kernel.NewSlug(rawSkill)
				if skErr != nil {
					return WorkspaceConfig{}, fmt.Errorf("invalid skill slug %q: %w", rawSkill, skErr)
				}
				skills = append(skills, sk)
			}
			slices.SortFunc(skills, func(a, b kernel.Slug) int {
				return cmp.Compare(string(a), string(b))
			})
			cfg.Skills = slices.Compact(skills)
		default:
			return WorkspaceConfig{}, fmt.Errorf("unknown workspace.toml key %q", entry.key)
		}
	}

	if !hasProvider {
		return WorkspaceConfig{}, errors.New("missing required `provider` field")
	}
	if err := cfg.Validate(); err != nil {
		return WorkspaceConfig{}, err
	}
	return cfg, nil
}

// FormatWorkspaceConfig formats a validated WorkspaceConfig into canonical,
// deterministic workspace.toml text that round-trips cleanly through ParseWorkspaceConfig.
func FormatWorkspaceConfig(cfg WorkspaceConfig) (string, error) {
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	var b strings.Builder
	writeKV := func(k, v string) {
		b.WriteString(k)
		b.WriteString(" = ")
		b.WriteString(v)
		b.WriteByte('\n')
	}

	writeKV("provider", formatTOMLString(cfg.Provider.ID()))
	writeKV("mode", formatTOMLString(cfg.Mode.ID()))
	if cfg.DisplayName != "" {
		writeKV("display_name", formatTOMLString(cfg.DisplayName))
	}
	if cfg.Machine != "" {
		writeKV("machine", formatTOMLString(cfg.Machine))
	}
	if cfg.Endpoint != "" {
		writeKV("endpoint", formatTOMLString(cfg.Endpoint))
	}
	if cfg.SecretKey != "" {
		writeKV("secret_key", formatTOMLString(cfg.SecretKey))
	}
	if cfg.ExternalID != "" {
		writeKV("external_id", formatTOMLString(cfg.ExternalID))
	}
	if cfg.Model != "" {
		writeKV("model", formatTOMLString(cfg.Model))
	}
	if cfg.ProviderName != "" {
		writeKV("provider_name", formatTOMLString(cfg.ProviderName))
	}
	if cfg.PollIntervalSecs != 0 {
		writeKV("poll_interval_secs", strconv.FormatUint(uint64(cfg.PollIntervalSecs), 10))
	}
	if cfg.AllowTailnet {
		writeKV("allow_tailnet", "true")
	}
	if cfg.Paused {
		writeKV("paused", "true")
	}
	if cfg.MigratedTo != "" {
		writeKV("migrated_to", formatTOMLString(cfg.MigratedTo))
	}
	if cfg.AvatarColor != "" {
		writeKV("avatar_color", formatTOMLString(strings.ToLower(cfg.AvatarColor)))
	}
	if cfg.AvatarVariant != "" {
		writeKV("avatar_variant", formatTOMLString(cfg.AvatarVariant))
	}
	if cfg.AvatarFile != "" {
		writeKV("avatar_file", formatTOMLString(cfg.AvatarFile))
	}
	if len(cfg.Skills) > 0 {
		sorted := slices.Clone(cfg.Skills)
		slices.SortFunc(sorted, func(a, b kernel.Slug) int {
			return cmp.Compare(string(a), string(b))
		})
		sorted = slices.Compact(sorted)
		var arr strings.Builder
		arr.WriteByte('[')
		for i, sk := range sorted {
			if i > 0 {
				arr.WriteString(", ")
			}
			arr.WriteString(formatTOMLString(string(sk)))
		}
		arr.WriteByte(']')
		writeKV("skills", arr.String())
	}

	out := b.String()
	if line, hasSecret := firstConfigSecretLine(out); hasSecret {
		return "", fmt.Errorf("formatted workspace.toml line %d looks like a secret", line)
	}
	return out, nil
}

// firstConfigSecretLine runs secret.FirstLine across raw while masking the
// key name on valid `secret_key = "<valid-keystore-name>"` lines and valid
// `external_id = "<prefixed-uuid>"` lines so keystore references and
// structured provider IDs like `agent-22ad25e0-6b93-4f29-a833-b9f0dcfcb936`
// are not misclassified as raw secrets, while any actual token/secret value or
// inline comment is caught.
func firstConfigSecretLine(raw string) (int, bool) {
	lines := strings.Split(raw, "\n")
	masked := make([]string, len(lines))
	for i, line := range lines {
		clean := strings.TrimSuffix(line, "\r")
		if isSafeSecretKeyAssignment(clean) || isSafeExternalIDAssignment(clean) {
			masked[i] = ""
			continue
		}
		masked[i] = clean
	}
	return secret.FirstLine(strings.Join(masked, "\n"))
}

func isSafeExternalIDAssignment(line string) bool {
	trimmed := strings.TrimSpace(line)
	rest, ok := strings.CutPrefix(trimmed, "external_id")
	if !ok {
		return false
	}
	rest = strings.TrimLeft(rest, " \t")
	rest, ok = strings.CutPrefix(rest, "=")
	if !ok {
		return false
	}
	rest = strings.TrimLeft(rest, " \t")
	if len(rest) < 2 {
		return false
	}
	quote := rest[0]
	if quote != '"' && quote != '\'' {
		return false
	}
	end := strings.IndexByte(rest[1:], quote)
	if end < 0 {
		return false
	}
	val := rest[1 : 1+end]
	tail := strings.TrimLeft(rest[2+end:], " \t")
	if tail != "" {
		// Reject trailing comments or garbage on the exempt line so secrets hidden in comments are still scanned.
		return false
	}
	return IsPrefixedUUIDExternalID(val)
}

func isSafeSecretKeyAssignment(line string) bool {
	trimmed := strings.TrimSpace(line)
	rest, ok := strings.CutPrefix(trimmed, "secret_key")
	if !ok {
		return false
	}
	rest = strings.TrimLeft(rest, " \t")
	rest, ok = strings.CutPrefix(rest, "=")
	if !ok {
		return false
	}
	rest = strings.TrimLeft(rest, " \t")
	if len(rest) < 2 {
		return false
	}
	quote := rest[0]
	if quote != '"' && quote != '\'' {
		return false
	}
	end := strings.IndexByte(rest[1:], quote)
	if end < 0 {
		return false
	}
	val := rest[1 : 1+end]
	tail := strings.TrimLeft(rest[2+end:], " \t")
	if tail != "" {
		// Reject trailing comments or garbage on the exempt line so secrets hidden in comments are still scanned.
		return false
	}
	if !ValidSecretKeyName(val) {
		return false
	}
	if _, hasSecret := secret.FirstLine(val); hasSecret || secret.LooksLikeSecret(val) {
		return false
	}
	return true
}

// formatTOMLString formats s as a spec-compliant TOML basic double-quoted string.
func formatTOMLString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

type flatTOMLKind uint8

const (
	flatTOMLString flatTOMLKind = iota + 1
	flatTOMLBool
	flatTOMLUint
	flatTOMLStringArray
)

type flatTOMLValue struct {
	kind    flatTOMLKind
	str     string
	boolVal bool
	uintVal uint64
	arr     []string
}

func (v flatTOMLValue) asString() (string, bool) {
	if v.kind != flatTOMLString {
		return "", false
	}
	return v.str, true
}

func (v flatTOMLValue) asBool() (bool, bool) {
	if v.kind != flatTOMLBool {
		return false, false
	}
	return v.boolVal, true
}

func (v flatTOMLValue) asUint32() (uint32, bool) {
	if v.kind != flatTOMLUint || v.uintVal > uint64(^uint32(0)) {
		return 0, false
	}
	return uint32(v.uintVal), true
}

func (v flatTOMLValue) asStringSlice() ([]string, bool) {
	if v.kind != flatTOMLStringArray {
		return nil, false
	}
	return v.arr, true
}

type flatTOMLEntry struct {
	key string
	val flatTOMLValue
}

type flatTOMLParser struct {
	text string
	pos  int
}

func parseFlatTOML(text string) ([]flatTOMLEntry, error) {
	p := &flatTOMLParser{text: text}
	var out []flatTOMLEntry
	seen := make(map[string]struct{})
	for {
		p.skipWSAndComments()
		if p.pos >= len(p.text) {
			break
		}
		if p.text[p.pos] == '[' {
			return nil, p.errHere("workspace.toml must be a flat table without [sections]")
		}
		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		if _, dup := seen[key]; dup {
			return nil, p.errHere(fmt.Sprintf("duplicate key %q", key))
		}
		seen[key] = struct{}{}

		p.skipInlineSpaces()
		if p.pos >= len(p.text) || p.text[p.pos] != '=' {
			return nil, p.errHere(fmt.Sprintf("expected '=' after key %q", key))
		}
		p.pos++
		p.skipInlineSpaces()

		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		p.skipInlineSpaces()
		if p.pos < len(p.text) && p.text[p.pos] == '#' {
			p.skipComment()
		}
		if p.pos < len(p.text) {
			if p.text[p.pos] == '\r' && p.pos+1 < len(p.text) && p.text[p.pos+1] == '\n' {
				p.pos += 2
			} else if p.text[p.pos] == '\n' {
				p.pos++
			} else {
				return nil, p.errHere(fmt.Sprintf("unexpected trailing characters after %q", key))
			}
		}
		out = append(out, flatTOMLEntry{key: key, val: val})
	}
	return out, nil
}

func (p *flatTOMLParser) lineNumber() int {
	return strings.Count(p.text[:p.pos], "\n") + 1
}

func (p *flatTOMLParser) errHere(msg string) error {
	return fmt.Errorf("workspace.toml line %d: %s", p.lineNumber(), msg)
}

func (p *flatTOMLParser) skipInlineSpaces() {
	for p.pos < len(p.text) && (p.text[p.pos] == ' ' || p.text[p.pos] == '\t') {
		p.pos++
	}
}

func (p *flatTOMLParser) skipComment() {
	for p.pos < len(p.text) && p.text[p.pos] != '\n' {
		p.pos++
	}
}

func (p *flatTOMLParser) skipWSAndComments() {
	for p.pos < len(p.text) {
		switch p.text[p.pos] {
		case ' ', '\t', '\r', '\n':
			p.pos++
		case '#':
			p.skipComment()
		default:
			return
		}
	}
}

func (p *flatTOMLParser) parseKey() (string, error) {
	start := p.pos
	for p.pos < len(p.text) {
		b := p.text[p.pos]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
		if !ok {
			break
		}
		p.pos++
	}
	if p.pos == start {
		return "", p.errHere("expected a key name")
	}
	return p.text[start:p.pos], nil
}

func (p *flatTOMLParser) parseValue() (flatTOMLValue, error) {
	if p.pos >= len(p.text) {
		return flatTOMLValue{}, p.errHere("missing value")
	}
	switch p.text[p.pos] {
	case '"':
		s, err := p.parseBasicString()
		if err != nil {
			return flatTOMLValue{}, err
		}
		return flatTOMLValue{kind: flatTOMLString, str: s}, nil
	case '\'':
		s, err := p.parseLiteralString()
		if err != nil {
			return flatTOMLValue{}, err
		}
		return flatTOMLValue{kind: flatTOMLString, str: s}, nil
	case '[':
		arr, err := p.parseStringArray()
		if err != nil {
			return flatTOMLValue{}, err
		}
		return flatTOMLValue{kind: flatTOMLStringArray, arr: arr}, nil
	default:
		return p.parseBareScalar()
	}
}

func (p *flatTOMLParser) parseBasicString() (string, error) {
	p.pos++ // skip opening '"'
	var b strings.Builder
	for p.pos < len(p.text) {
		c := p.text[p.pos]
		if c == '"' {
			p.pos++
			return b.String(), nil
		}
		if c == '\n' || c == '\r' {
			return "", p.errHere("unterminated string literal")
		}
		if c == '\\' {
			p.pos++
			if p.pos >= len(p.text) {
				return "", p.errHere("unterminated escape sequence")
			}
			esc := p.text[p.pos]
			p.pos++
			switch esc {
			case 'b':
				b.WriteByte('\b')
			case 't':
				b.WriteByte('\t')
			case 'n':
				b.WriteByte('\n')
			case 'f':
				b.WriteByte('\f')
			case 'r':
				b.WriteByte('\r')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			case 'u':
				r, err := p.parseUnicodeEscape(4)
				if err != nil {
					return "", err
				}
				b.WriteRune(r)
			case 'U':
				r, err := p.parseUnicodeEscape(8)
				if err != nil {
					return "", err
				}
				b.WriteRune(r)
			default:
				return "", p.errHere(fmt.Sprintf("unsupported escape \\%c", esc))
			}
			continue
		}
		b.WriteByte(c)
		p.pos++
	}
	return "", p.errHere("unterminated string literal")
}

func (p *flatTOMLParser) parseUnicodeEscape(digits int) (rune, error) {
	if p.pos+digits > len(p.text) {
		return 0, p.errHere("truncated unicode escape")
	}
	rawHex := p.text[p.pos : p.pos+digits]
	p.pos += digits
	v, err := strconv.ParseUint(rawHex, 16, 32)
	if err != nil || v > utf8.MaxRune || (v >= 0xD800 && v <= 0xDFFF) {
		return 0, p.errHere("invalid unicode escape")
	}
	return rune(v), nil
}

func (p *flatTOMLParser) parseLiteralString() (string, error) {
	p.pos++ // skip opening '\''
	start := p.pos
	for p.pos < len(p.text) {
		c := p.text[p.pos]
		if c == '\'' {
			out := p.text[start:p.pos]
			p.pos++
			return out, nil
		}
		if c == '\n' || c == '\r' {
			return "", p.errHere("unterminated literal string")
		}
		p.pos++
	}
	return "", p.errHere("unterminated literal string")
}

func (p *flatTOMLParser) parseStringArray() ([]string, error) {
	p.pos++ // skip '['
	var out []string
	for {
		p.skipWSAndComments()
		if p.pos >= len(p.text) {
			return nil, p.errHere("unterminated array")
		}
		if p.text[p.pos] == ']' {
			p.pos++
			return out, nil
		}
		var elem string
		var err error
		switch p.text[p.pos] {
		case '"':
			elem, err = p.parseBasicString()
		case '\'':
			elem, err = p.parseLiteralString()
		default:
			return nil, p.errHere("array elements must be strings")
		}
		if err != nil {
			return nil, err
		}
		out = append(out, elem)
		p.skipWSAndComments()
		if p.pos >= len(p.text) {
			return nil, p.errHere("unterminated array")
		}
		switch p.text[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return out, nil
		default:
			return nil, p.errHere("expected ',' or ']' in array")
		}
	}
}

func (p *flatTOMLParser) parseBareScalar() (flatTOMLValue, error) {
	start := p.pos
	for p.pos < len(p.text) {
		c := p.text[p.pos]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '#' {
			break
		}
		p.pos++
	}
	tok := p.text[start:p.pos]
	switch tok {
	case "true":
		return flatTOMLValue{kind: flatTOMLBool, boolVal: true}, nil
	case "false":
		return flatTOMLValue{kind: flatTOMLBool, boolVal: false}, nil
	}
	cleaned := strings.ReplaceAll(tok, "_", "")
	if cleaned == "" || strings.HasPrefix(tok, "_") || strings.HasSuffix(tok, "_") || strings.Contains(tok, "__") {
		return flatTOMLValue{}, p.errHere(fmt.Sprintf("invalid value %q", tok))
	}
	if !allASCIIDigits(cleaned) {
		return flatTOMLValue{}, p.errHere(fmt.Sprintf("invalid value %q", tok))
	}
	n, err := strconv.ParseUint(cleaned, 10, 64)
	if err != nil {
		return flatTOMLValue{}, p.errHere(fmt.Sprintf("integer out of range: %q", tok))
	}
	return flatTOMLValue{kind: flatTOMLUint, uintVal: n}, nil
}
