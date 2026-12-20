// Package harness defines where each agent harness reads its skills, instructions, hooks,
// commands, subagents, and MCP servers, along with the pure formats Mixtape uses to write
// them (current bytes + desired entries -> new bytes).
//
// Nothing in production code does I/O: no filesystem, environment, network, or subprocess
// access. Every formatter is a pure transformation preserving unrelated user entries,
// key order, comments, and formatting.
package harness

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

// BuiltinServer is the slug name of the built-in Core Mixtape MCP server.
const BuiltinServer = "mixtape"

// Kind identifies an agent harness or host whose config Mixtape manages.
type Kind int

const (
	// HarnessClaudeCode is Claude Code.
	HarnessClaudeCode Kind = iota
	// HarnessCodex is OpenAI Codex.
	HarnessCodex
	// HarnessOpenCode is OpenCode.
	HarnessOpenCode
	// HarnessPi is Pi.
	HarnessPi
	// HarnessAntigravity is Antigravity.
	HarnessAntigravity
	// HarnessAmp is Amp.
	HarnessAmp
	// HarnessMuse is Muse Code.
	HarnessMuse
	// HarnessGrok is Grok Build.
	HarnessGrok
	// HarnessCursor is Cursor.
	HarnessCursor
	// HarnessGemini is Gemini CLI.
	HarnessGemini
	// HarnessCopilot is GitHub Copilot CLI.
	HarnessCopilot
	// HarnessKiro is Kiro.
	HarnessKiro
	// HarnessT3 is T3 Code.
	HarnessT3
	// HarnessHerdr is Herdr.
	HarnessHerdr
	// HarnessClaudeDesktop is Claude Desktop.
	HarnessClaudeDesktop
)

// AllKinds lists every Kind in canonical layout order.
var AllKinds = []Kind{
	HarnessClaudeCode,
	HarnessCodex,
	HarnessOpenCode,
	HarnessPi,
	HarnessAntigravity,
	HarnessAmp,
	HarnessMuse,
	HarnessGrok,
	HarnessCursor,
	HarnessGemini,
	HarnessCopilot,
	HarnessKiro,
	HarnessT3,
	HarnessHerdr,
	HarnessClaudeDesktop,
}

// ID returns the stable kebab-case identifier used in files and URLs.
func (k Kind) ID() string {
	switch k {
	case HarnessClaudeCode:
		return "claude-code"
	case HarnessClaudeDesktop:
		return "claude-desktop"
	case HarnessCodex:
		return "codex"
	case HarnessOpenCode:
		return "open-code"
	case HarnessPi:
		return "pi"
	case HarnessAntigravity:
		return "antigravity"
	case HarnessAmp:
		return "amp"
	case HarnessMuse:
		return "muse"
	case HarnessGrok:
		return "grok"
	case HarnessCursor:
		return "cursor"
	case HarnessGemini:
		return "gemini"
	case HarnessCopilot:
		return "copilot"
	case HarnessKiro:
		return "kiro"
	case HarnessT3:
		return "t3"
	case HarnessHerdr:
		return "herdr"
	}
	return ""
}

// IsHost reports whether k is a host or MCP-only desktop client without local skill folders.
func (k Kind) IsHost() bool {
	return k == HarnessT3 || k == HarnessHerdr || k == HarnessClaudeDesktop
}

// DisplayName returns the human-readable name shown in the UI.
func (k Kind) DisplayName() string {
	switch k {
	case HarnessClaudeCode:
		return "Claude Code"
	case HarnessClaudeDesktop:
		return "Claude Desktop"
	case HarnessCodex:
		return "Codex"
	case HarnessOpenCode:
		return "OpenCode"
	case HarnessPi:
		return "Pi"
	case HarnessAntigravity:
		return "Antigravity"
	case HarnessAmp:
		return "Amp"
	case HarnessMuse:
		return "Muse"
	case HarnessGrok:
		return "Grok Build"
	case HarnessCursor:
		return "Cursor"
	case HarnessGemini:
		return "Gemini CLI"
	case HarnessCopilot:
		return "Copilot CLI"
	case HarnessKiro:
		return "Kiro"
	case HarnessT3:
		return "T3 Code"
	case HarnessHerdr:
		return "Herdr"
	}
	return ""
}

// String implements fmt.Stringer using DisplayName.
func (k Kind) String() string {
	return k.DisplayName()
}

// ParseKind parses a kebab-case harness identifier into a Kind.
func ParseKind(id string) (Kind, error) {
	for _, k := range AllKinds {
		if k.ID() == id {
			return k, nil
		}
	}
	return 0, fmt.Errorf("unknown harness %q", id)
}

