package routines

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// ParseRoutineConfig parses a schema-v1 routine.toml document for slug into a
// validated RoutineConfig.
//
// It strictly rejects unknown keys, unknown sections, duplicate keys/sections,
// nested/dotted tables, array-of-tables, non-UTF-8 or NUL bytes, oversized
// input, raw filesystem paths in `project`, and any secret-shaped content.
func ParseRoutineConfig(slug kernel.Slug, raw string) (RoutineConfig, error) {
	validSlug, err := kernel.NewSlug(string(slug))
	if err != nil {
		return RoutineConfig{}, fmt.Errorf("invalid routine slug: %w", err)
	}
	if len(raw) > MaxConfigBytes {
		return RoutineConfig{}, fmt.Errorf("routine.toml exceeds maximum size of %d bytes", MaxConfigBytes)
	}
	if !utf8.ValidString(raw) {
		return RoutineConfig{}, errors.New("routine.toml must be valid UTF-8")
	}
	if strings.ContainsRune(raw, 0) {
		return RoutineConfig{}, errors.New("routine.toml contains a NUL byte")
	}
	if line, hasSecret := secret.FirstLine(raw); hasSecret {
		return RoutineConfig{}, fmt.Errorf("routine.toml line %d looks like a secret; credentials must never be stored in routines", line)
	}

	entries, err := parseRoutineTOML(raw)
	if err != nil {
		return RoutineConfig{}, err
	}

	cfg := RoutineConfig{
		Slug: validSlug,
	}
	hasSchema := false
	hasSource := false
	hasTitle := false
	hasScheduleType := false

	for _, entry := range entries {
		switch entry.section {
		case "":
			if err := applyTopLevelEntry(&cfg, entry, &hasSchema, &hasSource, &hasTitle); err != nil {
				return RoutineConfig{}, err
			}
		case "schedule":
			if err := applyScheduleEntry(&cfg.Schedule, entry, &hasScheduleType); err != nil {
				return RoutineConfig{}, err
			}
		case "execution":
			if err := applyExecutionEntry(&cfg.Execution, entry); err != nil {
				return RoutineConfig{}, err
			}
		case "workspace_strategy":
			if err := applyWorkspaceStrategyEntry(&cfg.WorkspaceStrategy, entry); err != nil {
				return RoutineConfig{}, err
			}
		case "model":
			if err := applyModelEntry(&cfg.Model, entry); err != nil {
				return RoutineConfig{}, err
			}
		default:
			return RoutineConfig{}, fmt.Errorf("unknown routine.toml section [%s]", entry.section)
		}
	}

	if !hasSchema {
		return RoutineConfig{}, errors.New("missing required `schema` field")
	}
	if !hasSource {
		return RoutineConfig{}, errors.New("missing required `source` field")
	}
	if !hasTitle {
		return RoutineConfig{}, errors.New("missing required `title` field")
	}
	if !hasScheduleType {
		return RoutineConfig{}, errors.New("missing required `schedule.type` field")
	}
	if err := cfg.Validate(); err != nil {
		return RoutineConfig{}, err
	}
	return cfg, nil
}

func applyTopLevelEntry(cfg *RoutineConfig, entry tomlEntry, hasSchema, hasSource, hasTitle *bool) error {
	switch entry.key {
	case "schema":
		n, ok := entry.val.asInt64()
		if !ok {
			return errors.New("`schema` must be a non-negative integer")
		}
		if n != SchemaVersion {
			return fmt.Errorf("unsupported routine.toml schema %d (expected %d)", n, SchemaVersion)
		}
		cfg.Schema = SchemaVersion
		*hasSchema = true
	case "source":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`source` must be a string")
		}
		src, err := ParseSourceKind(s)
		if err != nil {
			return err
		}
		cfg.Source = src
		*hasSource = true
	case "machine":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`machine` must be a string")
		}
		cfg.Machine = s
	case "external_id":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`external_id` must be a string")
		}
		cfg.ExternalID = s
	case "title":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`title` must be a string")
		}
		cfg.Title = s
		*hasTitle = true
	case "enabled":
		b, ok := entry.val.asBool()
		if !ok {
			return errors.New("`enabled` must be a boolean")
		}
		cfg.Enabled = b
	case "project":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`project` must be a string")
		}
		cfg.Project = s
	case "has_gate_script":
		b, ok := entry.val.asBool()
		if !ok {
			return errors.New("`has_gate_script` must be a boolean")
		}
		cfg.HasGateScript = b
	case "has_webhook_trigger":
		b, ok := entry.val.asBool()
		if !ok {
			return errors.New("`has_webhook_trigger` must be a boolean")
		}
		cfg.HasWebhookTrigger = b
	case "created_by":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`created_by` must be a string")
		}
		cfg.CreatedBy = s
	case "creation_source":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`creation_source` must be a string")
		}
		cfg.CreationSource = s
	default:
		return fmt.Errorf("unknown routine.toml key %q", entry.key)
	}
	return nil
}

