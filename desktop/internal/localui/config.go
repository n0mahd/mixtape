//go:build unix

// Package localui implements Mixtape Desktop's read-only local-first loopback UI
// renderer and sandboxed mirrored-artifact server. It reads only non-secret local
// client configuration, synced read-only git copies, local harness state, and
// mirrored artifacts — with zero Hub network I/O and zero access to tokens,
// cli.toml, gateway tokens, cookies.json, or keystores.
package localui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	maxConfigBytes    int64 = 2 * 1024 * 1024
	maxOverridesBytes int64 = 256 * 1024
	maxStateBytes     int64 = 4 * 1024 * 1024
)

// ArtifactsMirrorConfig holds the non-secret [artifacts] mirror settings from client.toml.
type ArtifactsMirrorConfig struct {
	Mirror bool
	MaxMB  uint64
}

// DefaultArtifactsMirrorConfig returns Mixtape's default local artifact mirror settings.
func DefaultArtifactsMirrorConfig() ArtifactsMirrorConfig {
	return ArtifactsMirrorConfig{Mirror: true, MaxMB: 2048}
}

// LocalReaderConfig holds strictly non-secret fields read from ~/.config/mixtape/client.toml.
// It intentionally has NO token or credential fields; token lines are never parsed or retained.
type LocalReaderConfig struct {
	Hub                string
	Machine            string
	Adopt              []string
	ProjectRoots       []string
	MemoryStore        string
	Artifacts          ArtifactsMirrorConfig
	BoardRemoteActions bool
	Paired             bool
}

// HubOrigin returns the normalized Hub origin (scheme://host[:port]) or "" if unset/invalid.
func (c LocalReaderConfig) HubOrigin() string {
	return webviews.NormalizeHubOrigin(c.Hub)
}

// HubDisplayName returns a concise human-readable hub/machine label.
func (c LocalReaderConfig) HubDisplayName() string {
	if origin := c.HubOrigin(); origin != "" {
		host := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
		if host != "" {
			return host
		}
	}
	if c.Machine != "" {
		return c.Machine
	}
	return "Local"
}

// ProjectRootPaths returns expanded absolute directories for ProjectRoots.
func (c LocalReaderConfig) ProjectRootPaths(home string) []string {
	out := make([]string, 0, len(c.ProjectRoots))
	for _, r := range c.ProjectRoots {
		if p, ok := expandHome(home, r); ok {
			out = append(out, p)
		}
	}
	return out
}

// LocalState holds non-secret sync metadata read from ~/.local/state/mixtape-client/state.json.
type LocalState struct {
	LastApplied      *uint64               `json:"last_applied,omitempty"`
	LastDigest       *string               `json:"last_digest,omitempty"`
	LastProjects     []crypto.ProjectRef   `json:"last_projects,omitempty"`
	LastSources      []crypto.Source       `json:"last_sources,omitempty"`
	LastHubOKAt      *uint64               `json:"last_hub_ok_at,omitempty"`
	LastContactError *catalog.ContactError `json:"last_contact_error,omitempty"`
}

// LocalLastUpdate holds non-secret sync history read from ~/.local/state/mixtape-client/last-update.json.
type LocalLastUpdate struct {
	Number   uint64   `json:"number"`
	At       uint64   `json:"at"`
	Summary  []string `json:"summary,omitempty"`
	Lines    []string `json:"lines,omitempty"`
	Problems []string `json:"problems,omitempty"`
}

type localPaths struct {
	Home            string
	Config          string
	Overrides       string
	State           string
	LastUpdate      string
	Sources         string
	Knowledge       string
	PublicSkills    string
	BuiltinSkills   string
	BuiltinHooks    string
	Artifacts       string
	ArtifactsEtag   string
	KnowledgeHead   string
	PublicSkillHead string
}

