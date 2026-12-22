package catalog

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// Distribution bounds and wire protocol constants.
const (
	MaxOutsideHooksPerHarness               = 50
	MaxOutsideMCPPerHarness                 = 50
	MaxOutsideSubagentsPerHarness           = 50
	MaxOutsideInstructionsPerHarness        = 16
	MaxOutsideMemory                        = 100
	MaxOutsideSkills                        = 300
	MaxOutsideMCPValueChars                 = 300
	MaxMissingRequiresSkills                = 200
	MaxMissingRequiresPerSkill              = 20
	MaxOutsideHookCommandChars              = 200
	MaxKeptEdits                            = 50
	ProtocolVersion                  uint32 = 2
	ProtocolHeader                          = "x-mixtape-protocol"

	maxOutsideSkillDescChars    = 240
	maxOutsideFieldChars        = 300
	maxOutsideSubagentDescChars = 240
	maxOutsideMCPArgs           = 32
	maxOutsideMCPEnv            = 32
	maxOutsideMCPSecretKeys     = 32
	maxMissingRequireChars      = 120
	maxOutsideHookFieldChars    = 300
)

var scriptExtensions = [...]string{
	"sh", "bash", "zsh", "fish", "py", "js", "mjs", "cjs", "ts",
	"rb", "pl", "php", "ps1", "bat", "cmd", "exe",
}

// IsScriptPath reports whether a skill-relative path looks like a script
// by extension or leading `scripts/` / `bin/` directory (case-insensitive).
func IsScriptPath(rel string) bool {
	name := rel
	if idx := strings.LastIndexByte(rel, '/'); idx >= 0 {
		name = rel[idx+1:]
	}
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		ext := strings.ToLower(name[dot+1:])
		if slices.Contains(scriptExtensions[:], ext) {
			return true
		}
	}
	if dir, _, ok := strings.Cut(rel, "/"); ok {
		if strings.EqualFold(dir, "scripts") || strings.EqualFold(dir, "bin") {
			return true
		}
	}
	return false
}

// InstalledSkill is the sealed sum type describing one entry in a harness's skills dir.
//
//sumtype:decl
type InstalledSkill interface {
	isInstalledSkill()
	Name() string
}

// SkillFromMixtape is a symlink to a skill in the Mixtape store.
type SkillFromMixtape struct {
	Home      SkillHome
	SkillName kernel.Slug
}

func (SkillFromMixtape) isInstalledSkill() {}

// Name returns the skill slug.
func (s SkillFromMixtape) Name() string { return s.SkillName.String() }

// SkillBuiltIn is a symlink to a built-in skill shipped by mxtp.
type SkillBuiltIn struct{ SkillName kernel.Slug }

func (SkillBuiltIn) isInstalledSkill() {}

// Name returns the built-in skill slug.
func (s SkillBuiltIn) Name() string { return s.SkillName.String() }

// SkillOutside is an unmanaged folder or external symlink.
type SkillOutside struct {
	SkillName string
	Detail    string
}

func (SkillOutside) isInstalledSkill() {}

// Name returns the directory entry name.
func (s SkillOutside) Name() string { return s.SkillName }

// SkillBroken is a broken symlink.
type SkillBroken struct {
	SkillName string
	Target    string
}

func (SkillBroken) isInstalledSkill() {}

// Name returns the broken symlink's entry name.
func (s SkillBroken) Name() string { return s.SkillName }

// SkillDir summarizes one harness skills directory.
type SkillDir struct {
	Path    string
	Exists  bool
	Entries []InstalledSkill
}

// InstructionLink describes how a harness's instruction file relates to Global AGENTS.md.
type InstructionLink uint8

const (
	// InstructionMissing means no instruction file is present.
	InstructionMissing InstructionLink = iota
	// InstructionLinked means symlinked to the store file.
	InstructionLinked
	// InstructionImports means a file importing the store file via @path.
	InstructionImports
	// InstructionSeparate means an unrelated user file.
	InstructionSeparate
)

// InstructionView pairs a display path with its InstructionLink state.
type InstructionView struct {
	Path string
	Link InstructionLink
}

// FoundHook is a hook discovered in a harness's config outside Mixtape.
type FoundHook struct {
	Event   string
	Matcher *string
	Command string
	Timeout *uint64
}

// HarnessView summarizes what one harness currently sees on a machine.
type HarnessView struct {
	Kind         kernel.HarnessKind
	Present      bool
	SkillDirs    []SkillDir
	Instructions []InstructionView
	HookConfig   *string
	Hooks        []FoundHook
}

// Sees reports whether any skill directory for h contains name.
func (h HarnessView) Sees(name string) bool {
	for _, d := range h.SkillDirs {
		for _, e := range d.Entries {
			if e.Name() == name {
				return true
			}
		}
	}
	return false
}

// ProjectHarness describes what one harness reads inside a project repo.
type ProjectHarness struct {
	Kind         kernel.HarnessKind
	Skills       []string
	Instructions *string
}

// ProjectView summarizes harness visibility inside one project repo.
type ProjectView struct {
	Project   kernel.Slug
	Harnesses []ProjectHarness
}

// PairRequest is sent by a client to pair with a one-time hub code.
type PairRequest struct {
	Code     string  `json:"code"`
	Hub      string  `json:"hub"`
	Machine  string  `json:"machine"`
	User     string  `json:"user"`
	Replaces *string `json:"replaces,omitempty"`
}

// PairResponse is returned by the hub upon successful pairing.
type PairResponse struct {
	ClientID      string     `json:"client_id"`
	Token         string     `json:"token"`
	Hub           string     `json:"hub"`
	OwnerKeys     []OwnerKey `json:"owner_keys"`
	Machine       *string    `json:"machine,omitempty"`
	LatestRelease *uint64    `json:"latest_release,omitempty"`
}

// OutsideHookSummary carries compact, secret-masked metadata for an outside hook.
type OutsideHookSummary struct {
	Key       string  `json:"key,omitempty"`
	Event     string  `json:"event"`
	Matcher   *string `json:"matcher,omitempty"`
	Command   string  `json:"command"`
	Config    string  `json:"config,omitempty"`
	Name      string  `json:"name,omitempty"`
	Timeout   *uint64 `json:"timeout,omitempty"`
	ToolOwner *string `json:"tool_owner,omitempty"`
	Blocked   *string `json:"blocked,omitempty"`
}

