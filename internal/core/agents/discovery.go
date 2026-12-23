package agents

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// Discovery safety bounds.
const (
	// MaxDiscoveredAgentsPerMachine caps the number of auto-discovered agents
	// reported per paired machine in heartbeat payloads.
	MaxDiscoveredAgentsPerMachine = 32
	// MaxRoleLen caps rune count for a discovered agent's role summary.
	MaxRoleLen = 128
	// maxDiscoveredCount clamps non-negative summary counts reported by probes.
	maxDiscoveredCount = 100000
)

// DiscoveredAgent describes one local or remote external agent detected by a
// read-only discovery probe (metadata + aggregate counts only; never prompt or
// memory bodies, and never credentials).
type DiscoveredAgent struct {
	Provider      ProviderKind `json:"provider"`
	ExternalID    string       `json:"external_id,omitempty"`
	DisplayName   string       `json:"display_name"`
	SuggestedSlug kernel.Slug  `json:"suggested_slug"`
	Role          string       `json:"role,omitempty"`
	Machine       string       `json:"machine,omitempty"`
	Endpoint      string       `json:"endpoint,omitempty"`
	NotesCount    int          `json:"notes_count,omitempty"`
	SkillsCount   int          `json:"skills_count,omitempty"`
	RoutinesCount int          `json:"routines_count,omitempty"`
	MCPCount      int          `json:"mcp_count,omitempty"`
	CanPush       bool         `json:"can_push,omitempty"`
	DetectedAt    int64        `json:"detected_at,omitempty"`
	AvatarColor   string       `json:"avatar_color,omitempty"`
	AvatarVariant string       `json:"avatar_variant,omitempty"`
	AvatarFile    string       `json:"avatar_file,omitempty"`
}