func makeLocalPaths(home string) localPaths {
	cleanHome := filepath.Clean(home)
	sources := filepath.Join(cleanHome, ".local", "share", "mixtape", "sources")
	knowledge := filepath.Join(sources, "knowledge")
	publicSkills := filepath.Join(sources, "public-skills")
	artifactsDir := filepath.Join(cleanHome, ".local", "share", "mixtape", "artifacts")
	return localPaths{
		Home:            cleanHome,
		Config:          filepath.Join(cleanHome, ".config", "mixtape", "client.toml"),
		Overrides:       filepath.Join(cleanHome, ".config", "mixtape", "overrides.toml"),
		State:           filepath.Join(cleanHome, ".local", "state", "mixtape-client", "state.json"),
		LastUpdate:      filepath.Join(cleanHome, ".local", "state", "mixtape-client", "last-update.json"),
		Sources:         sources,
		Knowledge:       knowledge,
		PublicSkills:    publicSkills,
		BuiltinSkills:   filepath.Join(cleanHome, ".local", "share", "mixtape", "builtin-skills"),
		BuiltinHooks:    filepath.Join(cleanHome, ".local", "share", "mixtape", "builtin-hooks"),
		Artifacts:       artifactsDir,
		ArtifactsEtag:   filepath.Join(artifactsDir, ".etag"),
		KnowledgeHead:   filepath.Join(knowledge, ".git", "HEAD"),
		PublicSkillHead: filepath.Join(publicSkills, ".git", "HEAD"),
	}
}

// ReadLocalReaderConfig reads ONLY non-secret fields from ~/.config/mixtape/client.toml
// using symlink-refusing bounded I/O. It NEVER parses or retains `token` and NEVER reads
// cli.toml, gateway/, cookies.json, or any keystore/vault. Missing client.toml returns
// defaults with Paired=false and nil error.
func ReadLocalReaderConfig(home string) (LocalReaderConfig, error) {
	cfg := LocalReaderConfig{
		ProjectRoots: []string{"~/Projects"},
		Artifacts:    DefaultArtifactsMirrorConfig(),
	}
	if strings.TrimSpace(home) == "" {
		return cfg, errors.New("localui: home directory is empty")
	}
	paths := makeLocalPaths(home)
	raw, err := safefs.ReadBoundedRegular(paths.Config, maxConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return LocalReaderConfig{}, fmt.Errorf("localui: read client.toml: %w", err)
	}
	defer clear(raw)

	parseClientConfigAllowlisted(raw, &cfg)
	if cfg.Hub != "" {
		cfg.Paired = true
	}
	return cfg, nil
}

var (
	keyArtifacts          = []byte("artifacts")
	keyHub                = []byte("hub")
	keyMachine            = []byte("machine")
	keyAdopt              = []byte("adopt")
	keyProjectRoots       = []byte("project_roots")
	keyMemoryStore        = []byte("memory_store")
	keyBoardRemoteActions = []byte("board_remote_actions")
	keyMirror             = []byte("mirror")
	keyMaxMB              = []byte("max_mb")
	tripleDoubleQuote     = []byte(`"""`)
	tripleSingleQuote     = []byte(`'''`)
)

type allowlistedArrayField uint8

const (
	arrayFieldNone allowlistedArrayField = iota
	arrayFieldAdopt
	arrayFieldProjectRoots
	arrayFieldSkip
)