func applyScheduleEntry(spec *ScheduleSpec, entry tomlEntry, hasType *bool) error {
	switch entry.key {
	case "type":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`schedule.type` must be a string")
		}
		t, err := ParseScheduleType(s)
		if err != nil {
			return err
		}
		spec.Type = t
		*hasType = true
	case "every_ms":
		n, ok := entry.val.asInt64()
		if !ok {
			return errors.New("`schedule.every_ms` must be a non-negative integer")
		}
		spec.EveryMS = n
	case "time_of_day":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`schedule.time_of_day` must be a string")
		}
		spec.TimeOfDay = s
	case "weekdays":
		arr, ok := entry.val.asIntSlice()
		if !ok {
			return errors.New("`schedule.weekdays` must be an array of integers")
		}
		if len(arr) > MaxWeekdays {
			return fmt.Errorf("`schedule.weekdays` exceeds maximum of %d entries", MaxWeekdays)
		}
		spec.Weekdays = cloneWeekdaysSorted(arr)
	case "run_at":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`schedule.run_at` must be a string")
		}
		spec.RunAt = s
	case "cron":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`schedule.cron` must be a string")
		}
		spec.Cron = s
	case "timezone":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`schedule.timezone` must be a string")
		}
		spec.Timezone = s
	case "event":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`schedule.event` must be a string")
		}
		spec.Event = s
	case "has_signature":
		b, ok := entry.val.asBool()
		if !ok {
			return errors.New("`schedule.has_signature` must be a boolean")
		}
		spec.HasSignature = b
	case "max_delivery_age_minutes":
		n, ok := entry.val.asInt64()
		if !ok {
			return errors.New("`schedule.max_delivery_age_minutes` must be a non-negative integer")
		}
		spec.MaxDeliveryAgeMinutes = n
	default:
		return fmt.Errorf("unknown routine.toml key `schedule.%s`", entry.key)
	}
	return nil
}

func applyExecutionEntry(spec *ExecutionSpec, entry tomlEntry) error {
	s, ok := entry.val.asString()
	if !ok {
		return fmt.Errorf("`execution.%s` must be a string", entry.key)
	}
	switch entry.key {
	case "runtime_mode":
		spec.RuntimeMode = s
	case "interaction_mode":
		spec.InteractionMode = s
	case "thread_mode":
		spec.ThreadMode = s
	case "send_mode":
		spec.SendMode = s
	case "thread_id":
		spec.ThreadID = s
	default:
		return fmt.Errorf("unknown routine.toml key `execution.%s`", entry.key)
	}
	return nil
}

func applyWorkspaceStrategyEntry(spec *WorkspaceStrategySpec, entry tomlEntry) error {
	switch entry.key {
	case "type":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`workspace_strategy.type` must be a string")
		}
		spec.Type = s
	case "base_ref":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`workspace_strategy.base_ref` must be a string")
		}
		spec.BaseRef = s
	case "start_from_origin":
		b, ok := entry.val.asBool()
		if !ok {
			return errors.New("`workspace_strategy.start_from_origin` must be a boolean")
		}
		spec.StartFromOrigin = b
	default:
		return fmt.Errorf("unknown routine.toml key `workspace_strategy.%s`", entry.key)
	}
	return nil
}