// SanitizeDiscoveredAgents enforces strict bounds, strips control characters,
// scrubs or drops secret-shaped strings via secret.FirstLine and
// secret.LooksLikeSecret, deduplicates entries, caps the slice at
// MaxDiscoveredAgentsPerMachine, and returns a deterministically sorted slice.
func SanitizeDiscoveredAgents(raw []DiscoveredAgent) []DiscoveredAgent {
	if len(raw) == 0 {
		return nil
	}

	cleaned := make([]DiscoveredAgent, 0, min(len(raw), MaxDiscoveredAgentsPerMachine))
	for _, item := range raw {
		if !item.Provider.Valid() {
			continue
		}

		extID := sanitizeDiscoveredExternalID(item.ExternalID)
		displayName := sanitizeDiscoveredText(item.DisplayName, MaxDisplayNameLen)
		role := sanitizeDiscoveredText(item.Role, MaxRoleLen)
		machine := sanitizeDiscoveredText(item.Machine, MaxMachineLen)
		endpoint := sanitizeDiscoveredEndpoint(item.Endpoint)

		if displayName == "" {
			if extID != "" {
				displayName = extID
			} else {
				displayName = item.Provider.DisplayName()
			}
		}

		var suggested kernel.Slug
		if s := strings.TrimSpace(string(item.SuggestedSlug)); s != "" {
			if parsed, err := kernel.NewSlug(s); err == nil && (IsPrefixedUUIDExternalID(string(parsed)) || !isSecretString(string(parsed))) {
				suggested = parsed
			}
		}
		if suggested == "" {
			suggested = DeriveWorkspaceSlug(displayName, extID, nil)
		}

		detectedAt := item.DetectedAt
		if detectedAt < 0 {
			detectedAt = 0
		}

		avatarColor, _ := NormalizeAvatarColor(item.AvatarColor)
		avatarVariant := strings.TrimSpace(item.AvatarVariant)
		if avatarVariant != "" && ValidateAvatarVariant(avatarVariant) != nil {
			avatarVariant = ""
		}
		avatarFile := strings.TrimSpace(item.AvatarFile)
		if avatarFile != "" && ValidateAvatarFile(avatarFile) != nil {
			avatarFile = ""
		}

		cleaned = append(cleaned, DiscoveredAgent{
			Provider:      item.Provider,
			ExternalID:    extID,
			DisplayName:   displayName,
			SuggestedSlug: suggested,
			Role:          role,
			Machine:       machine,
			Endpoint:      endpoint,
			NotesCount:    clampDiscoveredCount(item.NotesCount),
			SkillsCount:   clampDiscoveredCount(item.SkillsCount),
			RoutinesCount: clampDiscoveredCount(item.RoutinesCount),
			MCPCount:      clampDiscoveredCount(item.MCPCount),
			CanPush:       item.CanPush,
			DetectedAt:    detectedAt,
			AvatarColor:   avatarColor,
			AvatarVariant: avatarVariant,
			AvatarFile:    avatarFile,
		})
	}

	if len(cleaned) == 0 {
		return nil
	}

	// Sort deterministically before deduplicating so output is independent of input order.
	slices.SortFunc(cleaned, compareDiscoveredAgents)

	type dedupeKey struct {
		provider ProviderKind
		machine  string
		identity string
	}
	seen := make(map[dedupeKey]int, len(cleaned))
	out := make([]DiscoveredAgent, 0, min(len(cleaned), MaxDiscoveredAgentsPerMachine))
	for _, item := range cleaned {
		identity := strings.ToLower(item.ExternalID)
		if identity == "" {
			identity = string(item.SuggestedSlug)
		}
		k := dedupeKey{
			provider: item.Provider,
			machine:  strings.ToLower(item.Machine),
			identity: identity,
		}
		if idx, dup := seen[k]; dup {
			// Merge deterministically: prefer newer detection timestamp and preserve richer non-empty metadata.
			existing := out[idx]
			if item.DetectedAt > existing.DetectedAt {
				existing.DetectedAt = item.DetectedAt
			}
			if existing.Role == "" && item.Role != "" {
				existing.Role = item.Role
			}
			if existing.Endpoint == "" && item.Endpoint != "" {
				existing.Endpoint = item.Endpoint
			}
			if item.NotesCount > existing.NotesCount {
				existing.NotesCount = item.NotesCount
			}
			if item.SkillsCount > existing.SkillsCount {
				existing.SkillsCount = item.SkillsCount
			}
			if item.RoutinesCount > existing.RoutinesCount {
				existing.RoutinesCount = item.RoutinesCount
			}
			if item.MCPCount > existing.MCPCount {
				existing.MCPCount = item.MCPCount
			}
			existing.CanPush = existing.CanPush || item.CanPush
			if existing.AvatarColor == "" && item.AvatarColor != "" {
				existing.AvatarColor = item.AvatarColor
			}
			if existing.AvatarVariant == "" && item.AvatarVariant != "" {
				existing.AvatarVariant = item.AvatarVariant
			}
			if existing.AvatarFile == "" && item.AvatarFile != "" {
				existing.AvatarFile = item.AvatarFile
			}
			out[idx] = existing
			continue
		}
		seen[k] = len(out)
		out = append(out, item)
	}

	slices.SortFunc(out, compareDiscoveredAgents)
	if len(out) > MaxDiscoveredAgentsPerMachine {
		out = out[:MaxDiscoveredAgentsPerMachine]
	}
	return out
}

// DeriveWorkspaceSlug derives a deterministic, valid kernel.Slug from
// displayName (falling back to externalID, then "agent"), appending numeric
// suffixes ("-2", "-3", ...) when needed to avoid collisions with existing.
func DeriveWorkspaceSlug(displayName, externalID string, existing map[kernel.Slug]struct{}) kernel.Slug {
	base := slugifyWorkspaceName(displayName)
	if base == "" {
		base = slugifyWorkspaceName(externalID)
	}
	if base == "" || (!IsPrefixedUUIDExternalID(base) && isSecretString(base)) {
		base = "agent"
	}
	base = clampSlugText(base, kernel.MaxSlugLen)
	if _, err := kernel.NewSlug(base); err != nil {
		base = "agent"
	}

	candidate := kernel.Slug(base)
	if !slugTaken(candidate, existing) {
		return candidate
	}
	for n := 2; ; n++ {
		suffix := "-" + strconv.Itoa(n)
		maxPrefix := kernel.MaxSlugLen - len(suffix)
		prefix := clampSlugText(base, maxPrefix)
		if prefix == "" {
			prefix = "agent"
		}
		raw := prefix + suffix
		if parsed, err := kernel.NewSlug(raw); err == nil && !slugTaken(parsed, existing) {
			return parsed
		}
	}
}

