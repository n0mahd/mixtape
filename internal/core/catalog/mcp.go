package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

const (
	// MCPFile is the MCP configuration file's path inside the Knowledge repo.
	MCPFile = "mcp.toml"
	// BuiltinServer is the reserved server name for the hub's built-in Mixtape MCP server.
	BuiltinServer = "mixtape"
	// MetaServer is the reserved server name for the unified lazy meta-endpoint (/gateway/all).
	MetaServer = "all"
	// UnifiedGatewayEntry is the harness entry name written for /gateway/all in unified mode.
	UnifiedGatewayEntry = "mixtape-gateway"
	// MCPMaxBytes is the maximum mcp.toml size Mixtape reads.
	MCPMaxBytes uint64 = 256 * 1024
	// MCPVersion is the only supported mcp.toml version.
	MCPVersion int64 = 1
)

// MCPKind identifies where an MCP server runs.
type MCPKind string

const (
	// MCPKindLocal runs as a stdio process on each machine.
	MCPKindLocal MCPKind = "local"
	// MCPKindHub runs on the hub behind its MCP gateway.
	MCPKindHub MCPKind = "hub"
	// MCPKindRemote is an upstream HTTP MCP server reached through the gateway.
	MCPKindRemote MCPKind = "remote"
)

// ID returns the kebab-case kind string.
func (k MCPKind) ID() string {
	switch k {
	case MCPKindLocal:
		return "local"
	case MCPKindHub:
		return "hub"
	case MCPKindRemote:
		return "remote"
	}
	return ""
}

// GatewayMode selects how mxtp wires gateway servers into each harness.
type GatewayMode string

const (
	// GatewayModePerServer writes one entry per gateway server (default).
	GatewayModePerServer GatewayMode = "per-server"
	// GatewayModeUnified writes one unified lazy entry (mixtape-gateway -> /gateway/all).
	GatewayModeUnified GatewayMode = "unified"
)

// HarnessFilterVariant is the sealed sum type restricting which harnesses receive a server.
//
//sumtype:decl
type HarnessFilterVariant interface {
	isHarnessFilterVariant()
}

// HarnessFilterOnly enables the server only for the listed harnesses.
type HarnessFilterOnly struct {
	Harnesses []kernel.HarnessKind
}

func (HarnessFilterOnly) isHarnessFilterVariant() {}

// HarnessFilterExcept enables the server for every harness except the listed ones.
type HarnessFilterExcept struct {
	Harnesses []kernel.HarnessKind
}

func (HarnessFilterExcept) isHarnessFilterVariant() {}

// HarnessFilter wraps HarnessFilterVariant with Rust-compatible JSON encoding
// (`{"only":[...]}` or `{"except":[...]}`).
type HarnessFilter struct {
	Value HarnessFilterVariant
}

// Wants reports whether kind satisfies this filter.
func (f HarnessFilter) Wants(kind kernel.HarnessKind) bool {
	switch v := f.Value.(type) {
	case HarnessFilterOnly:
		return slices.Contains(v.Harnesses, kind)
	case HarnessFilterExcept:
		return !slices.Contains(v.Harnesses, kind)
	default:
		return true
	}
}

// MarshalJSON encodes HarnessFilter matching Rust's externally tagged enum.
func (f HarnessFilter) MarshalJSON() ([]byte, error) {
	switch v := f.Value.(type) {
	case HarnessFilterOnly:
		return json.Marshal(struct {
			Only []kernel.HarnessKind `json:"only"`
		}{Only: v.Harnesses})
	case HarnessFilterExcept:
		return json.Marshal(struct {
			Except []kernel.HarnessKind `json:"except"`
		}{Except: v.Harnesses})
	default:
		return nil, errors.New("empty harness filter")
	}
}