// EffectiveToolOwner returns advisory tool provenance, supporting both ToolOwner
// and legacy `Blocked: "Added by <tool>"` from older clients.
func (s OutsideHookSummary) EffectiveToolOwner() (string, bool) {
	if s.ToolOwner != nil && *s.ToolOwner != "" {
		return *s.ToolOwner, true
	}
	if s.Blocked != nil {
		if t, ok := strings.CutPrefix(*s.Blocked, "Added by "); ok && t != "" {
			return t, true
		}
	}
	return "", false
}

// EffectiveHardBlocked returns the hard block reason, excluding legacy advisory tool markers.
func (s OutsideHookSummary) EffectiveHardBlocked() (string, bool) {
	if s.Blocked == nil || *s.Blocked == "" {
		return "", false
	}
	if s.ToolOwner == nil && strings.HasPrefix(*s.Blocked, "Added by ") {
		return "", false
	}
	return *s.Blocked, true
}

func cleanBounded(text string, maxChars int) string {
	var out strings.Builder
	lastSpace := true
	for _, r := range text {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace {
				out.WriteByte(' ')
				lastSpace = true
			}
		} else {
			out.WriteRune(r)
			lastSpace = false
		}
	}
	trimmed := strings.TrimSpace(out.String())
	if utf8.RuneCountInString(trimmed) <= maxChars {
		return trimmed
	}
	if maxChars <= 0 {
		return ""
	}
	var cut strings.Builder
	count := 0
	limit := maxChars - 1
	for _, r := range trimmed {
		if count >= limit {
			break
		}
		cut.WriteRune(r)
		count++
	}
	cut.WriteRune('…')
	return cut.String()
}

// CommandHoldsSecret reports whether command carries an inline secret or credential flag.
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

// RedactHookCommand masks inline and argument-level secrets and bounds a hook command.
func RedactHookCommand(command string) string {
	normalized := cleanBounded(command, 2048)
	if normalized == "" {
		return ""
	}
	masked := secret.MaskSecrets(normalized)
	words := strings.Fields(masked)
	var cmdName string
	if len(words) > 0 {
		cmdName = words[0]
	}
	argMasked := strings.Join(secret.MaskCommand(cmdName, words), " ")
	safe := argMasked
	if _, found := secret.FirstLine(argMasked); found {
		safe = secret.Hidden
	}
	return cleanBounded(safe, MaxOutsideHookCommandChars)
}

// SanitizeOutsideHook sanitizes and bounds every field of an OutsideHookSummary.
func SanitizeOutsideHook(item OutsideHookSummary) OutsideHookSummary {
	var matcher *string
	if item.Matcher != nil {
		if m := cleanBounded(*item.Matcher, maxOutsideHookFieldChars); m != "" {
			matcher = &m
		}
	}
	var timeout *uint64
	if item.Timeout != nil && *item.Timeout > 0 && *item.Timeout <= math.MaxUint32 {
		v := *item.Timeout
		timeout = &v
	}
	var toolOwner *string
	if item.ToolOwner != nil {
		if t := cleanBounded(*item.ToolOwner, 80); t != "" {
			toolOwner = &t
		}
	}
	var blocked *string
	if item.Blocked != nil {
		if b := cleanBounded(*item.Blocked, maxOutsideHookFieldChars); b != "" {
			blocked = &b
		}
	}
	return OutsideHookSummary{
		Key:       cleanBounded(item.Key, maxOutsideHookFieldChars),
		Event:     cleanBounded(item.Event, 80),
		Matcher:   matcher,
		Command:   RedactHookCommand(item.Command),
		Config:    cleanBounded(item.Config, maxOutsideHookFieldChars),
		Name:      cleanBounded(item.Name, 120),
		Timeout:   timeout,
		ToolOwner: toolOwner,
		Blocked:   blocked,
	}
}

// OutsideMCPTransport identifies the transport of an unmanaged MCP server.
type OutsideMCPTransport string

const (
	// TransportStdio is a local stdio server.
	TransportStdio OutsideMCPTransport = "stdio"
	// TransportHTTP is a Streamable HTTP server.
	TransportHTTP OutsideMCPTransport = "http"
	// TransportSSE is a legacy SSE HTTP server.
	TransportSSE OutsideMCPTransport = "sse"
)

// Label returns "stdio", "http", or "sse".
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

// IsRemote returns true for HTTP or SSE transports.
func (t OutsideMCPTransport) IsRemote() bool {
	switch t {
	case TransportHTTP, TransportSSE:
		return true
	case TransportStdio:
		return false
	}
	return false
}

// OutsideMCPReport carries secret-free metadata for one unmanaged MCP server.
type OutsideMCPReport struct {
	Key           string              `json:"key,omitempty"`
	Name          string              `json:"name"`
	Transport     OutsideMCPTransport `json:"transport"`
	Target        string              `json:"target,omitempty"`
	Command       string              `json:"command,omitempty"`
	Args          []string            `json:"args,omitempty"`
	Env           map[string]string   `json:"env,omitempty"`
	URL           *string             `json:"url,omitempty"`
	HasSecrets    bool                `json:"has_secrets,omitempty"`
	SecretEnvKeys []string            `json:"secret_env_keys,omitempty"`
	Config        string              `json:"config,omitempty"`
	CleanupNotice *string             `json:"cleanup_notice,omitempty"`
}

// RedactedURL is the outcome of RedactMCPURL.
type RedactedURL struct {
	URL       *string
	HadSecret bool
	HadQuery  bool
}