func slugTaken(slug kernel.Slug, existing map[kernel.Slug]struct{}) bool {
	if len(existing) == 0 {
		return false
	}
	_, ok := existing[slug]
	return ok
}

func slugifyWorkspaceName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || (!IsPrefixedUUIDExternalID(trimmed) && isSecretString(trimmed)) {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(trimmed), kernel.MaxSlugLen))
	lastHyphen := true
	for _, r := range strings.ToLower(trimmed) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastHyphen = false
		} else if !lastHyphen {
			b.WriteByte('-')
			lastHyphen = true
		}
		if b.Len() >= kernel.MaxSlugLen {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func clampSlugText(s string, maxLen int) string {
	if maxLen <= 0 || s == "" {
		return ""
	}
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	return strings.Trim(s, "-")
}

func compareDiscoveredAgents(a, b DiscoveredAgent) int {
	if c := cmp.Compare(string(a.Provider), string(b.Provider)); c != 0 {
		return c
	}
	if c := cmp.Compare(strings.ToLower(a.Machine), strings.ToLower(b.Machine)); c != 0 {
		return c
	}
	if c := cmp.Compare(string(a.SuggestedSlug), string(b.SuggestedSlug)); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ExternalID, b.ExternalID); c != 0 {
		return c
	}
	return cmp.Compare(a.DisplayName, b.DisplayName)
}

func sanitizeDiscoveredText(raw string, maxRunes int) string {
	if raw == "" {
		return ""
	}
	if !utf8.ValidString(raw) {
		raw = strings.ToValidUTF8(raw, "")
	}
	if isSecretString(raw) {
		return ""
	}
	var b strings.Builder
	lastSpace := true
	runes := 0
	for _, r := range raw {
		if r == 0 {
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace && runes < maxRunes {
				b.WriteByte(' ')
				runes++
				lastSpace = true
			}
			continue
		}
		if runes >= maxRunes {
			break
		}
		b.WriteRune(r)
		runes++
		lastSpace = false
	}
	out := strings.TrimSpace(b.String())
	if out == "" || isSecretString(out) {
		return ""
	}
	return out
}

func sanitizeDiscoveredExternalID(raw string) string {
	if raw == "" {
		return ""
	}
	if !utf8.ValidString(raw) {
		raw = strings.ToValidUTF8(raw, "")
	}
	trimmed := strings.TrimSpace(raw)
	if IsPrefixedUUIDExternalID(trimmed) {
		return trimmed
	}
	if isSecretString(raw) {
		return ""
	}
	var b strings.Builder
	for i := range len(raw) {
		c := raw[i]
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '\\' {
			continue
		}
		if b.Len() >= MaxExternalIDLen {
			break
		}
		b.WriteByte(c)
	}
	out := strings.TrimSpace(b.String())
	if out == "" || strings.Contains(out, "..") || validateExternalID(out) != nil || (!IsPrefixedUUIDExternalID(out) && isSecretString(out)) {
		return ""
	}
	return out
}

func sanitizeDiscoveredEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || isSecretString(trimmed) {
		return ""
	}
	if err := ValidateEndpointWithOptions(trimmed, true); err != nil {
		return ""
	}
	return trimmed
}

func isSecretString(s string) bool {
	if s == "" {
		return false
	}
	if _, hasLine := secret.FirstLine(s); hasLine {
		return true
	}
	return secret.LooksLikeSecret(s)
}

func clampDiscoveredCount(n int) int {
	if n <= 0 {
		return 0
	}
	if n > maxDiscoveredCount {
		return maxDiscoveredCount
	}
	return n
}