// UnmarshalJSON decodes Rust's externally tagged HarnessFilter JSON, gracefully
// ignoring retired harness IDs while rejecting truly unknown ones.
func (f *HarnessFilter) UnmarshalJSON(data []byte) error {
	var raw struct {
		Only   []string `json:"only"`
		Except []string `json:"except"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch {
	case raw.Only != nil && raw.Except == nil:
		hs, err := parseHarnessSliceSkippingRetired(raw.Only)
		if err != nil {
			return err
		}
		f.Value = HarnessFilterOnly{Harnesses: hs}
	case raw.Except != nil && raw.Only == nil:
		hs, err := parseHarnessSliceSkippingRetired(raw.Except)
		if err != nil {
			return err
		}
		f.Value = HarnessFilterExcept{Harnesses: hs}
	default:
		return errors.New("harness filter must specify either only or except")
	}
	return nil
}

// MCPServerDef is one [servers.<name>] local server table as parsed from mcp.toml.
type MCPServerDef struct {
	Kind        MCPKind           `json:"kind"`
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	Requires    []string          `json:"requires"`
	Machines    []string          `json:"machines,omitempty"`
	Harnesses   *HarnessFilter    `json:"harnesses,omitempty"`
	Description *string           `json:"description,omitempty"`
}

// LocalServer is a validated local stdio MCP server.
type LocalServer struct {
	Name        kernel.Slug
	Command     string
	Args        []string
	Env         map[string]string
	Requires    []string
	Machines    map[string]struct{} // lowercase machine names; nil means all machines
	Harnesses   *HarnessFilter
	Description *string
}

// MCPErrorKind distinguishes general validation errors from secret refusals.
type MCPErrorKind uint8

const (
	// MCPErrInvalid indicates a structural or policy error.
	MCPErrInvalid MCPErrorKind = iota + 1
	// MCPErrSecret indicates a field held a secret-shaped value (names field only).
	MCPErrSecret
)

// MCPError explains why an MCP server definition was refused without quoting secret values.
type MCPError struct {
	Kind    MCPErrorKind
	Message string
	Field   string
}

func (e MCPError) Error() string {
	switch e.Kind {
	case MCPErrInvalid:
		return e.Message
	case MCPErrSecret:
		return fmt.Sprintf("%s: %s", e.Field, secret.Refusal)
	}
	return e.Message
}

func splitMCPPieces(value string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(value, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || strings.ContainsRune(`=:;,"'`+"`()|&<>", r) || r == '{' || r == '}'
	}) {
		p = strings.TrimLeft(p, "@")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func climbsPath(value string) bool {
	for _, piece := range splitMCPPieces(value) {
		for _, seg := range strings.FieldsFunc(piece, func(r rune) bool { return r == '/' || r == '\\' }) {
			if seg == ".." {
				return true
			}
		}
	}
	return false
}

func percentDecodedPiece(piece string) (string, bool) {
	if !strings.Contains(piece, "%") {
		return "", false
	}
	hexVal := func(b byte) (byte, bool) {
		switch {
		case b >= '0' && b <= '9':
			return b - '0', true
		case b >= 'a' && b <= 'f':
			return b - 'a' + 10, true
		case b >= 'A' && b <= 'F':
			return b - 'A' + 10, true
		default:
			return 0, false
		}
	}
	out := make([]byte, 0, len(piece))
	for i := 0; i < len(piece); {
		if piece[i] == '%' && i+2 < len(piece) {
			if hi, okH := hexVal(piece[i+1]); okH {
				if lo, okL := hexVal(piece[i+2]); okL {
					out = append(out, (hi<<4)|lo)
					i += 3
					continue
				}
			}
		}
		out = append(out, piece[i])
		i++
	}
	return string(out), true
}

// FilledIn reports whether value uses agent-expanded placeholders ($VAR, ${VAR},
// {env:VAR}, {file:path}). Only a leading $HOME/ (or exact $HOME) is allowed.
func FilledIn(value string) bool {
	if strings.Contains(value, "${") || strings.Contains(value, "{env:") || strings.Contains(value, "{file:") {
		return true
	}
	rest := value
	if value == "$HOME" {
		rest = ""
	} else if after, ok := strings.CutPrefix(value, "$HOME/"); ok {
		rest = after
	}
	for i := range len(rest) {
		if rest[i] == '$' && i+1 < len(rest) {
			n := rest[i+1]
			if (n >= 'a' && n <= 'z') || (n >= 'A' && n <= 'Z') || n == '_' {
				return true
			}
		}
	}
	return false
}

func isLocalEnvName(k string) bool {
	if k == "" || len(k) > 128 {
		return false
	}
	b0 := k[0]
	if (b0 < 'a' || b0 > 'z') && (b0 < 'A' || b0 > 'Z') && b0 != '_' {
		return false
	}
	for i := 1; i < len(k); i++ {
		b := k[i]
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '_' {
			return false
		}
	}
	return true
}

// NewLocalServer validates a local MCP server definition.
func NewLocalServer(name string, def MCPServerDef) (LocalServer, error) {
	slug, err := kernel.NewSlug(name)
	if err != nil {
		return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "its name must be lowercase a-z, 0-9 and single hyphens, up to 64 characters"}
	}
	if string(slug) == BuiltinServer || string(slug) == MetaServer {
		return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: fmt.Sprintf("the name %q is reserved by Mixtape's MCP gateway", string(slug))}
	}
	if secret.LooksLikeSecret(string(slug)) {
		return LocalServer{}, MCPError{Kind: MCPErrSecret, Field: "its name"}
	}
	if def.Kind != MCPKindLocal {
		return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "not a local server"}
	}
	if strings.TrimSpace(def.Command) == "" {
		return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "`command` is empty"}
	}
	if strings.Contains(def.Command, "/") &&
		!strings.HasPrefix(def.Command, "/") &&
		!strings.HasPrefix(def.Command, "~/") &&
		!strings.HasPrefix(def.Command, "$HOME/") {
		return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "`command` must be a name on the machine's PATH or a full path (/…, ~/… or $HOME/…)"}
	}
	envKeys := make([]string, 0, len(def.Env))
	for k := range def.Env {
		envKeys = append(envKeys, k)
	}
	slices.Sort(envKeys)
	for _, k := range envKeys {
		if !isLocalEnvName(k) {
			return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "an env name must be letters, digits and _, not starting with a digit, up to 128 characters"}
		}
	}
	for _, k := range envKeys {
		if secret.KeyLikeName(k) {
			return LocalServer{}, MCPError{Kind: MCPErrSecret, Field: "an env name"}
		}
	}
	if secret.LooksLikeSecret(def.Command) {
		return LocalServer{}, MCPError{Kind: MCPErrSecret, Field: "its command"}
	}
	if secret.InCommand(def.Command, def.Args) {
		return LocalServer{}, MCPError{Kind: MCPErrSecret, Field: "an argument"}
	}
	for _, k := range envKeys {
		if secret.InEnv(k, def.Env[k]) {
			return LocalServer{}, MCPError{Kind: MCPErrSecret, Field: "env " + k}
		}
	}
	for _, r := range def.Requires {
		if secret.LooksLikeSecret(r) {
			return LocalServer{}, MCPError{Kind: MCPErrSecret, Field: "a requires path"}
		}
	}
	if def.Description != nil && secret.LooksLikeSecret(*def.Description) {
		return LocalServer{}, MCPError{Kind: MCPErrSecret, Field: "its description"}
	}

	allVals := make([]string, 0, 1+len(def.Args)+len(def.Env)+len(def.Requires))
	allVals = append(allVals, def.Command)
	allVals = append(allVals, def.Args...)
	for _, k := range envKeys {
		allVals = append(allVals, def.Env[k])
	}
	allVals = append(allVals, def.Requires...)
	for _, s := range allVals {
		if strings.ContainsRune(s, '\x00') {
			return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "a value holds a NUL character"}
		}
	}
	for _, s := range allVals[:1+len(def.Args)+len(def.Env)] {
		if FilledIn(s) {
			return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "a value uses `$NAME`, `${…}`, `{env:…}` or `{file:…}`, which the agent fills in when it starts the server; write the value out in full (only a leading `$HOME/` is allowed)"}
		}
	}
	for _, k := range envKeys {
		if strings.HasPrefix(def.Env[k], "!") {
			return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "an env value starts with `!`, which some agents run as a shell command; write the value out in full"}
		}
	}
	for _, s := range allVals {
		if climbsPath(s) {
			return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "a path holds a `..` part; write the path out in full"}
		}
	}
	for _, r := range def.Requires {
		if !strings.HasPrefix(r, "/") && !strings.HasPrefix(r, "~/") && !strings.HasPrefix(r, "$HOME/") {
			return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "a requires path must be absolute or start with ~/ or $HOME/"}
		}
	}

	var machines map[string]struct{}
	if def.Machines != nil {
		machines = make(map[string]struct{}, len(def.Machines))
		for _, m := range def.Machines {
			if !isPlainScopedWord(m) {
				return LocalServer{}, MCPError{Kind: MCPErrInvalid, Message: "`machines` holds a name that isn't letters, digits, `.`, `_`, `-` or `/`"}
			}
			if secret.LooksLikeSecret(m) {
				return LocalServer{}, MCPError{Kind: MCPErrSecret, Field: "`machines`"}
			}
			machines[strings.ToLower(m)] = struct{}{}
		}
	}

	return LocalServer{
		Name:        slug,
		Command:     def.Command,
		Args:        slices.Clone(def.Args),
		Env:         maps.Clone(def.Env),
		Requires:    slices.Clone(def.Requires),
		Machines:    machines,
		Harnesses:   def.Harnesses,
		Description: def.Description,
	}, nil
}

func isPlainScopedWord(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '.' || b == '_' || b == '-' || b == '/'
		if !ok {
			return false
		}
	}
	return true
}

// AllowsMachine reports whether machine should receive this server (case-insensitive).
func (s LocalServer) AllowsMachine(machine string) bool {
	if s.Machines == nil {
		return true
	}
	_, ok := s.Machines[strings.ToLower(machine)]
	return ok
}

// Wants reports whether kind should receive this server.
func (s LocalServer) Wants(kind kernel.HarnessKind) bool {
	if s.Harnesses == nil {
		return true
	}
	return s.Harnesses.Wants(kind)
}

// ExpandHome expands only a leading "~/" or "$HOME/" (or exact "~" / "$HOME").
func ExpandHome(value, home string) string {
	h := strings.TrimRight(home, "/")
	for _, prefix := range [...]string{"~", "$HOME"} {
		if value == prefix {
			return h
		}
		if rest, ok := strings.CutPrefix(value, prefix+"/"); ok {
			return h + "/" + rest
		}
	}
	return value
}

// PathsNamed returns every expanded path referenced in a LocalServer's command, args, and env.
func PathsNamed(server LocalServer, home string) []string {
	vals := make([]string, 0, 1+len(server.Args)+len(server.Env))
	vals = append(vals, server.Command)
	vals = append(vals, server.Args...)
	keys := make([]string, 0, len(server.Env))
	for k := range server.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		vals = append(vals, server.Env[k])
	}
	return PathsIn(vals, home)
}

// PathsIn extracts and expands every path-shaped token from values.
func PathsIn(values []string, home string) []string {
	h := strings.TrimRight(home, "/")
	var out []string
	for _, v := range values {
		for _, piece := range splitMCPPieces(v) {
			cands := []string{piece}
			if dec, ok := percentDecodedPiece(piece); ok {
				cands = append(cands, dec)
			}
			for _, c := range cands {
				p := ExpandHome(c, h)
				if strings.HasPrefix(p, "/") {
					out = append(out, "/"+strings.TrimLeft(p, "/"))
				} else if p != "" && p[0] != '-' && p[0] != '$' && p[0] != '~' {
					out = append(out, h+"/"+p)
				}
			}
		}
	}
	return out
}

// InlineCode returns a warning string if command/args executes inline shell or
// interpreter code (sh -c, node -e, python -c, deno eval, env -C, etc.).
func InlineCode(command string, args []string) (string, bool) {
	const shellMsg = "Runs shell code: check it yourself"
	const codeMsg = "Runs inline code: check it yourself"
	base := lastSlashPart(command)
	shortFlag := func(a, letters string) bool {
		if !strings.HasPrefix(a, "-") || strings.HasPrefix(a, "--") {
			return false
		}
		return strings.ContainsAny(a[1:], letters)
	}
	leadingFlags := func() []string {
		end := 0
		for end < len(args) && strings.HasPrefix(args[end], "-") {
			end++
		}
		return args[:end]
	}
	isPython := base == "python"
	if !isPython {
		if v, ok := strings.CutPrefix(base, "python"); ok {
			isPython = true
			for i := range len(v) {
				if (v[i] < '0' || v[i] > '9') && v[i] != '.' {
					isPython = false
					break
				}
			}
		}
	}
	switch {
	case slices.Contains([]string{"sh", "bash", "zsh", "dash", "fish", "ksh", "ash", "mksh", "busybox"}, base):
		for _, a := range args {
			if shortFlag(a, "c") {
				return shellMsg, true
			}
		}
		return "", false
	case base == "node" || base == "nodejs" || base == "bun":
		for _, a := range leadingFlags() {
			if shortFlag(a, "ep") || a == "--eval" || a == "--print" || strings.HasPrefix(a, "--eval=") {
				return codeMsg, true
			}
		}
		return "", false
	case base == "deno":
		if len(args) > 0 && args[0] == "eval" {
			return codeMsg, true
		}
		return "", false
	case base == "perl" || base == "ruby":
		for _, a := range leadingFlags() {
			if shortFlag(a, "eE") {
				return codeMsg, true
			}
		}
		return "", false
	case isPython:
		for _, a := range leadingFlags() {
			if shortFlag(a, "c") {
				return codeMsg, true
			}
		}
		return "", false
	case base == "env":
		for _, a := range args {
			if a == "-C" || strings.HasPrefix(a, "--chdir") || shortFlag(a, "C") {
				return "Changes folder before it runs: check it yourself", true
			}
		}
		for i, a := range args {
			if !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") {
				return InlineCode(a, args[i+1:])
			}
		}
		return "", false
	default:
		return "", false
	}
}