const maxSlugLen = 64

// Slug is a validated lowercase kebab-case name (1..=64 bytes of a-z, 0-9, and single hyphens).
type Slug struct {
	value string
}

// NewSlug validates and constructs a Slug.
func NewSlug(value string) (Slug, error) {
	if value == "" {
		return Slug{}, fmt.Errorf("invalid name %q: must not be empty", value)
	}
	if len(value) > maxSlugLen {
		return Slug{}, fmt.Errorf("invalid name %q: must be at most 64 characters", value)
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '-' {
			return Slug{}, fmt.Errorf("invalid name %q: may contain only a-z, 0-9 and hyphens", value)
		}
	}
	if strings.HasPrefix(value, "-") || strings.HasSuffix(value, "-") || strings.Contains(value, "--") {
		return Slug{}, fmt.Errorf("invalid name %q: hyphens must sit between letters or digits", value)
	}
	return Slug{value: value}, nil
}

// MustSlug validates and constructs a Slug, panicking if invalid.
func MustSlug(value string) Slug {
	s, err := NewSlug(value)
	if err != nil {
		panic(err)
	}
	return s
}

// String returns the underlying slug string.
func (s Slug) String() string {
	return s.value
}

// HookEvent identifies when a hook runs in Mixtape's canonical vocabulary.
type HookEvent int

const (
	// HookSessionStart fires when an agent session starts.
	HookSessionStart HookEvent = iota
	// HookUserPrompt fires when the user submits a prompt.
	HookUserPrompt
	// HookPreToolUse fires before a tool runs.
	HookPreToolUse
	// HookPostToolUse fires after a tool runs.
	HookPostToolUse
	// HookStop fires when the agent stops.
	HookStop
)

// AllHookEvents lists every HookEvent in canonical order.
var AllHookEvents = []HookEvent{
	HookSessionStart,
	HookUserPrompt,
	HookPreToolUse,
	HookPostToolUse,
	HookStop,
}

// ID returns the hook.toml kebab-case event name.
func (e HookEvent) ID() string {
	switch e {
	case HookSessionStart:
		return "session-start"
	case HookUserPrompt:
		return "user-prompt"
	case HookPreToolUse:
		return "pre-tool-use"
	case HookPostToolUse:
		return "post-tool-use"
	case HookStop:
		return "stop"
	}
	return ""
}

// ClaudeAgentsMD configures when Claude Code reads a project's AGENTS.md file.
type ClaudeAgentsMD int

const (
	// ClaudeAgentsMDWhenNoClaudeMD reads AGENTS.md only when no CLAUDE.md exists.
	ClaudeAgentsMDWhenNoClaudeMD ClaudeAgentsMD = iota
	// ClaudeAgentsMDAlongside reads AGENTS.md alongside CLAUDE.md.
	ClaudeAgentsMDAlongside
	// ClaudeAgentsMDNever never reads AGENTS.md via the builtin plugin.
	ClaudeAgentsMDNever
)

// AllClaudeAgentsMD lists all ClaudeAgentsMD values in canonical order.
var AllClaudeAgentsMD = []ClaudeAgentsMD{
	ClaudeAgentsMDWhenNoClaudeMD,
	ClaudeAgentsMDAlongside,
	ClaudeAgentsMDNever,
}

// DefKind distinguishes slash commands from subagent definitions.
type DefKind int

const (
	// DefKindCommand is a slash command definition.
	DefKindCommand DefKind = iota
	// DefKindAgent is a subagent definition.
	DefKindAgent
)

// StoreDir returns the knowledge-repo folder name for this definition kind.
func (k DefKind) StoreDir() string {
	switch k {
	case DefKindCommand:
		return "commands"
	case DefKindAgent:
		return "agents"
	}
	return ""
}

// Definition is a parsed slash command or subagent definition from a store file.
type Definition struct {
	Keys   []string
	Fields map[string]string
	Tools  map[string][]string
	Body   string
}

// Field returns the trimmed non-empty string value for key, if present.
func (d *Definition) Field(key string) (string, bool) {
	v, ok := d.Fields[key]
	if !ok || strings.TrimSpace(v) == "" {
		return "", false
	}
	return v, true
}

// Description returns the definition's description field, if present and non-empty.
func (d *Definition) Description() (string, bool) {
	return d.Field("description")
}

// FrontmatterError indicates a malformed Markdown frontmatter block.
type FrontmatterError struct{}