func applyModelEntry(spec *ModelSpec, entry tomlEntry) error {
	switch entry.key {
	case "provider":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`model.provider` must be a string")
		}
		spec.Provider = s
	case "instance_id":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`model.instance_id` must be a string")
		}
		spec.InstanceID = s
	case "model":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`model.model` must be a string")
		}
		spec.Model = s
	case "reasoning_effort":
		s, ok := entry.val.asString()
		if !ok {
			return errors.New("`model.reasoning_effort` must be a string")
		}
		spec.ReasoningEffort = s
	case "fast_mode":
		b, ok := entry.val.asBool()
		if !ok {
			return errors.New("`model.fast_mode` must be a boolean")
		}
		v := b
		spec.FastMode = &v
	default:
		return fmt.Errorf("unknown routine.toml key `model.%s`", entry.key)
	}
	return nil
}

// FormatRoutineConfig formats a validated RoutineConfig into canonical,
// deterministic routine.toml text that round-trips cleanly through ParseRoutineConfig.
func FormatRoutineConfig(cfg RoutineConfig) (string, error) {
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
	writeBool := func(k string, v bool) {
		if v {
			writeKV(k, "true")
		} else {
			writeKV(k, "false")
		}
	}

	writeKV("schema", strconv.Itoa(cfg.Schema))
	writeKV("source", formatTOMLString(cfg.Source.ID()))
	if cfg.Machine != "" {
		writeKV("machine", formatTOMLString(cfg.Machine))
	}
	if cfg.ExternalID != "" {
		writeKV("external_id", formatTOMLString(cfg.ExternalID))
	}
	writeKV("title", formatTOMLString(cfg.Title))
	writeBool("enabled", cfg.Enabled)
	if cfg.Project != "" {
		writeKV("project", formatTOMLString(cfg.Project))
	}
	if cfg.HasGateScript {
		writeKV("has_gate_script", "true")
	}
	if cfg.HasWebhookTrigger {
		writeKV("has_webhook_trigger", "true")
	}
	if cfg.CreatedBy != "" {
		writeKV("created_by", formatTOMLString(cfg.CreatedBy))
	}
	if cfg.CreationSource != "" {
		writeKV("creation_source", formatTOMLString(cfg.CreationSource))
	}

	b.WriteString("\n[schedule]\n")
	writeKV("type", formatTOMLString(cfg.Schedule.Type.ID()))
	if cfg.Schedule.EveryMS > 0 {
		writeKV("every_ms", strconv.FormatInt(cfg.Schedule.EveryMS, 10))
	}
	if cfg.Schedule.TimeOfDay != "" {
		writeKV("time_of_day", formatTOMLString(cfg.Schedule.TimeOfDay))
	}
	if len(cfg.Schedule.Weekdays) > 0 {
		sorted := cloneWeekdaysSorted(cfg.Schedule.Weekdays)
		var arr strings.Builder
		arr.WriteByte('[')
		for i, wd := range sorted {
			if i > 0 {
				arr.WriteString(", ")
			}
			arr.WriteString(strconv.Itoa(wd))
		}
		arr.WriteByte(']')
		writeKV("weekdays", arr.String())
	}
	if cfg.Schedule.RunAt != "" {
		writeKV("run_at", formatTOMLString(cfg.Schedule.RunAt))
	}
	if cfg.Schedule.Cron != "" {
		writeKV("cron", formatTOMLString(cfg.Schedule.Cron))
	}
	if cfg.Schedule.Timezone != "" {
		writeKV("timezone", formatTOMLString(cfg.Schedule.Timezone))
	}
	if cfg.Schedule.Event != "" {
		writeKV("event", formatTOMLString(cfg.Schedule.Event))
	}
	if cfg.Schedule.HasSignature {
		writeKV("has_signature", "true")
	}
	if cfg.Schedule.MaxDeliveryAgeMinutes > 0 {
		writeKV("max_delivery_age_minutes", strconv.FormatInt(cfg.Schedule.MaxDeliveryAgeMinutes, 10))
	}

	if !cfg.Execution.IsZero() {
		b.WriteString("\n[execution]\n")
		if cfg.Execution.RuntimeMode != "" {
			writeKV("runtime_mode", formatTOMLString(cfg.Execution.RuntimeMode))
		}
		if cfg.Execution.InteractionMode != "" {
			writeKV("interaction_mode", formatTOMLString(cfg.Execution.InteractionMode))
		}
		if cfg.Execution.ThreadMode != "" {
			writeKV("thread_mode", formatTOMLString(cfg.Execution.ThreadMode))
		}
		if cfg.Execution.SendMode != "" {
			writeKV("send_mode", formatTOMLString(cfg.Execution.SendMode))
		}
		if cfg.Execution.ThreadID != "" {
			writeKV("thread_id", formatTOMLString(cfg.Execution.ThreadID))
		}
	}

	if !cfg.WorkspaceStrategy.IsZero() {
		b.WriteString("\n[workspace_strategy]\n")
		if cfg.WorkspaceStrategy.Type != "" {
			writeKV("type", formatTOMLString(cfg.WorkspaceStrategy.Type))
		}
		if cfg.WorkspaceStrategy.BaseRef != "" {
			writeKV("base_ref", formatTOMLString(cfg.WorkspaceStrategy.BaseRef))
		}
		if cfg.WorkspaceStrategy.StartFromOrigin {
			writeKV("start_from_origin", "true")
		}
	}

	if !cfg.Model.IsZero() {
		b.WriteString("\n[model]\n")
		if cfg.Model.Provider != "" {
			writeKV("provider", formatTOMLString(cfg.Model.Provider))
		}
		if cfg.Model.InstanceID != "" {
			writeKV("instance_id", formatTOMLString(cfg.Model.InstanceID))
		}
		if cfg.Model.Model != "" {
			writeKV("model", formatTOMLString(cfg.Model.Model))
		}
		if cfg.Model.ReasoningEffort != "" {
			writeKV("reasoning_effort", formatTOMLString(cfg.Model.ReasoningEffort))
		}
		if cfg.Model.FastMode != nil {
			writeBool("fast_mode", *cfg.Model.FastMode)
		}
	}

	out := b.String()
	if len(out) > MaxConfigBytes {
		return "", fmt.Errorf("formatted routine.toml exceeds maximum size of %d bytes", MaxConfigBytes)
	}
	if line, hasSecret := secret.FirstLine(out); hasSecret {
		return "", fmt.Errorf("%w: formatted routine.toml line %d looks like a secret", errSecretInConfig, line)
	}
	return out, nil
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

type tomlValueKind uint8

const (
	tomlString tomlValueKind = iota + 1
	tomlBool
	tomlInt
	tomlIntArray
)

type tomlValue struct {
	kind    tomlValueKind
	str     string
	boolVal bool
	intVal  int64
	intArr  []int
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

func (v tomlValue) asInt64() (int64, bool) {
	if v.kind != tomlInt || v.intVal < 0 {
		return 0, false
	}
	return v.intVal, true
}

func (v tomlValue) asIntSlice() ([]int, bool) {
	if v.kind != tomlIntArray {
		return nil, false
	}
	return v.intArr, true
}

type tomlEntry struct {
	section string
	key     string
	val     tomlValue
}

type routineTOMLParser struct {
	text string
	pos  int
}

func parseRoutineTOML(text string) ([]tomlEntry, error) {
	p := &routineTOMLParser{text: text}
	var out []tomlEntry
	currentSection := ""
	seenSections := make(map[string]struct{})
	seenKeys := make(map[string]struct{})

	for {
		p.skipWSAndComments()
		if p.pos >= len(p.text) {
			break
		}
		if p.text[p.pos] == '[' {
			sec, err := p.parseSectionHeader()
			if err != nil {
				return nil, err
			}
			if _, dup := seenSections[sec]; dup {
				return nil, p.errHere(fmt.Sprintf("duplicate section [%s]", sec))
			}
			seenSections[sec] = struct{}{}
			currentSection = sec
			continue
		}

		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		fullKey := currentSection + "." + key
		if _, dup := seenKeys[fullKey]; dup {
			return nil, p.errHere(fmt.Sprintf("duplicate key %q", key))
		}
		seenKeys[fullKey] = struct{}{}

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
		out = append(out, tomlEntry{section: currentSection, key: key, val: val})
	}
	return out, nil
}

func (p *routineTOMLParser) lineNumber() int {
	return strings.Count(p.text[:p.pos], "\n") + 1
}

func (p *routineTOMLParser) errHere(msg string) error {
	return fmt.Errorf("routine.toml line %d: %s", p.lineNumber(), msg)
}

func (p *routineTOMLParser) skipInlineSpaces() {
	for p.pos < len(p.text) && (p.text[p.pos] == ' ' || p.text[p.pos] == '\t') {
		p.pos++
	}
}

func (p *routineTOMLParser) skipComment() {
	for p.pos < len(p.text) && p.text[p.pos] != '\n' {
		p.pos++
	}
}

func (p *routineTOMLParser) skipWSAndComments() {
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

func (p *routineTOMLParser) parseSectionHeader() (string, error) {
	p.pos++ // skip '['
	if p.pos < len(p.text) && p.text[p.pos] == '[' {
		return "", p.errHere("array-of-tables headers [[...]] are not supported")
	}
	p.skipInlineSpaces()
	name, err := p.parseKey()
	if err != nil {
		return "", p.errHere("expected section name")
	}
	p.skipInlineSpaces()
	if p.pos >= len(p.text) || p.text[p.pos] != ']' {
		return "", p.errHere("expected ']' after section name")
	}
	p.pos++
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
			return "", p.errHere(fmt.Sprintf("unexpected trailing characters after [%s]", name))
		}
	}
	return name, nil
}

func (p *routineTOMLParser) parseKey() (string, error) {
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

func (p *routineTOMLParser) parseValue() (tomlValue, error) {
	if p.pos >= len(p.text) {
		return tomlValue{}, p.errHere("missing value")
	}
	switch p.text[p.pos] {
	case '"':
		s, err := p.parseBasicString()
		if err != nil {
			return tomlValue{}, err
		}
		return tomlValue{kind: tomlString, str: s}, nil
	case '\'':
		s, err := p.parseLiteralString()
		if err != nil {
			return tomlValue{}, err
		}
		return tomlValue{kind: tomlString, str: s}, nil
	case '[':
		arr, err := p.parseIntArray()
		if err != nil {
			return tomlValue{}, err
		}
		return tomlValue{kind: tomlIntArray, intArr: arr}, nil
	default:
		return p.parseBareScalar()
	}
}

func (p *routineTOMLParser) parseBasicString() (string, error) {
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

func (p *routineTOMLParser) parseUnicodeEscape(digits int) (rune, error) {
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

func (p *routineTOMLParser) parseLiteralString() (string, error) {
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

func (p *routineTOMLParser) parseIntArray() ([]int, error) {
	p.pos++ // skip '['
	var out []int
	for {
		p.skipWSAndComments()
		if p.pos >= len(p.text) {
			return nil, p.errHere("unterminated array")
		}
		if p.text[p.pos] == ']' {
			p.pos++
			return out, nil
		}
		start := p.pos
		for p.pos < len(p.text) {
			c := p.text[p.pos]
			if c == ',' || c == ']' || c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '#' {
				break
			}
			p.pos++
		}
		tok := p.text[start:p.pos]
		n, err := parseNonNegIntToken(tok)
		if err != nil {
			return nil, p.errHere(fmt.Sprintf("array element must be a non-negative integer: %q", tok))
		}
		if n > 1000 {
			return nil, p.errHere(fmt.Sprintf("array integer out of range: %q", tok))
		}
		out = append(out, int(n))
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

func (p *routineTOMLParser) parseBareScalar() (tomlValue, error) {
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
		return tomlValue{kind: tomlBool, boolVal: true}, nil
	case "false":
		return tomlValue{kind: tomlBool, boolVal: false}, nil
	}
	n, err := parseNonNegIntToken(tok)
	if err != nil {
		return tomlValue{}, p.errHere(fmt.Sprintf("invalid value %q", tok))
	}
	return tomlValue{kind: tomlInt, intVal: n}, nil
}

func parseNonNegIntToken(tok string) (int64, error) {
	if tok == "" || strings.HasPrefix(tok, "_") || strings.HasSuffix(tok, "_") || strings.Contains(tok, "__") {
		return 0, errors.New("invalid integer token")
	}
	cleaned := strings.ReplaceAll(tok, "_", "")
	if cleaned == "" {
		return 0, errors.New("invalid integer token")
	}
	for i := range len(cleaned) {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			return 0, errors.New("invalid integer token")
		}
	}
	n, err := strconv.ParseInt(cleaned, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("integer out of range")
	}
	return n, nil
}