// parseClientConfigAllowlisted parses ONLY the non-secret allowlisted fields of client.toml
// directly from raw bytes without converting raw into a Go string. Any other key (including
// `token`, `client_id`, `[cookies]`, etc.) is skipped on []byte slices without ever allocating
// a Go string from its value.
func parseClientConfigAllowlisted(raw []byte, cfg *LocalReaderConfig) {
	var (
		section        []byte
		multilineDelim []byte
		pendingArray   allowlistedArrayField
		arrayBuf       []byte
	)

	for rawLine := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if len(multilineDelim) > 0 {
			if closesMultilineString(rawLine, multilineDelim) {
				multilineDelim = nil
			}
			continue
		}

		line := bytes.TrimSpace(stripTOMLCommentBytes(rawLine))
		if len(line) == 0 {
			continue
		}

		if pendingArray != arrayFieldNone {
			if pendingArray != arrayFieldSkip {
				arrayBuf = append(arrayBuf, ' ')
				arrayBuf = append(arrayBuf, line...)
			}
			if hasClosingBracketBytes(line) {
				switch pendingArray {
				case arrayFieldAdopt:
					cfg.Adopt = parseTOMLStringSliceBytes(arrayBuf)
				case arrayFieldProjectRoots:
					cfg.ProjectRoots = parseTOMLStringSliceBytes(arrayBuf)
				case arrayFieldNone, arrayFieldSkip:
				}
				pendingArray = arrayFieldNone
				arrayBuf = arrayBuf[:0]
			}
			continue
		}

		if len(line) >= 2 && line[0] == '[' && line[len(line)-1] == ']' && !bytes.HasPrefix(line, []byte("[[")) {
			sec := bytes.TrimSpace(line[1 : len(line)-1])
			section = trimTOMLQuotesBytes(sec)
			continue
		}

		k, v, ok := bytes.Cut(line, []byte{'='})
		if !ok {
			continue
		}
		key := trimTOMLQuotesBytes(bytes.TrimSpace(k))
		val := bytes.TrimSpace(v)

		if delim := openMultilineDelim(val); len(delim) > 0 {
			multilineDelim = delim
			continue
		}

		isOpenArray := len(val) > 0 && val[0] == '[' && !hasClosingBracketBytes(val)

		switch {
		case len(section) == 0:
			switch {
			case bytes.Equal(key, keyHub):
				cfg.Hub = strings.TrimRight(strings.TrimSpace(unquoteTOMLStringBytes(val)), "/")
			case bytes.Equal(key, keyMachine):
				cfg.Machine = strings.TrimSpace(unquoteTOMLStringBytes(val))
			case bytes.Equal(key, keyAdopt):
				if isOpenArray {
					pendingArray = arrayFieldAdopt
					arrayBuf = append(arrayBuf[:0], val...)
				} else {
					cfg.Adopt = parseTOMLStringSliceBytes(val)
				}
			case bytes.Equal(key, keyProjectRoots):
				if isOpenArray {
					pendingArray = arrayFieldProjectRoots
					arrayBuf = append(arrayBuf[:0], val...)
				} else {
					cfg.ProjectRoots = parseTOMLStringSliceBytes(val)
				}
			case bytes.Equal(key, keyMemoryStore):
				cfg.MemoryStore = strings.TrimSpace(unquoteTOMLStringBytes(val))
			case bytes.Equal(key, keyBoardRemoteActions):
				cfg.BoardRemoteActions = parseTOMLBoolBytes(val, false)
			default:
				if isOpenArray {
					pendingArray = arrayFieldSkip
				}
			}
		case bytes.Equal(section, keyArtifacts):
			switch {
			case bytes.Equal(key, keyMirror):
				cfg.Artifacts.Mirror = parseTOMLBoolBytes(val, true)
			case bytes.Equal(key, keyMaxMB):
				cfg.Artifacts.MaxMB = parseTOMLUint64Bytes(val, 2048)
			default:
				if isOpenArray {
					pendingArray = arrayFieldSkip
				}
			}
		default:
			if isOpenArray {
				pendingArray = arrayFieldSkip
			}
		}
	}
}

func trimTOMLQuotesBytes(b []byte) []byte {
	return bytes.Trim(b, `"'`)
}

func openMultilineDelim(val []byte) []byte {
	for _, delim := range [...][]byte{tripleDoubleQuote, tripleSingleQuote} {
		if !bytes.HasPrefix(val, delim) {
			continue
		}
		if !closesMultilineString(val[len(delim):], delim) {
			return delim
		}
	}
	return nil
}