// Error implements error.
func (FrontmatterError) Error() string {
	return "the file starts a frontmatter block (---) but never closes it"
}

// SplitFrontmatter splits "---\n<yaml>\n---\n<body>" into its raw YAML frontmatter and body.
func SplitFrontmatter(text string) (front string, hasFront bool, body string, err error) {
	text = strings.TrimPrefix(text, "\ufeff")
	var rest string
	switch {
	case strings.HasPrefix(text, "---\n"):
		rest = text[4:]
	case strings.HasPrefix(text, "---\r\n"):
		rest = text[5:]
	default:
		return "", false, text, nil
	}
	offset := 0
	for offset < len(rest) {
		nl := strings.IndexByte(rest[offset:], '\n')
		var line string
		if nl < 0 {
			line = rest[offset:]
		} else {
			line = rest[offset : offset+nl+1]
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "---" {
			return rest[:offset], true, rest[offset+len(line):], nil
		}
		offset += len(line)
	}
	return "", false, "", FrontmatterError{}
}

// ChangeKind represents the outcome of rendering one harness config file.
type ChangeKind int

const (
	// ChangeUnchanged means the file already holds what Mixtape wants.
	ChangeUnchanged ChangeKind = iota
	// ChangeWrite means the file should be created or replaced with Bytes.
	ChangeWrite
	// ChangeRemove means the file was created by Mixtape and is now empty, so delete it.
	ChangeRemove
)

// Change is the result of a pure harness config formatter.
type Change struct {
	Kind  ChangeKind
	Bytes []byte
}

// Unchanged returns a ChangeUnchanged value.
func Unchanged() Change {
	return Change{Kind: ChangeUnchanged}
}

// WriteChange returns a ChangeWrite value with the given bytes.
func WriteChange(b []byte) Change {
	return Change{Kind: ChangeWrite, Bytes: b}
}

// RemoveChange returns a ChangeRemove value.
func RemoveChange() Change {
	return Change{Kind: ChangeRemove}
}

// FormatErrorKind classifies why an existing config file could not be safely updated.
type FormatErrorKind int

const (
	// FormatErrInvalidJSON means strict JSON parsing failed.
	FormatErrInvalidJSON FormatErrorKind = iota
	// FormatErrInvalidJSONC means JSONC parsing failed.
	FormatErrInvalidJSONC
	// FormatErrInvalidTOML means TOML parsing failed.
	FormatErrInvalidTOML
	// FormatErrNotText means the file is not valid UTF-8.
	FormatErrNotText
	// FormatErrUnexpectedShape means a config field has an unexpected JSON/TOML type.
	FormatErrUnexpectedShape
)

// FormatError reports a safe-to-display error describing why a file was left untouched.
// Messages report only line/column or structural path, never raw file content.
type FormatError struct {
	Kind     FormatErrorKind
	Line     int
	Column   int
	At       string
	Expected string
}

// Error implements error.
func (e *FormatError) Error() string {
	switch e.Kind {
	case FormatErrInvalidJSON:
		return fmt.Sprintf("the file isn't valid JSON at line %d, column %d", e.Line, e.Column)
	case FormatErrInvalidJSONC:
		return fmt.Sprintf("the file isn't valid JSONC: expected %s at line %d, column %d", e.Expected, e.Line, e.Column)
	case FormatErrInvalidTOML:
		return fmt.Sprintf("the file isn't valid TOML at line %d, column %d", e.Line, e.Column)
	case FormatErrNotText:
		return "the file isn't UTF-8 text"
	case FormatErrUnexpectedShape:
		return fmt.Sprintf("expected %s at %s", e.Expected, e.At)
	}
	return "format error"
}

func shapeErr(at, expected string) *FormatError {
	return &FormatError{
		Kind:     FormatErrUnexpectedShape,
		At:       at,
		Expected: expected,
	}
}

func invalidJSONErr(line, column int) *FormatError {
	return &FormatError{
		Kind:   FormatErrInvalidJSON,
		Line:   line,
		Column: column,
	}
}

func invalidJSONCErr(line, column int, expected string) *FormatError {
	return &FormatError{
		Kind:     FormatErrInvalidJSONC,
		Line:     line,
		Column:   column,
		Expected: expected,
	}
}

func invalidTOMLErr(line, column int) *FormatError {
	return &FormatError{
		Kind:   FormatErrInvalidTOML,
		Line:   line,
		Column: column,
	}
}

func notTextErr() *FormatError {
	return &FormatError{Kind: FormatErrNotText}
}

// OutsideMCPTransport identifies the transport of an outside MCP server.
type OutsideMCPTransport int

const (
	// TransportStdio is a local stdio server.
	TransportStdio OutsideMCPTransport = iota
	// TransportHTTP is a Streamable HTTP remote server.
	TransportHTTP
	// TransportSSE is an SSE remote server.
	TransportSSE
)

// Label returns the kebab-case transport name.
func (t OutsideMCPTransport) Label() string {
	switch t {
	case TransportStdio:
		return "stdio"
	case TransportHTTP:
		return "http"
	case TransportSSE:
		return "sse"
	}
	return ""
}

// CommandHoldsSecret reports whether a shell command string appears to contain inline
// credentials or credential-flag arguments.
func CommandHoldsSecret(command string) bool {
	if secret.MaskSecrets(command) != command {
		return true
	}
	if _, found := secret.FirstLine(command); found {
		return true
	}
	words := strings.Fields(command)
	return len(words) > 1 && secret.InCommand(words[0], words[1:])
}

// RedactedURL is the sanitized result of RedactMCPURL.
type RedactedURL struct {
	URL       string
	HasURL    bool
	HadSecret bool
	HadQuery  bool
}

const maxOutsideMCPValueChars = 512

func cleanBounded(s string, maxChars int) string {
	var b strings.Builder
	count := 0
	for _, r := range s {
		if unicode.IsControl(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				if count >= maxChars {
					break
				}
				b.WriteByte(' ')
				count++
			}
			continue
		}
		if count >= maxChars {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// RedactMCPURL strips userinfo, query strings, fragments, and secret-shaped path segments
// from an HTTP(S) URL so credentials never leak out of a harness config.
func RedactMCPURL(raw string) RedactedURL {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsFunc(trimmed, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\'
	}) {
		return RedactedURL{HadSecret: secret.LooksLikeSecret(trimmed)}
	}
	rawScheme, rest, ok := strings.Cut(trimmed, "://")
	if !ok {
		return RedactedURL{HadSecret: secret.LooksLikeSecret(trimmed)}
	}
	scheme := strings.ToLower(rawScheme)
	if scheme != "https" && scheme != "http" {
		return RedactedURL{HadSecret: secret.LooksLikeSecret(trimmed)}
	}

	beforeFrag, frag, hasFrag := strings.Cut(rest, "#")
	beforeQuery, query, hasQuery := strings.Cut(beforeFrag, "?")
	hadQuery := hasQuery || hasFrag
	hadSecret := strings.Contains(trimmed, "{secret:") || secret.LooksLikeSecret(trimmed)

	if hasQuery {
		if secret.LooksLikeSecret(query) {
			hadSecret = true
		} else {
			for pair := range strings.SplitSeq(query, "&") {
				if k, v, hasEq := strings.Cut(pair, "="); hasEq {
					if secret.IsName(k) || secret.InEnv(k, v) || secret.LooksLikeSecret(v) {
						hadSecret = true
						break
					}
				}
			}
		}
	}
	if hasFrag && secret.LooksLikeSecret(frag) {
		hadSecret = true
	}

	rawAuthority, rawPath, hasPath := strings.Cut(beforeQuery, "/")
	authority := rawAuthority
	if idx := strings.LastIndexByte(rawAuthority, '@'); idx >= 0 {
		hadSecret = true
		authority = rawAuthority[idx+1:]
	}
	if authority == "" || !isASCII(authority) || secret.LooksLikeSecret(authority) {
		return RedactedURL{HadSecret: true, HadQuery: hadQuery}
	}

	pathHasSecret := false
	if hasPath {
		for seg := range strings.SplitSeq(rawPath, "/") {
			if seg != "" && (secret.LooksLikeSecret(seg) || strings.Contains(seg, "{secret:")) {
				pathHasSecret = true
				break
			}
		}
	}

	var clean string
	if pathHasSecret {
		hadSecret = true
		clean = scheme + "://" + authority + "/…"
	} else if hasPath {
		clean = scheme + "://" + authority + "/" + rawPath
	} else {
		clean = scheme + "://" + authority
	}

	if secret.LooksLikeSecret(clean) {
		hadSecret = true
		clean = scheme + "://" + authority + "/…"
		if secret.LooksLikeSecret(clean) {
			return RedactedURL{HadSecret: true, HadQuery: hadQuery}
		}
	}

	return RedactedURL{
		URL:       cleanBounded(clean, maxOutsideMCPValueChars),
		HasURL:    true,
		HadSecret: hadSecret,
		HadQuery:  hadQuery,
	}
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
