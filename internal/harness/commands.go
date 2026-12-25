package harness

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// DefFormat identifies how a folder of slash commands is formatted.
type DefFormat int

const (
	// DefFormatClaude is Claude Code's <name>.md format (also read by Grok Build and Pi for commands).
	DefFormatClaude DefFormat = iota
	// DefFormatOpenCode is OpenCode's <name>.md format.
	DefFormatOpenCode
)

// EntryName returns the filename for a definition named name in this format.
func (f DefFormat) EntryName(name string) string {
	switch f {
	case DefFormatClaude, DefFormatOpenCode:
		return name + ".md"
	}
	return name + ".md"
}

// ID returns the canonical lowercase identifier for this format.
func (f DefFormat) ID() string {
	switch f {
	case DefFormatClaude:
		return "claude"
	case DefFormatOpenCode:
		return "opencode"
	}
	return ""
}

// CommandFormat returns the DefFormat for a home slash-commands directory.
func CommandFormat(dir string) (DefFormat, bool) {
	switch dir {
	case ".claude/commands", ".grok/commands", ".agents/commands", ".cursor/commands", ".pi/agent/prompts":
		return DefFormatClaude, true
	case ".config/opencode/commands":
		return DefFormatOpenCode, true
	default:
		return 0, false
	}
}

// FormatOf returns the DefFormat for dir given definition kind.
func FormatOf(kind DefKind, dir string) (DefFormat, bool) {
	switch kind {
	case DefKindCommand:
		return CommandFormat(dir)
	}
	return 0, false
}

// RenderedKind classifies the output of RenderDefinition.
type RenderedKind int

const (
	// RenderedStore means the harness reads the store file directly via a symlink.
	RenderedStore RenderedKind = iota
	// RenderedFile means Mixtape renders a harness-specific file in Bytes.
	RenderedFile
	// RenderedSkip means the definition cannot be rendered without changing semantics.
	RenderedSkip
)

// Rendered is the result of RenderDefinition.
type Rendered struct {
	Kind   RenderedKind
	Bytes  []byte
	Reason string
}

var openCodeCommandKeys = []string{
	"description",
	"argument-hint",
	"allowed-tools",
	"model",
	"disable-model-invocation",
}

// RenderDefinition renders a store definition named name for format.
func RenderDefinition(kind DefKind, format DefFormat, name string, def *Definition) Rendered {
	if format == DefFormatClaude {
		return Rendered{Kind: RenderedStore}
	}
	var portable []string
	var agent string
	switch {
	case kind == DefKindCommand && format == DefFormatOpenCode:
		portable = openCodeCommandKeys
		agent = "OpenCode"
	default:
		return Rendered{
			Kind:   RenderedSkip,
			Reason: "this agent's commands have no format Mixtape writes",
		}
	}

	var left []string
	for _, k := range def.Keys {
		if !slices.Contains(portable, k) {
			left = append(left, k)
		}
	}
	if len(left) > 0 {
		return Rendered{
			Kind:   RenderedSkip,
			Reason: fmt.Sprintf("it sets %s, which %s has no way to carry over", quotedList(left), agent),
		}
	}

	madeBy := fmt.Sprintf("Made by Mixtape from %s/%s.md; edit it there.", kind.StoreDir(), name)
	switch format {
	case DefFormatOpenCode:
		desc, ok := def.Description()
		if !ok {
			desc = name
		}
		var out strings.Builder
		out.WriteString("---\n# ")
		out.WriteString(madeBy)
		out.WriteString("\ndescription: ")
		out.WriteString(quoteJSONString(desc))
		out.WriteByte('\n')
		out.WriteString("---\n")
		out.WriteString(def.Body)
		return Rendered{Kind: RenderedFile, Bytes: []byte(out.String())}
	case DefFormatClaude:
		return Rendered{Kind: RenderedStore}
	}
	return Rendered{Kind: RenderedStore}
}

func quotedList(items []string) string {
	q := make([]string, len(items))
	for i, k := range items {
		q[i] = "`" + k + "`"
	}
	switch len(q) {
	case 0:
		return ""
	case 1:
		return q[0]
	default:
		return strings.Join(q[:len(q)-1], ", ") + " and " + q[len(q)-1]
	}
}