func closesMultilineString(line, delim []byte) bool {
	basic := delim[0] == '"'
	escaped := false
	for i := 0; i < len(line); i++ {
		if basic && escaped {
			escaped = false
			continue
		}
		if basic && line[i] == '\\' {
			escaped = true
			continue
		}
		if i+len(delim) <= len(line) && bytes.Equal(line[i:i+len(delim)], delim) {
			return true
		}
	}
	return false
}

func hasClosingBracketBytes(b []byte) bool {
	inDouble := false
	inSingle := false
	escaped := false
	for _, c := range b {
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case ']':
			return true
		}
	}
	return false
}

func stripTOMLCommentBytes(line []byte) []byte {
	inDouble := false
	inSingle := false
	escaped := false
	for i, c := range line {
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

func unquoteTOMLStringBytes(raw []byte) string {
	b := bytes.TrimSpace(raw)
	if len(b) >= 6 && bytes.HasPrefix(b, tripleDoubleQuote) && bytes.HasSuffix(b, tripleDoubleQuote) {
		return string(b[3 : len(b)-3])
	}
	if len(b) >= 6 && bytes.HasPrefix(b, tripleSingleQuote) && bytes.HasSuffix(b, tripleSingleQuote) {
		return string(b[3 : len(b)-3])
	}
	if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
		s := string(b)
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
		return string(b[1 : len(b)-1])
	}
	if len(b) >= 2 && b[0] == '\'' && b[len(b)-1] == '\'' {
		return string(b[1 : len(b)-1])
	}
	return string(b)
}

func parseTOMLBoolBytes(raw []byte, def bool) bool {
	b := bytes.TrimSpace(raw)
	switch {
	case bytes.Equal(b, []byte("true")):
		return true
	case bytes.Equal(b, []byte("false")):
		return false
	default:
		return def
	}
}

func parseTOMLUint64Bytes(raw []byte, def uint64) uint64 {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return def
	}
	var n uint64
	hasDigit := false
	for _, c := range b {
		if c == '_' {
			continue
		}
		if c < '0' || c > '9' {
			return def
		}
		d := uint64(c - '0')
		if n > (mathMaxUint64-d)/10 {
			return def
		}
		n = n*10 + d
		hasDigit = true
	}
	if !hasDigit {
		return def
	}
	return n
}

const mathMaxUint64 = ^uint64(0)

func parseTOMLStringSliceBytes(raw []byte) []string {
	b := bytes.TrimSpace(raw)
	if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
		return nil
	}
	inner := bytes.TrimSpace(b[1 : len(b)-1])
	if len(inner) == 0 {
		return []string{}
	}
	var out []string
	var cur []byte
	inDouble := false
	inSingle := false
	escaped := false
	for _, c := range inner {
		if escaped {
			cur = append(cur, c)
			escaped = false
			continue
		}
		if inDouble {
			cur = append(cur, c)
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			cur = append(cur, c)
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
			cur = append(cur, c)
		case '\'':
			inSingle = true
			cur = append(cur, c)
		case ',':
			if item := unquoteTOMLStringBytes(cur); item != "" {
				out = append(out, item)
			}
			cur = cur[:0]
		default:
			cur = append(cur, c)
		}
	}
	if item := unquoteTOMLStringBytes(cur); item != "" {
		out = append(out, item)
	}
	return out
}