// RedactMCPURL strips userinfo, query strings, fragments, and secret-shaped path segments.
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
	beforeQuery, query, hasQueryPart := strings.Cut(beforeFrag, "?")
	hadQuery := hasQueryPart || hasFrag
	hadSecret := strings.Contains(trimmed, "{secret:") || secret.LooksLikeSecret(trimmed)
	if hasQueryPart {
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
	isASCII := true
	for i := range len(authority) {
		if authority[i] >= 0x80 {
			isASCII = false
			break
		}
	}
	if authority == "" || !isASCII || secret.LooksLikeSecret(authority) {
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
	bounded := cleanBounded(clean, MaxOutsideMCPValueChars)
	return RedactedURL{URL: &bounded, HadSecret: hadSecret, HadQuery: hadQuery}
}

// SanitizeOutsideMCP scrubs and bounds an OutsideMCPReport, returning (_, false) if the
// server name is empty or secret-shaped.
func SanitizeOutsideMCP(item OutsideMCPReport) (OutsideMCPReport, bool) {
	name := cleanBounded(item.Name, 120)
	if name == "" || secret.LooksLikeSecret(name) || secret.KeyLikeName(name) {
		return OutsideMCPReport{}, false
	}
	config := cleanBounded(item.Config, MaxOutsideMCPValueChars)
	if secret.LooksLikeSecret(config) || CommandHoldsSecret(config) {
		config = ""
	}
	key := cleanBounded(item.Key, MaxOutsideMCPValueChars)
	if secret.LooksLikeSecret(key) || CommandHoldsSecret(key) {
		key = ""
	}
	hasSecrets := item.HasSecrets
	var secretEnvKeys []string
	for _, k := range item.SecretEnvKeys {
		ck := cleanBounded(k, 128)
		if ck == "" || secret.KeyLikeName(ck) || secret.LooksLikeSecret(ck) {
			continue
		}
		if len(secretEnvKeys) >= maxOutsideMCPSecretKeys {
			break
		}
		secretEnvKeys = append(secretEnvKeys, ck)
	}
	slices.Sort(secretEnvKeys)
	secretEnvKeys = slices.Compact(secretEnvKeys)

	var url *string
	if item.Transport.IsRemote() {
		rawURL := item.Target
		if item.URL != nil {
			rawURL = *item.URL
		}
		red := RedactMCPURL(rawURL)
		if red.HadSecret {
			hasSecrets = true
		}
		url = red.URL
	}

	var command string
	var args []string
	var env map[string]string
	if item.Transport == TransportStdio && !hasSecrets {
		candCmd := cleanBounded(item.Command, MaxOutsideMCPValueChars)
		argLimit := min(len(item.Args), maxOutsideMCPArgs)
		candArgs := make([]string, 0, argLimit)
		for _, a := range item.Args[:argLimit] {
			candArgs = append(candArgs, cleanBounded(a, MaxOutsideMCPValueChars))
		}
		candEnv := make(map[string]string)
		envSecret := false
		envKeys := make([]string, 0, len(item.Env))
		for k := range item.Env {
			envKeys = append(envKeys, k)
		}
		slices.Sort(envKeys)
		if len(envKeys) > maxOutsideMCPEnv {
			envKeys = envKeys[:maxOutsideMCPEnv]
		}
		for _, k := range envKeys {
			ck := cleanBounded(k, 128)
			cv := cleanBounded(item.Env[k], MaxOutsideMCPValueChars)
			if ck == "" || secret.KeyLikeName(ck) || secret.LooksLikeSecret(ck) {
				envSecret = true
				continue
			}
			if secret.InEnv(ck, cv) || secret.LooksLikeSecret(cv) {
				envSecret = true
				if len(secretEnvKeys) < maxOutsideMCPSecretKeys && !slices.Contains(secretEnvKeys, ck) {
					secretEnvKeys = append(secretEnvKeys, ck)
				}
				continue
			}
			candEnv[ck] = cv
		}
		cmdSecret := secret.LooksLikeSecret(candCmd) ||
			CommandHoldsSecret(candCmd) ||
			secret.InCommand(candCmd, candArgs)
		if !cmdSecret {
			for _, a := range candArgs {
				if secret.LooksLikeSecret(a) || CommandHoldsSecret(a) {
					cmdSecret = true
					break
				}
			}
		}
		if envSecret || cmdSecret {
			hasSecrets = true
			slices.Sort(secretEnvKeys)
			secretEnvKeys = slices.Compact(secretEnvKeys)
		} else {
			command = candCmd
			args = candArgs
			if len(candEnv) > 0 {
				env = candEnv
			}
		}
	}

	var target string
	switch {
	case item.Transport.IsRemote():
		if url != nil {
			target = *url
		}
	case hasSecrets:
		var base string
		if item.Command == "" {
			if fields := strings.Fields(item.Target); len(fields) > 0 {
				base = fields[0]
			}
		} else if CommandHoldsSecret(item.Command) {
			if fields := strings.Fields(item.Command); len(fields) > 0 {
				base = fields[0]
			}
		} else {
			base = item.Command
		}
		cleaned := cleanBounded(base, MaxOutsideMCPValueChars)
		if cleaned != "" && !secret.LooksLikeSecret(cleaned) && !CommandHoldsSecret(cleaned) {
			target = RedactHookCommand(cleaned)
		}
	case item.Target != "":
		target = RedactHookCommand(item.Target)
	default:
		parts := append([]string{command}, args...)
		target = RedactHookCommand(strings.Join(parts, " "))
	}

	var cleanupNotice *string
	if item.CleanupNotice != nil {
		if n := cleanBounded(*item.CleanupNotice, MaxOutsideMCPValueChars); n != "" && !secret.LooksLikeSecret(n) {
			cleanupNotice = &n
		}
	}
	return OutsideMCPReport{
		Key:           key,
		Name:          name,
		Transport:     item.Transport,
		Target:        target,
		Command:       command,
		Args:          args,
		Env:           env,
		URL:           url,
		HasSecrets:    hasSecrets,
		SecretEnvKeys: secretEnvKeys,
		Config:        config,
		CleanupNotice: cleanupNotice,
	}, true
}

func sanitizeHomeShown(raw string) (string, bool) {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return "", false
	}
	shown := strings.TrimSpace(raw)
	rest, ok := strings.CutPrefix(shown, "~/")
	if !ok || rest == "" ||
		utf8.RuneCountInString(shown) > maxOutsideFieldChars ||
		strings.ContainsAny(shown, `:\`) {
		return "", false
	}
	for seg := range strings.SplitSeq(rest, "/") {
		if seg == "" || seg == ".." {
			return "", false
		}
	}
	if secret.LooksLikeSecret(shown) || CommandHoldsSecret(shown) {
		return "", false
	}
	return shown, true
}

func sanitizeBlockedReason(raw *string, hasSecret bool) *string {
	const secretMsg = "Holds what looks like a secret; secrets never go in git. Remove the secret first"
	var cleaned *string
	if raw != nil {
		if b := cleanBounded(*raw, maxOutsideFieldChars); b != "" {
			_, hasLine := secret.FirstLine(b)
			if secret.LooksLikeSecret(b) || hasLine || CommandHoldsSecret(b) {
				msg := secretMsg
				cleaned = &msg
			} else {
				cleaned = &b
			}
		}
	}
	if hasSecret && cleaned == nil {
		msg := secretMsg
		return &msg
	}
	return cleaned
}

// OutsideSubagentSummary carries zero-secret metadata for an unmanaged subagent.
type OutsideSubagentSummary struct {
	Key         string  `json:"key,omitempty"`
	Name        string  `json:"name"`
	Shown       string  `json:"shown"`
	Description string  `json:"description,omitempty"`
	Format      string  `json:"format,omitempty"`
	HasSecret   bool    `json:"has_secret,omitempty"`
	Blocked     *string `json:"blocked,omitempty"`
}

// SanitizeOutsideSubagent sanitizes an OutsideSubagentSummary and re-derives its canonical key.
func SanitizeOutsideSubagent(item OutsideSubagentSummary) (OutsideSubagentSummary, bool) {
	name := cleanBounded(item.Name, 120)
	if name == "" || secret.LooksLikeSecret(name) || secret.KeyLikeName(name) {
		return OutsideSubagentSummary{}, false
	}
	shown, ok := sanitizeHomeShown(item.Shown)
	if !ok {
		return OutsideSubagentSummary{}, false
	}
	key := KeepKey(KeepSubagent, shown)
	hasSecret := item.HasSecret
	rawDesc := cleanBounded(item.Description, maxOutsideSubagentDescChars)
	_, descLine := secret.FirstLine(rawDesc)
	desc := rawDesc
	if hasSecret || secret.LooksLikeSecret(rawDesc) || descLine || CommandHoldsSecret(rawDesc) {
		if rawDesc != "" && !hasSecret {
			hasSecret = true
		}
		desc = ""
	}
	format := ""
	switch strings.TrimSpace(item.Format) {
	case "claude", "opencode", "codex":
		format = strings.TrimSpace(item.Format)
	}
	blocked := sanitizeBlockedReason(item.Blocked, hasSecret)
	return OutsideSubagentSummary{
		Key:         key,
		Name:        name,
		Shown:       shown,
		Description: desc,
		Format:      format,
		HasSecret:   hasSecret,
		Blocked:     blocked,
	}, true
}

// OutsideInstructionSummary carries zero-secret metadata for an unmanaged home instruction file.
type OutsideInstructionSummary struct {
	Key           string  `json:"key,omitempty"`
	Shown         string  `json:"shown"`
	ImportsGlobal bool    `json:"imports_global,omitempty"`
	Lines         uint32  `json:"lines"`
	Bytes         uint32  `json:"bytes"`
	HasSecret     bool    `json:"has_secret,omitempty"`
	Blocked       *string `json:"blocked,omitempty"`
}

// SanitizeOutsideInstruction validates and bounds an OutsideInstructionSummary.
func SanitizeOutsideInstruction(item OutsideInstructionSummary) (OutsideInstructionSummary, bool) {
	shown, ok := sanitizeHomeShown(item.Shown)
	if !ok {
		return OutsideInstructionSummary{}, false
	}
	return OutsideInstructionSummary{
		Key:           KeepKey(KeepInstruction, shown),
		Shown:         shown,
		ImportsGlobal: item.ImportsGlobal,
		Lines:         item.Lines,
		Bytes:         item.Bytes,
		HasSecret:     item.HasSecret,
		Blocked:       sanitizeBlockedReason(item.Blocked, item.HasSecret),
	}, true
}

// OutsideMemorySummary carries zero-secret metadata for an unmanaged memory note.
type OutsideMemorySummary struct {
	Key       string       `json:"key,omitempty"`
	File      string       `json:"file"`
	Shown     string       `json:"shown"`
	Project   *kernel.Slug `json:"project,omitempty"`
	FolderKey string       `json:"folder_key,omitempty"`
	HasSecret bool         `json:"has_secret,omitempty"`
	Blocked   *string      `json:"blocked,omitempty"`
}

// SanitizeOutsideMemory validates and bounds an OutsideMemorySummary.
func SanitizeOutsideMemory(item OutsideMemorySummary) (OutsideMemorySummary, bool) {
	file := strings.TrimSpace(item.File)
	if file == "" || utf8.RuneCountInString(file) > 160 ||
		strings.ContainsFunc(file, unicode.IsControl) ||
		strings.ContainsAny(file, `/\:`) ||
		file == "." || file == ".." || strings.HasPrefix(file, ".") ||
		!isLowerMarkdown(file) ||
		secret.LooksLikeSecret(file) || secret.KeyLikeName(file) {
		return OutsideMemorySummary{}, false
	}
	shown, ok := sanitizeHomeShown(item.Shown)
	if !ok {
		return OutsideMemorySummary{}, false
	}
	fk := strings.TrimSpace(item.FolderKey)
	if fk == "" || utf8.RuneCountInString(fk) > 200 ||
		strings.ContainsFunc(fk, unicode.IsControl) ||
		strings.ContainsAny(fk, `/\:`) ||
		fk == "." || fk == ".." ||
		secret.LooksLikeSecret(fk) || CommandHoldsSecret(fk) {
		fk = ""
	}
	return OutsideMemorySummary{
		Key:       KeepKey(KeepMemory, shown),
		File:      file,
		Shown:     shown,
		Project:   item.Project,
		FolderKey: fk,
		HasSecret: item.HasSecret,
		Blocked:   sanitizeBlockedReason(item.Blocked, item.HasSecret),
	}, true
}

// SanitizeMissingRequires bounds, deduplicates, and strips control characters from missing_requires.
func SanitizeMissingRequires(raw map[string][]string) map[string][]string {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	out := make(map[string][]string)
	for _, k := range keys {
		if len(out) >= MaxMissingRequiresSkills {
			break
		}
		skill := cleanBounded(k, maxMissingRequireChars)
		if skill == "" {
			continue
		}
		var cleaned []string
		for _, r := range raw[k] {
			if len(cleaned) >= MaxMissingRequiresPerSkill {
				break
			}
			c := cleanBounded(r, maxMissingRequireChars)
			if c != "" && !slices.Contains(cleaned, c) {
				cleaned = append(cleaned, c)
			}
		}
		if len(cleaned) > 0 {
			out[skill] = cleaned
		}
	}
	return out
}

// HarnessReport describes one harness on a machine after applying a release.
type HarnessReport struct {
	Kind                kernel.HarnessKind          `json:"kind"`
	Present             bool                        `json:"present"`
	SkillsFromMixtape   uint32                      `json:"skills_from_mixtape"`
	SkillsOutside       uint32                      `json:"skills_outside"`
	Broken              uint32                      `json:"broken"`
	Instructions        string                      `json:"instructions"`
	InstructionsOutside []OutsideInstructionSummary `json:"instructions_outside,omitempty"`
	HooksManaged        uint32                      `json:"hooks_managed"`
	HooksOutside        []OutsideHookSummary        `json:"hooks_outside,omitempty"`
	AgentsFromMixtape   uint32                      `json:"agents_from_mixtape"`
	SubagentsOutside    []OutsideSubagentSummary    `json:"subagents_outside,omitempty"`
	MCPFromMixtape      uint32                      `json:"mcp_from_mixtape"`
	MCPServers          []string                    `json:"mcp_servers,omitempty"`
	MCPByHand           []string                    `json:"mcp_by_hand,omitempty"`
	MCPOutside          []OutsideMCPReport          `json:"mcp_outside,omitempty"`
}

// OutsideKind classifies an outside skill entry.
type OutsideKind string

const (
	// OutsideFolder is a real directory.
	OutsideFolder OutsideKind = "folder"
	// OutsideLink is an unmanaged symlink.
	OutsideLink OutsideKind = "link"
	// OutsideBroken is a broken symlink.
	OutsideBroken OutsideKind = "broken"
)

// OutsideSkill carries zero-secret metadata for an unmanaged skill on a paired machine.
type OutsideSkill struct {
	Name        string               `json:"name"`
	Path        string               `json:"path"`
	Kind        OutsideKind          `json:"kind"`
	Target      *string              `json:"target,omitempty"`
	Digest      *string              `json:"digest,omitempty"`
	Key         string               `json:"key,omitempty"`
	Description string               `json:"description,omitempty"`
	Agents      []kernel.HarnessKind `json:"agents,omitempty"`
	ToolOwner   *string              `json:"tool_owner,omitempty"`
	HasSecret   bool                 `json:"has_secret,omitempty"`
	HasScripts  bool                 `json:"has_scripts,omitempty"`
	HasFlags    bool                 `json:"has_flags,omitempty"`
	Blocked     *string              `json:"blocked,omitempty"`
}

// UnmarshalJSON decodes OutsideSkill while skipping retired harness IDs in Agents.
func (s *OutsideSkill) UnmarshalJSON(data []byte) error {
	type outsideSkillAlias OutsideSkill
	var raw struct {
		*outsideSkillAlias
		Agents []string `json:"agents,omitempty"`
	}
	var out OutsideSkill
	raw.outsideSkillAlias = (*outsideSkillAlias)(&out)
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.Agents) > 0 {
		agents, err := parseHarnessSliceSkippingRetired(raw.Agents)
		if err != nil {
			return err
		}
		if len(agents) > 0 {
			out.Agents = agents
		}
	}
	*s = out
	return nil
}

// SanitizeOutsideSkill scrubs secrets, bounds fields, and re-derives the canonical key.
func SanitizeOutsideSkill(item OutsideSkill) (OutsideSkill, bool) {
	name := cleanBounded(item.Name, 120)
	if name == "" || secret.LooksLikeSecret(name) || secret.KeyLikeName(name) {
		return OutsideSkill{}, false
	}
	path, ok := sanitizeHomeShown(item.Path)
	if !ok {
		return OutsideSkill{}, false
	}
	key := KeepKey(KeepSkill, path)

	var target *string
	if item.Target != nil {
		t := cleanBounded(*item.Target, maxOutsideFieldChars)
		_, tLine := secret.FirstLine(t)
		if t != "" && !secret.LooksLikeSecret(t) && !tLine && !CommandHoldsSecret(t) {
			target = &t
		}
	}

	var digest *string
	if item.Digest != nil {
		d := strings.TrimSpace(*item.Digest)
		if d != "" && len(d) <= 128 && kernel.IsHex(d, len(d)) {
			digest = &d
		}
	}

	hasSecret := item.HasSecret
	rawDesc := cleanBounded(item.Description, maxOutsideSkillDescChars)
	_, descLine := secret.FirstLine(rawDesc)
	desc := rawDesc
	if hasSecret || secret.LooksLikeSecret(rawDesc) || descLine || CommandHoldsSecret(rawDesc) {
		if rawDesc != "" && !hasSecret {
			hasSecret = true
		}
		desc = ""
	}

	const harnessCount = 14
	var agents []kernel.HarnessKind
	for _, h := range item.Agents {
		if !slices.Contains(agents, h) && len(agents) < harnessCount {
			agents = append(agents, h)
		}
	}

	var toolOwner *string
	if item.ToolOwner != nil {
		t := cleanBounded(*item.ToolOwner, 80)
		_, tLine := secret.FirstLine(t)
		if t != "" && !secret.LooksLikeSecret(t) && !tLine && !CommandHoldsSecret(t) {
			toolOwner = &t
		}
	}

	if item.Blocked != nil {
		_, bLine := secret.FirstLine(*item.Blocked)
		if secret.LooksLikeSecret(*item.Blocked) || bLine || CommandHoldsSecret(*item.Blocked) {
			hasSecret = true
		}
	}
	blocked := sanitizeBlockedReason(item.Blocked, hasSecret)
	if item.Kind == OutsideBroken && blocked == nil {
		msg := "Broken link"
		blocked = &msg
	}

	return OutsideSkill{
		Name:        name,
		Path:        path,
		Kind:        item.Kind,
		Target:      target,
		Digest:      digest,
		Key:         key,
		Description: desc,
		Agents:      agents,
		ToolOwner:   toolOwner,
		HasSecret:   hasSecret,
		HasScripts:  item.HasScripts,
		HasFlags:    item.HasFlags,
		Blocked:     blocked,
	}, true
}

// KeptCopy records a backup copy mxtp kept before replacing or removing a file.
type KeptCopy struct {
	Original string `json:"original"`
	Copy     string `json:"copy"`
}

// NetErrorKind classifies why mxtp could not reach the hub.
type NetErrorKind string

const (
	// NetErrDNS indicates DNS resolution failure.
	NetErrDNS NetErrorKind = "dns"
	// NetErrTLS indicates TLS handshake failure.
	NetErrTLS NetErrorKind = "tls"
	// NetErrRefused indicates connection refused.
	NetErrRefused NetErrorKind = "refused"
	// NetErrTimeout indicates request timeout.
	NetErrTimeout NetErrorKind = "timeout"
	// NetErrOther indicates any other or future network error kind.
	NetErrOther NetErrorKind = "other"
)

// Label returns the short status label ("DNS", "TLS", ...).
func (k NetErrorKind) Label() string {
	switch k {
	case NetErrDNS:
		return "DNS"
	case NetErrTLS:
		return "TLS"
	case NetErrRefused:
		return "connection refused"
	case NetErrTimeout:
		return "timed out"
	case NetErrOther:
		return "network error"
	}
	return "network error"
}

// UnmarshalJSON maps unknown future error kinds to NetErrOther (matching #[serde(other)]).
func (k *NetErrorKind) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch NetErrorKind(raw) {
	case NetErrDNS:
		*k = NetErrDNS
	case NetErrTLS:
		*k = NetErrTLS
	case NetErrRefused:
		*k = NetErrRefused
	case NetErrTimeout:
		*k = NetErrTimeout
	case NetErrOther:
		*k = NetErrOther
	default:
		*k = NetErrOther
	}
	return nil
}

// ProblemKind is the sealed sum type classifying a reported client problem (Decision 0089).
//
//sumtype:decl
type ProblemKind interface {
	isProblemKind()
	IsFault() bool
}

// ProblemHubUnreachable indicates a network failure reaching the hub.
type ProblemHubUnreachable struct{ Cause NetErrorKind }

func (ProblemHubUnreachable) isProblemKind() {}

// IsFault returns true.
func (ProblemHubUnreachable) IsFault() bool { return true }

// ProblemAuthRevoked indicates revoked client/gateway credentials.
type ProblemAuthRevoked struct{}

func (ProblemAuthRevoked) isProblemKind() {}

// IsFault returns true.
func (ProblemAuthRevoked) IsFault() bool { return true }

// ProblemDelegationRefused indicates a delegated update needed an owner passkey signature.
type ProblemDelegationRefused struct{}

func (ProblemDelegationRefused) isProblemKind() {}

// IsFault returns true.
func (ProblemDelegationRefused) IsFault() bool { return true }

// ProblemClockUntrusted indicates the machine clock was not synchronized.
type ProblemClockUntrusted struct{}

func (ProblemClockUntrusted) isProblemKind() {}

// IsFault returns true.
func (ProblemClockUntrusted) IsFault() bool { return true }

// ProblemNotesToBringIn indicates local notes awaiting owner import (non-fault).
type ProblemNotesToBringIn struct {
	Count   int
	Folders int
}

func (ProblemNotesToBringIn) isProblemKind() {}

// IsFault returns false.
func (ProblemNotesToBringIn) IsFault() bool { return false }

// ProblemHookSkipped indicates a hook skipped on this machine (non-fault).
type ProblemHookSkipped struct{ Name string }

func (ProblemHookSkipped) isProblemKind() {}

// IsFault returns false.
func (ProblemHookSkipped) IsFault() bool { return false }

// ProblemSkillSkipped indicates a skill skipped on this machine (non-fault).
type ProblemSkillSkipped struct{ Name string }

func (ProblemSkillSkipped) isProblemKind() {}

// IsFault returns false.
func (ProblemSkillSkipped) IsFault() bool { return false }

// ProblemWriteFailed indicates a planned write failed.
type ProblemWriteFailed struct{}

func (ProblemWriteFailed) isProblemKind() {}

// IsFault returns true.
func (ProblemWriteFailed) IsFault() bool { return true }

// ProblemSkillShadowed indicates a project's own skill shadowed a global skill (non-fault).
type ProblemSkillShadowed struct {
	Name    string
	Project string
}

func (ProblemSkillShadowed) isProblemKind() {}

// IsFault returns false.
func (ProblemSkillShadowed) IsFault() bool { return false }

// ProblemBuildRefused indicates an unsigned/unmatched mxtp binary was refused.
type ProblemBuildRefused struct{}

func (ProblemBuildRefused) isProblemKind() {}

// IsFault returns true.
func (ProblemBuildRefused) IsFault() bool { return true }

// ProblemBuildRolledBack indicates a signed mxtp build failed and rolled back.
type ProblemBuildRolledBack struct{}

func (ProblemBuildRolledBack) isProblemKind() {}

// IsFault returns true.
func (ProblemBuildRolledBack) IsFault() bool { return true }

// ProblemOther represents any other or future client problem kind.
type ProblemOther struct{}

func (ProblemOther) isProblemKind() {}

// IsFault returns true.
func (ProblemOther) IsFault() bool { return true }

// ReportedProblem pairs a typed ProblemKind with the human-readable sentence mxtp printed.
type ReportedProblem struct {
	Kind ProblemKind
	Text string
}

// MarshalJSON encodes ReportedProblem flat with `"kind"`, variant fields, and `"text"`.
func (rp ReportedProblem) MarshalJSON() ([]byte, error) {
	switch k := rp.Kind.(type) {
	case ProblemHubUnreachable:
		return json.Marshal(struct {
			Kind  string       `json:"kind"`
			Cause NetErrorKind `json:"cause"`
			Text  string       `json:"text"`
		}{Kind: "hub-unreachable", Cause: k.Cause, Text: rp.Text})
	case ProblemAuthRevoked:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}{Kind: "auth-revoked", Text: rp.Text})
	case ProblemDelegationRefused:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}{Kind: "delegation-refused", Text: rp.Text})
	case ProblemClockUntrusted:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}{Kind: "clock-untrusted", Text: rp.Text})
	case ProblemNotesToBringIn:
		return json.Marshal(struct {
			Kind    string `json:"kind"`
			Count   int    `json:"count"`
			Folders int    `json:"folders"`
			Text    string `json:"text"`
		}{Kind: "notes-to-bring-in", Count: k.Count, Folders: k.Folders, Text: rp.Text})
	case ProblemHookSkipped:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
			Text string `json:"text"`
		}{Kind: "hook-skipped", Name: k.Name, Text: rp.Text})
	case ProblemSkillSkipped:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
			Text string `json:"text"`
		}{Kind: "skill-skipped", Name: k.Name, Text: rp.Text})
	case ProblemWriteFailed:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}{Kind: "write-failed", Text: rp.Text})
	case ProblemSkillShadowed:
		return json.Marshal(struct {
			Kind    string `json:"kind"`
			Name    string `json:"name"`
			Project string `json:"project"`
			Text    string `json:"text"`
		}{Kind: "skill-shadowed", Name: k.Name, Project: k.Project, Text: rp.Text})
	case ProblemBuildRefused:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}{Kind: "build-refused", Text: rp.Text})
	case ProblemBuildRolledBack:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}{Kind: "build-rolled-back", Text: rp.Text})
	case ProblemOther:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}{Kind: "other", Text: rp.Text})
	default:
		return nil, errors.New("empty problem kind")
	}
}

// UnmarshalJSON decodes a ReportedProblem, mapping unknown kind tags to ProblemOther.
func (rp *ReportedProblem) UnmarshalJSON(data []byte) error {
	var raw struct {
		Kind    *string       `json:"kind"`
		Text    *string       `json:"text"`
		Cause   *NetErrorKind `json:"cause"`
		Count   *int          `json:"count"`
		Folders *int          `json:"folders"`
		Name    *string       `json:"name"`
		Project *string       `json:"project"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.Kind == nil || raw.Text == nil {
		return errors.New("reported problem requires kind and text")
	}
	rp.Text = *raw.Text
	switch *raw.Kind {
	case "hub-unreachable":
		if raw.Cause == nil {
			return errors.New("hub-unreachable requires cause")
		}
		rp.Kind = ProblemHubUnreachable{Cause: *raw.Cause}
	case "auth-revoked":
		rp.Kind = ProblemAuthRevoked{}
	case "delegation-refused":
		rp.Kind = ProblemDelegationRefused{}
	case "clock-untrusted":
		rp.Kind = ProblemClockUntrusted{}
	case "notes-to-bring-in":
		if raw.Count == nil || raw.Folders == nil || *raw.Count < 0 || *raw.Folders < 0 {
			return errors.New("notes-to-bring-in requires non-negative count and folders")
		}
		rp.Kind = ProblemNotesToBringIn{Count: *raw.Count, Folders: *raw.Folders}
	case "hook-skipped":
		if raw.Name == nil {
			return errors.New("hook-skipped requires name")
		}
		rp.Kind = ProblemHookSkipped{Name: *raw.Name}
	case "skill-skipped":
		if raw.Name == nil {
			return errors.New("skill-skipped requires name")
		}
		rp.Kind = ProblemSkillSkipped{Name: *raw.Name}
	case "write-failed":
		rp.Kind = ProblemWriteFailed{}
	case "skill-shadowed":
		if raw.Name == nil || raw.Project == nil {
			return errors.New("skill-shadowed requires name and project")
		}
		rp.Kind = ProblemSkillShadowed{Name: *raw.Name, Project: *raw.Project}
	case "build-refused":
		rp.Kind = ProblemBuildRefused{}
	case "build-rolled-back":
		rp.Kind = ProblemBuildRolledBack{}
	default:
		rp.Kind = ProblemOther{}
	}
	return nil
}

// LenientProblems decodes a JSON array of ReportedProblem while silently dropping
// individual malformed items (matching Rust's lenient_problems).
type LenientProblems []ReportedProblem

// UnmarshalJSON skips malformed array elements instead of failing the whole Report.
func (lp *LenientProblems) UnmarshalJSON(data []byte) error {
	var rawItems []json.RawMessage
	if err := json.Unmarshal(data, &rawItems); err != nil {
		return err
	}
	out := make([]ReportedProblem, 0, len(rawItems))
	for _, raw := range rawItems {
		var item ReportedProblem
		if err := json.Unmarshal(raw, &item); err == nil {
			out = append(out, item)
		}
	}
	*lp = out
	return nil
}

// IsBenignRequiresSkip reports whether a problem line is an expected optional-requires skip.
func IsBenignRequiresSkip(problem string) bool {
	trimmed := strings.TrimSpace(problem)
	if rest, ok := strings.CutPrefix(trimmed, "skill "); ok {
		if name, _, found := strings.Cut(rest, " skipped here: requires "); found && strings.TrimSpace(name) != "" {
			return true
		}
	}
	if rest, ok := strings.CutPrefix(trimmed, "MCP server "); ok {
		if name, _, found := strings.Cut(rest, " isn't set up on this machine: a path it requires is missing"); found && strings.TrimSpace(name) != "" {
			return true
		}
	}
	return false
}

// ContactError records when a run of failed hub contacts began and why.
type ContactError struct {
	At   uint64       `json:"at"`
	Kind NetErrorKind `json:"kind"`
}

// Overrides records machine-local opt-outs stored in ~/.config/mixtape/overrides.toml.
type Overrides struct {
	SkillsOff []string `json:"skills_off,omitempty"`
	HooksOff  []string `json:"hooks_off,omitempty"`
}

// IsEmpty returns true when no overrides are set.
func (o Overrides) IsEmpty() bool {
	return len(o.SkillsOff) == 0 && len(o.HooksOff) == 0
}

// Report is what a paired client posts to the hub after each sync pass.
type Report struct {
	Release                 *uint64                          `json:"release"`
	At                      uint64                           `json:"at"`
	Harnesses               []HarnessReport                  `json:"harnesses"`
	Problems                []string                         `json:"problems"`
	MCPSkipped              []string                         `json:"mcp_skipped,omitempty"`
	Outside                 []OutsideSkill                   `json:"outside,omitempty"`
	Kept                    []KeptCopy                       `json:"kept,omitempty"`
	KeptEdits               []KeptCopy                       `json:"kept_edits,omitempty"`
	Overrides               *Overrides                       `json:"overrides,omitempty"`
	ProblemItems            LenientProblems                  `json:"problem_items,omitempty"`
	ProtocolVersion         *uint32                          `json:"protocol_version,omitempty"`
	ClientVersion           *string                          `json:"client_version,omitempty"`
	LastHubOKAt             *uint64                          `json:"last_hub_ok_at,omitempty"`
	LastContactError        *ContactError                    `json:"last_contact_error,omitempty"`
	T3OverlayEnabled        bool                             `json:"t3_overlay_enabled,omitempty"`
	MissingRequires         map[string][]string              `json:"missing_requires,omitempty"`
	MemoryOutside           []OutsideMemorySummary           `json:"memory_outside,omitempty"`
	CookieDomainsDiscovered []cookies.DiscoveredCookieDomain `json:"cookie_domains_discovered,omitempty"`
	AgentsDiscovered        []agents.DiscoveredAgent         `json:"agents_discovered,omitempty"`
}

// UnmarshalJSON decodes Report while gracefully dropping legacy entries for
// retired harnesses (such as "gemini" / "gemini-cli") and unknown future agent
// discovery providers, sanitizing and bounding agents_discovered, while still
// rejecting truly unknown harness IDs.
func (r *Report) UnmarshalJSON(data []byte) error {
	type reportAlias Report
	var raw struct {
		*reportAlias
		Harnesses        []json.RawMessage `json:"harnesses"`
		Outside          []json.RawMessage `json:"outside,omitempty"`
		AgentsDiscovered []json.RawMessage `json:"agents_discovered,omitempty"`
	}
	var out Report
	raw.reportAlias = (*reportAlias)(&out)
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.Harnesses != nil {
		harnesses := make([]HarnessReport, 0, len(raw.Harnesses))
		for _, item := range raw.Harnesses {
			var probe struct {
				Kind string `json:"kind"`
			}
			if err := json.Unmarshal(item, &probe); err == nil && kernel.IsRetiredHarness(probe.Kind) {
				continue
			}
			var hr HarnessReport
			if err := json.Unmarshal(item, &hr); err != nil {
				return err
			}
			harnesses = append(harnesses, hr)
		}
		out.Harnesses = harnesses
	}
	if raw.Outside != nil {
		outside := make([]OutsideSkill, 0, len(raw.Outside))
		for _, item := range raw.Outside {
			var probe struct {
				Agents []string `json:"agents"`
			}
			if err := json.Unmarshal(item, &probe); err == nil && len(probe.Agents) > 0 {
				allRetired := true
				for _, a := range probe.Agents {
					if !kernel.IsRetiredHarness(a) {
						allRetired = false
						break
					}
				}
				if allRetired {
					continue
				}
			}
			var sk OutsideSkill
			if err := json.Unmarshal(item, &sk); err != nil {
				return err
			}
			outside = append(outside, sk)
		}
		out.Outside = outside
	}
	if raw.AgentsDiscovered != nil {
		discovered := make([]agents.DiscoveredAgent, 0, min(len(raw.AgentsDiscovered), agents.MaxDiscoveredAgentsPerMachine))
		for _, item := range raw.AgentsDiscovered {
			var probe struct {
				Provider string `json:"provider"`
			}
			if err := json.Unmarshal(item, &probe); err == nil {
				if _, pErr := agents.ParseProviderKind(probe.Provider); pErr != nil {
					continue
				}
			}
			var wire struct {
				Provider      string `json:"provider"`
				ExternalID    string `json:"external_id,omitempty"`
				DisplayName   string `json:"display_name"`
				SuggestedSlug string `json:"suggested_slug"`
				Role          string `json:"role,omitempty"`
				Machine       string `json:"machine,omitempty"`
				Endpoint      string `json:"endpoint,omitempty"`
				NotesCount    int    `json:"notes_count,omitempty"`
				SkillsCount   int    `json:"skills_count,omitempty"`
				RoutinesCount int    `json:"routines_count,omitempty"`
				MCPCount      int    `json:"mcp_count,omitempty"`
				CanPush       bool   `json:"can_push,omitempty"`
				DetectedAt    int64  `json:"detected_at,omitempty"`
			}
			if err := json.Unmarshal(item, &wire); err != nil {
				return err
			}
			prov, pErr := agents.ParseProviderKind(wire.Provider)
			if pErr != nil {
				continue
			}
			discovered = append(discovered, agents.DiscoveredAgent{
				Provider:      prov,
				ExternalID:    wire.ExternalID,
				DisplayName:   wire.DisplayName,
				SuggestedSlug: kernel.Slug(wire.SuggestedSlug),
				Role:          wire.Role,
				Machine:       wire.Machine,
				Endpoint:      wire.Endpoint,
				NotesCount:    wire.NotesCount,
				SkillsCount:   wire.SkillsCount,
				RoutinesCount: wire.RoutinesCount,
				MCPCount:      wire.MCPCount,
				CanPush:       wire.CanPush,
				DetectedAt:    wire.DetectedAt,
			})
		}
		out.AgentsDiscovered = agents.SanitizeDiscoveredAgents(discovered)
	}
	*r = out
	return nil
}

// TypedProblems returns ProblemItems when present, or (nil, false) for legacy clients.
func (r Report) TypedProblems() ([]ReportedProblem, bool) {
	if len(r.ProblemItems) == 0 {
		return nil, false
	}
	return r.ProblemItems, true
}

// ClientSummary describes one paired OS account on a machine in admin API responses.
type ClientSummary struct {
	ID       string   `json:"id"`
	User     string   `json:"user"`
	Paired   uint64   `json:"paired"`
	LastSeen *uint64  `json:"last_seen"`
	Release  *uint64  `json:"release"`
	Problems []string `json:"problems"`
}

// MachineSummary describes one machine known to the hub.
type MachineSummary struct {
	Name    string          `json:"name"`
	Hub     bool            `json:"hub"`
	Clients []ClientSummary `json:"clients"`
}

// MachinesListResponse is the hub's machine inventory for `mxtp machines`.
type MachinesListResponse struct {
	Hub           string           `json:"hub"`
	Origin        string           `json:"origin"`
	LatestRelease *uint64          `json:"latest_release"`
	Machines      []MachineSummary `json:"machines"`
}

// PairCodeResponse carries a one-time pairing code and install command.
type PairCodeResponse struct {
	Origin     string `json:"origin"`
	Code       string `json:"code"`
	Command    string `json:"command"`
	TTLSeconds uint64 `json:"ttl_seconds"`
}

// AddMachineRequest requests adding a tracked machine name on the hub.
type AddMachineRequest struct {
	Name string `json:"name"`
}

// RemoveMachineResponse reports what removing a machine or client deleted.
type RemoveMachineResponse struct {
	RemovedMachine bool `json:"removed_machine"`
	RemovedClients int  `json:"removed_clients"`
}