// ToStore converts a slash command file found in format back into Mixtape's store format.
func ToStore(kind DefKind, format DefFormat, name, text string) (string, error) {
	_ = name
	var description string
	hasDescription := false
	var body string

	switch format {
	case DefFormatClaude:
		if _, err := ParseDefinition(text); err != nil {
			return "", err
		}
		return text, nil
	case DefFormatOpenCode:
		def, err := ParseDefinition(text)
		if err != nil {
			return "", err
		}
		var portable []string
		switch kind {
		case DefKindCommand:
			portable = []string{"description"}
		}
		var left []string
		for _, k := range def.Keys {
			if !slices.Contains(portable, k) {
				left = append(left, k)
			}
		}
		if len(left) > 0 {
			return "", fmt.Errorf("it sets %s, which Mixtape's format has no way to carry", quotedList(left))
		}
		description, hasDescription = def.Description()
		body = def.Body
	}

	var out strings.Builder
	out.WriteString("---\n")
	if hasDescription {
		out.WriteString("description: ")
		out.WriteString(quoteJSONString(description))
		out.WriteByte('\n')
	}
	out.WriteString("---\n")
	out.WriteString(body)
	res := out.String()
	if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res, nil
}

// ParseDefinition reads a Claude Code store slash command Markdown file into a Definition.
func ParseDefinition(text string) (*Definition, error) {
	front, hasFront, body, err := SplitFrontmatter(text)
	if err != nil {
		return nil, err
	}
	def := &Definition{
		Fields: make(map[string]string),
		Tools:  make(map[string][]string),
		Body:   body,
	}
	if !hasFront || strings.TrimSpace(front) == "" {
		return def, nil
	}
	mapped, err := parseYAMLMapping(front)
	if err != nil {
		quoted := QuotePlainValues(front)
		var err2 error
		mapped, err2 = parseYAMLMapping(quoted)
		if err2 != nil {
			if err.Error() == "not a mapping" {
				return nil, errors.New("its frontmatter isn't a list of keys")
			}
			return nil, fmt.Errorf("its frontmatter isn't valid YAML: %w", err)
		}
	}
	if mapped.kind != yamlMap {
		return nil, errors.New("its frontmatter isn't a list of keys")
	}

	tools := make(map[string][]string)
	for _, key := range mapped.keys {
		v := mapped.vals[key]
		switch v.kind {
		case yamlString:
			if key == "tools" || key == "allowed-tools" {
				tools[key] = splitTools(v.str)
			} else {
				def.Fields[key] = v.str
			}
		case yamlSeq:
			var names []string
			for _, item := range v.seq {
				if item.kind == yamlString {
					names = append(names, splitTools(item.str)...)
				}
			}
			tools[key] = names
		case yamlBool, yamlNumber:
			def.Fields[key] = v.str
		case yamlNull, yamlMap:
		}
		def.Keys = append(def.Keys, key)
	}
	for k, v := range tools {
		if k == "tools" || k == "allowed-tools" || k == "disallowedTools" {
			def.Tools[k] = v
		}
	}
	return def, nil
}

func splitTools(s string) []string {
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				if item := strings.TrimSpace(s[start:i]); item != "" {
					out = append(out, item)
				}
				start = i + 1
			}
		}
	}
	if item := strings.TrimSpace(s[start:]); item != "" {
		out = append(out, item)
	}
	return out
}

// QuotePlainValues quotes plain "key: value" lines so unquoted colons in descriptions parse cleanly.
func QuotePlainValues(yamlText string) string {
	lines := splitRustLines(yamlText)
	for i, line := range lines {
		key, rawVal, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		val := strings.TrimSpace(rawVal)
		plainKey := key != "" && key[0] != ' ' && key[0] != '\t' && key[0] != '-' && key[0] != '#'
		already := val == "" || strings.ContainsRune(`"'[{|>&*`, rune(val[0]))
		if plainKey && !already {
			escaped := strings.ReplaceAll(strings.ReplaceAll(val, `\`, `\\`), `"`, `\"`)
			lines[i] = key + `: "` + escaped + `"`
		}
	}
	return strings.Join(lines, "\n")
}