// ReadOverrides reads ~/.config/mixtape/overrides.toml via symlink-refusing bounded I/O.
// Missing overrides.toml returns an empty catalog.Overrides and nil error.
func ReadOverrides(home string) (catalog.Overrides, error) {
	if strings.TrimSpace(home) == "" {
		return catalog.Overrides{}, errors.New("localui: home directory is empty")
	}
	paths := makeLocalPaths(home)
	raw, err := safefs.ReadBoundedRegular(paths.Overrides, maxOverridesBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return catalog.Overrides{}, nil
		}
		return catalog.Overrides{}, fmt.Errorf("localui: read overrides.toml: %w", err)
	}
	var out catalog.Overrides
	section := ""
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") && !strings.HasPrefix(line, "[[") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			section = strings.Trim(sec, `"'`)
			continue
		}
		if section != "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.Trim(strings.TrimSpace(k), `"'`)
		val := strings.TrimSpace(v)
		switch key {
		case "skills_off":
			out.SkillsOff = parseTOMLStringSlice(val)
		case "hooks_off":
			out.HooksOff = parseTOMLStringSlice(val)
		}
	}
	slices.Sort(out.SkillsOff)
	out.SkillsOff = slices.Compact(out.SkillsOff)
	slices.Sort(out.HooksOff)
	out.HooksOff = slices.Compact(out.HooksOff)
	return out, nil
}

// ReadLocalState reads non-secret fields from ~/.local/state/mixtape-client/state.json.
// Missing state.json returns zero LocalState and nil error.
func ReadLocalState(home string) (LocalState, error) {
	if strings.TrimSpace(home) == "" {
		return LocalState{}, errors.New("localui: home directory is empty")
	}
	paths := makeLocalPaths(home)
	raw, err := safefs.ReadBoundedRegular(paths.State, maxStateBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LocalState{}, nil
		}
		return LocalState{}, fmt.Errorf("localui: read state.json: %w", err)
	}
	var st LocalState
	if uErr := json.Unmarshal(raw, &st); uErr != nil {
		return LocalState{}, fmt.Errorf("localui: parse state.json: %w", uErr)
	}
	return st, nil
}

// ReadLocalLastUpdate reads ~/.local/state/mixtape-client/last-update.json.
// Missing last-update.json returns zero LocalLastUpdate and nil error.
func ReadLocalLastUpdate(home string) (LocalLastUpdate, error) {
	if strings.TrimSpace(home) == "" {
		return LocalLastUpdate{}, errors.New("localui: home directory is empty")
	}
	paths := makeLocalPaths(home)
	raw, err := safefs.ReadBoundedRegular(paths.LastUpdate, maxStateBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LocalLastUpdate{}, nil
		}
		return LocalLastUpdate{}, fmt.Errorf("localui: read last-update.json: %w", err)
	}
	var lu LocalLastUpdate
	if uErr := json.Unmarshal(raw, &lu); uErr != nil {
		return LocalLastUpdate{}, fmt.Errorf("localui: parse last-update.json: %w", uErr)
	}
	return lu, nil
}

func expandHome(home, raw string) (string, bool) {
	var p string
	switch {
	case raw == "~":
		p = home
	case strings.HasPrefix(raw, "~/"):
		p = filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(raw, "~/")))
	default:
		p = raw
	}
	if !filepath.IsAbs(p) {
		return "", false
	}
	return filepath.Clean(p), true
}

func stripTOMLComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := range len(line) {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

func unquoteTOMLString(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
		return s[1 : len(s)-1]
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	return s
}

func parseTOMLBool(raw string, def bool) bool {
	switch strings.TrimSpace(raw) {
	case "true":
		return true
	case "false":
		return false
	default:
		return def
	}
}

func parseTOMLStringSlice(raw string) []string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		return nil
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return []string{}
	}
	var out []string
	var cur strings.Builder
	inDouble := false
	inSingle := false
	escaped := false
	for i := range len(inner) {
		c := inner[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if inDouble {
			cur.WriteByte(c)
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			cur.WriteByte(c)
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
			cur.WriteByte(c)
		case '\'':
			inSingle = true
			cur.WriteByte(c)
		case ',':
			item := unquoteTOMLString(cur.String())
			if item != "" {
				out = append(out, item)
			}
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if item := unquoteTOMLString(cur.String()); item != "" {
		out = append(out, item)
	}
	return out
}
