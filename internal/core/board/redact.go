package board

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

// ErrActionContainsSecret is returned when a board action payload appears to
// contain a secret or credential.
var ErrActionContainsSecret = errors.New("refused: board action appears to contain a secret or credential")

// TextHasSecret reports whether text appears to contain a secret or credential.
func TextHasSecret(text string) bool {
	if text == "" {
		return false
	}
	if textHasSecret(text) {
		return true
	}
	return strings.Count(RedactText(text), secret.Hidden) > strings.Count(text, secret.Hidden)
}

func jsonValueHasSecret(v any) bool {
	switch val := v.(type) {
	case string:
		return TextHasSecret(val)
	case []any:
		for _, elem := range val {
			if jsonValueHasSecret(elem) {
				return true
			}
		}
	case map[string]any:
		for k, elem := range val {
			if TextHasSecret(k) || jsonValueHasSecret(elem) {
				return true
			}
		}
	}
	return false
}

func jsonHasSecret(raw string) bool {
	if raw == "" {
		return false
	}
	if TextHasSecret(raw) {
		return true
	}
	var decoded any
	if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
		return jsonValueHasSecret(decoded)
	}
	return false
}

// HasSecret reports whether any free-text or JSON field in the action appears
// to contain a secret or credential (including unicode-escaped JSON strings).
func (a Action) HasSecret() bool {
	switch v := a.Value.(type) {
	case ActionReplyThread:
		return TextHasSecret(v.Message)
	case ActionSignalWorkflow:
		if jsonHasSecret(v.ValueJSON) {
			return true
		}
		return v.IdempotencyKey != nil && TextHasSecret(*v.IdempotencyKey)
	case ActionWithdrawWorkflow:
		return v.Reason != nil && TextHasSecret(*v.Reason)
	case ActionCancelWorkflow:
		return v.Reason != nil && TextHasSecret(*v.Reason)
	case ActionResumeWorkflow:
		return false
	default:
		return false
	}
}

func redactJSONValue(v any) any {
	switch val := v.(type) {
	case string:
		return RedactText(val)
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = redactJSONValue(elem)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, elem := range val {
			rk := k
			if TextHasSecret(k) {
				rk = secret.Hidden
			}
			out[rk] = redactJSONValue(elem)
		}
		return out
	default:
		return v
	}
}

func redactJSONString(raw string, maxBytes int) string {
	if raw == "" {
		return ""
	}
	var decoded any
	if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
		redacted := redactJSONValue(decoded)
		if encoded, mErr := json.Marshal(redacted); mErr == nil {
			out := string(encoded)
			if len(out) <= maxBytes && !jsonHasSecret(out) {
				return out
			}
		}
	}
	return redactAndCap(raw, maxBytes)
}

// Redacted returns a copy of a with free-text fields redacted so persisted
// actions can never leak secrets over read endpoints.
func (a Action) Redacted() Action {
	switch v := a.Value.(type) {
	case ActionReplyThread:
		v.Message = redactAndCap(v.Message, MaxActionMessageBytes)
		return Action{Value: v}
	case ActionSignalWorkflow:
		v.ValueJSON = redactJSONString(v.ValueJSON, MaxActionMessageBytes)
		v.IdempotencyKey = redactOptAndCap(v.IdempotencyKey, MaxHeadlineBytes)
		return Action{Value: v}
	case ActionWithdrawWorkflow:
		v.Reason = redactOptAndCap(v.Reason, MaxSnippetBytes)
		return Action{Value: v}
	case ActionCancelWorkflow:
		v.Reason = redactOptAndCap(v.Reason, MaxSnippetBytes)
		return Action{Value: v}
	case ActionResumeWorkflow:
		return a
	default:
		return a
	}
}

// Redacted returns a copy of req with its Action free-text fields redacted.
func (req ActionRequest) Redacted() ActionRequest {
	req.Action = req.Action.Redacted()
	return req
}

// Redacted returns a copy of snap with all pending, claimed, and recent result
// free-text fields redacted.
func (snap ActionsSnapshot) Redacted() ActionsSnapshot {
	out := ActionsSnapshot{
		Pending:       make([]ActionRequest, len(snap.Pending)),
		Claimed:       make([]ActionRequest, len(snap.Claimed)),
		RecentResults: make([]ActionResult, len(snap.RecentResults)),
	}
	for i, req := range snap.Pending {
		out.Pending[i] = req.Redacted()
	}
	for i, req := range snap.Claimed {
		out.Claimed[i] = req.Redacted()
	}
	for i, res := range snap.RecentResults {
		res.Sanitize()
		out.RecentResults[i] = res
	}
	return out
}

// RedactText redacts secrets from arbitrary free text while keeping safe surrounding
// prose intact, guaranteeing secret.FirstLine(RedactText(input)) returns (_, false).
func RedactText(input string) string {
	return redactTextDepth(input, 0)
}

func redactTextDepth(input string, depth int) string {
	if input == "" {
		return ""
	}
	bounded := input
	if len(bounded) > MaxReportBytes {
		bounded = TruncateUTF8(bounded, MaxReportBytes)
	}
	if depth <= 2 && strings.Contains(bounded, T3CitationURLPrefix) {
		bounded = redactCitationURLs(bounded, depth)
	}

	var outLines []string
	inPrivateKey := false
	for _, rawLine := range splitLines(bounded) {
		wasInKey := inPrivateKey
		nextInKey, sawPEM := updatePrivateKeyState(rawLine, inPrivateKey)
		inPrivateKey = nextInKey
		if wasInKey {
			continue
		}
		if sawPEM {
			outLines = append(outLines, secret.Hidden)
			continue
		}
		outLines = append(outLines, redactLine(rawLine))
	}

	joined := strings.Join(outLines, "\n")
	if textHasSecretDepth(joined, depth) {
		lines := splitLines(joined)
		for i, l := range lines {
			if lineHasSecret(l) {
				lines[i] = secret.Hidden
			}
		}
		joined = strings.Join(lines, "\n")
		if textHasSecretDepth(joined, depth) {
			return secret.Hidden
		}
	}
	return joined
}

func citationURLHasSecret(rawURL string, depth int) bool {
	if depth > 2 {
		return false
	}
	for _, field := range ExtractT3CitationDecodedFields(rawURL) {
		if field == "" {
			continue
		}
		if textHasSecretDepth(field, depth+1) {
			return true
		}
		redacted := redactTextDepth(field, depth+1)
		if strings.Count(redacted, secret.Hidden) > strings.Count(field, secret.Hidden) {
			return true
		}
	}
	return false
}

func redactCitationURLs(text string, depth int) string {
	spans := FindT3CitationURLSpans(text)
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, sp := range spans {
		if !citationURLHasSecret(text[sp.Start:sp.End], depth) {
			continue
		}
		if !changed {
			b.Grow(len(text))
			changed = true
		}
		b.WriteString(text[last:sp.Start])
		b.WriteString(secret.Hidden)
		last = sp.End
	}
	if !changed {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

func stripCommentAndMDPrefixes(line string) string {
	s := strings.TrimLeft(line, " \t")
	for {
		if rest, ok := strings.CutPrefix(s, ">"); ok {
			s = strings.TrimLeft(rest, " \t")
		} else if strings.HasPrefix(s, "#") && !strings.HasPrefix(s, "#!") {
			s = strings.TrimLeft(strings.TrimLeft(s, "#"), " \t")
		} else if rest, ok := cutAnyPrefix(s, "//", "/*", "* ", "-- ", "- "); ok {
			s = strings.TrimLeft(rest, " \t")
		} else {
			break
		}
	}
	return s
}

func cutAnyPrefix(s string, prefixes ...string) (string, bool) {
	for _, p := range prefixes {
		if rest, ok := strings.CutPrefix(s, p); ok {
			return rest, true
		}
	}
	return s, false
}

func decodedJSONHasSecret(v any) bool {
	switch val := v.(type) {
	case string:
		if val == "" || val == secret.Hidden || isBenignBoardToken(val) {
			return false
		}
		lower := strings.ToLower(val)
		if lower == "webhook" || lower == "webhooks" {
			return false
		}
		return secret.LooksLikeSecret(val) || hasSecretSuffix(val)
	case []any:
		for _, elem := range val {
			if decodedJSONHasSecret(elem) {
				return true
			}
		}
	case map[string]any:
		for k, elem := range val {
			if s, ok := elem.(string); ok {
				if s == "" || s == secret.Hidden {
					continue
				}
				if secret.InEnv(k, s) && (secret.IsName(k) || !isBenignBoardToken(s)) {
					return true
				}
			}
			if decodedJSONHasSecret(elem) {
				return true
			}
		}
	}
	return false
}

func lineHasSecret(line string) bool {
	if _, ok := secret.FirstLine(line); ok {
		return true
	}
	stripped := stripCommentAndMDPrefixes(line)
	if _, ok := secret.FirstLine(stripped); ok {
		return true
	}
	if decoded, ok := decodeUnicodeEscapes(stripped); ok {
		if _, found := secret.FirstLine(decoded); found {
			return true
		}
		trimmed := strings.TrimSpace(decoded)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var obj any
			if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && decodedJSONHasSecret(obj) {
				return true
			}
		}
	}
	return false
}

func textHasSecret(text string) bool {
	return textHasSecretDepth(text, 0)
}

func textHasSecretDepth(text string, depth int) bool {
	if _, ok := secret.FirstLine(text); ok {
		return true
	}
	if depth <= 2 && strings.Contains(text, T3CitationURLPrefix) {
		for _, sp := range FindT3CitationURLSpans(text) {
			if citationURLHasSecret(text[sp.Start:sp.End], depth) {
				return true
			}
		}
	}
	for _, l := range splitLines(text) {
		if lineHasSecret(l) {
			return true
		}
	}
	return false
}

func isCredentialFlagCandidate(trimmed string, lineFlagged bool) bool {
	if strings.HasPrefix(trimmed, "--") && len(trimmed) > 2 {
		flagName := trimmed
		if left, _, ok := strings.Cut(trimmed, "="); ok {
			flagName = left
		}
		return flagName == "--user" || secret.IsName(flagName)
	}
	if strings.HasPrefix(trimmed, "-k") || strings.HasPrefix(trimmed, "-u") {
		return true
	}
	return lineFlagged && strings.HasPrefix(trimmed, "-p")
}

func redactFlagToken(tok, trimmed string, rest []string, lineFlagged bool, tokens *[]string) int {
	if !isCredentialFlagCandidate(trimmed, lineFlagged) {
		return 0
	}
	single := []string{trimmed}
	if secret.InArgs(single) {
		masked := secret.MaskArgs(single)
		if len(masked) > 0 {
			*tokens = append(*tokens, masked[0])
		} else {
			*tokens = append(*tokens, secret.Hidden)
		}
		return 1
	}
	nextIdx := -1
	nextTrimmed := ""
	for j, cand := range rest {
		if cand == "" {
			continue
		}
		nextIdx = j
		nextTrimmed = strings.Trim(cand, "\"'`()[]{}<>,;")
		break
	}
	if nextIdx >= 0 && nextTrimmed != "" {
		pair := []string{trimmed, nextTrimmed}
		if secret.InArgs(pair) {
			masked := secret.MaskArgs(pair)
			*tokens = append(*tokens, tok)
			for range nextIdx {
				*tokens = append(*tokens, "")
			}
			if len(masked) > 1 {
				*tokens = append(*tokens, masked[1])
			} else {
				*tokens = append(*tokens, secret.Hidden)
			}
			return nextIdx + 2
		}
	}
	return 0
}

func updatePrivateKeyState(line string, inPrivateKey bool) (nextInKey, sawPEM bool) {
	const (
		beginMarker = "-----BEGIN "
		endMarker   = "-----END "
		closeMarker = "-----"
	)
	pos := 0
	for pos < len(line) {
		if inPrivateKey {
			endIdx := strings.Index(line[pos:], endMarker)
			if endIdx < 0 {
				return true, sawPEM
			}
			labelStart := pos + endIdx + len(endMarker)
			rest := line[labelStart:]
			closeIdx := strings.Index(rest, closeMarker)
			if closeIdx < 0 {
				pos = labelStart
				continue
			}
			if strings.Contains(rest[:closeIdx], "PRIVATE KEY") {
				inPrivateKey = false
				sawPEM = true
				pos = labelStart + closeIdx + len(closeMarker)
				continue
			}
			if strings.HasPrefix(rest[closeIdx:], endMarker) || strings.HasPrefix(rest[closeIdx:], beginMarker) {
				pos = labelStart + closeIdx
				continue
			}
			pos = labelStart + closeIdx + len(closeMarker)
		} else {
			beginIdx := strings.Index(line[pos:], beginMarker)
			if beginIdx < 0 {
				return false, sawPEM
			}
			labelStart := pos + beginIdx + len(beginMarker)
			rest := line[labelStart:]
			closeIdx := strings.Index(rest, closeMarker)
			if closeIdx < 0 {
				pos = labelStart
				continue
			}
			if strings.Contains(rest[:closeIdx], "PRIVATE KEY") {
				inPrivateKey = true
				sawPEM = true
				pos = labelStart + closeIdx + len(closeMarker)
				continue
			}
			if strings.HasPrefix(rest[closeIdx:], beginMarker) || strings.HasPrefix(rest[closeIdx:], endMarker) {
				pos = labelStart + closeIdx
				continue
			}
			pos = labelStart + closeIdx + len(closeMarker)
		}
	}
	return inPrivateKey, sawPEM
}

func isLowerASCIIHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')
}

func isASCIIHexByte(b byte) bool {
	return isLowerASCIIHex(b) || (b >= 'A' && b <= 'F')
}

func isUUIDToken(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch i {
		case 8, 13, 18, 23:
			if s[i] != '-' {
				return false
			}
		default:
			if !isASCIIHexByte(s[i]) {
				return false
			}
		}
	}
	return true
}

func isValidBoardUUIDNamespace(ns string) bool {
	if len(ns) < 1 || len(ns) > 16 {
		return false
	}
	if ns[0] < 'a' || ns[0] > 'z' {
		return false
	}
	for _, bad := range [...]string{"atg_", "mxtp_", "sk_", "sk-", "ghp_", "xox"} {
		if strings.HasPrefix(ns, bad) {
			return false
		}
	}
	trailingDigits := 0
	for i := range len(ns) {
		b := ns[i]
		if b >= '0' && b <= '9' {
			trailingDigits++
			if trailingDigits > 2 {
				return false
			}
			continue
		}
		if trailingDigits > 0 {
			return false
		}
		if (b >= 'a' && b <= 'z') || b == '_' || b == '-' {
			continue
		}
		return false
	}
	return !secret.IsName(ns) && !secret.LooksLikeSecret(ns)
}

// isStrictBoardUUID reports whether s is an exact 36-char UUID or
// `<ns>:<UUID>` / `<ns>-<UUID>` / `<ns>_<UUID>` where `<ns>` is 1..16 chars
// of strictly lowercase `[a-z]` plus `-`/`_` (with at most 1..2 trailing digits,
// zero internal digits/hex runs), not a credential name, and not secret-prefixed.
func isStrictBoardUUID(s string) bool {
	if isUUIDToken(s) {
		return true
	}
	if len(s) < 38 || len(s) > 16+1+36 {
		return false
	}
	sep := s[len(s)-37]
	if sep != ':' && sep != '-' && sep != '_' {
		return false
	}
	if !isUUIDToken(s[len(s)-36:]) {
		return false
	}
	return isValidBoardUUIDNamespace(s[:len(s)-37])
}

// isStrictGitSHA1 reports whether s is a standalone 40-char lowercase hex git SHA-1.
// Bare 64-char hex is intentionally NOT exempted so 64-char hex paired client tokens stay redacted.
func isStrictGitSHA1(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		if !isLowerASCIIHex(s[i]) {
			return false
		}
	}
	return true
}

// isSafeCommitURL reports whether s is a clean https:// commit/tree/blob URL
// with no @, ?, or #, whose only secret-looking segment is a 40-char lowercase git SHA-1.
func isSafeCommitURL(s string) bool {
	if !strings.HasPrefix(s, "https://") || strings.ContainsAny(s, "@?#") {
		return false
	}
	hostAndPath := s[len("https://"):]
	pathStart := strings.IndexByte(hostAndPath, '/')
	if pathStart <= 0 {
		return false
	}
	pathOffset := len("https://") + pathStart

	for _, marker := range [...]string{"/commit/", "/commits/", "/tree/", "/blob/"} {
		rel := strings.Index(s[pathOffset:], marker)
		if rel < 0 {
			continue
		}
		shaStart := pathOffset + rel + len(marker)
		shaEnd := shaStart + 40
		if shaEnd > len(s) || !isStrictGitSHA1(s[shaStart:shaEnd]) {
			continue
		}
		if marker == "/blob/" {
			if shaEnd >= len(s) || s[shaEnd] != '/' {
				continue
			}
		} else if shaEnd < len(s) && s[shaEnd] != '/' {
			continue
		}
		withoutSHA := s[:shaStart] + "0000000" + s[shaEnd:]
		if !secret.LooksLikeSecret(withoutSHA) && !lineHasSecret(withoutSHA) {
			return true
		}
	}
	return false
}

func isWorktreeSlug(s string) bool {
	if len(s) != 28 || !strings.HasPrefix(s, "t3-") || s[11] != '-' {
		return false
	}
	for i := 3; i < 11; i++ {
		if !isLowerASCIIHex(s[i]) {
			return false
		}
	}
	for i := 12; i < 28; i++ {
		if !isLowerASCIIHex(s[i]) {
			return false
		}
	}
	return true
}

func replaceDigitsWithA(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= '0' && c <= '9' {
			b[i] = 'a'
		}
	}
	return string(b)
}

func isHexOrDigitHeavySegment(seg string) bool {
	if len(seg) < 8 {
		return false
	}
	digits := 0
	allHex := true
	for i := range len(seg) {
		b := seg[i]
		if b >= '0' && b <= '9' {
			digits++
		}
		if !isLowerASCIIHex(b) {
			allHex = false
		}
	}
	if digits >= 4 {
		return true
	}
	return len(seg) >= 10 && allHex && digits >= 1
}

// isBenignKebabOrWorktreeSlug reports whether s is an exact `t3-<8hex>-<16hex>`
// worktree slug or a bounded (<= 80 chars) lowercase `[a-z0-9/-]` kebab slug/branch
// containing `-` whose segments are 1..18 chars, non-secret, not hex/digit-heavy,
// and whose overall digit ratio does not exceed 25%.
func isBenignKebabOrWorktreeSlug(s string) bool {
	if isWorktreeSlug(s) {
		return true
	}
	if len(s) < 3 || len(s) > 80 || !strings.Contains(s, "-") {
		return false
	}
	var segStarts [48]int
	segCount := 0
	segStart := 0
	totalDigits := 0
	totalAlnum := 0
	checkSeg := func(start, end int) bool {
		segLen := end - start
		if segLen == 0 || segLen > 18 {
			return false
		}
		seg := s[start:end]
		if secret.IsName(seg) || isHexOrDigitHeavySegment(seg) {
			return false
		}
		if segCount < len(segStarts) {
			segStarts[segCount] = start
			segCount++
		}
		return true
	}
	for i := range len(s) {
		b := s[i]
		if b == '-' || b == '/' {
			if !checkSeg(segStart, i) {
				return false
			}
			segStart = i + 1
			continue
		}
		if b >= 'a' && b <= 'z' {
			totalAlnum++
			continue
		}
		if b >= '0' && b <= '9' {
			totalAlnum++
			totalDigits++
			continue
		}
		return false
	}
	if !checkSeg(segStart, len(s)) {
		return false
	}
	if totalDigits*4 > totalAlnum {
		return false
	}
	for i := range segCount {
		if secret.LooksLikeSecret(replaceDigitsWithA(s[segStarts[i]:])) {
			return false
		}
	}
	return true
}

func isBenignBoardToken(trimmed string) bool {
	if trimmed == "" || strings.ContainsAny(trimmed, "=?#@;,\"'\\") {
		return false
	}
	return isStrictBoardUUID(trimmed) ||
		isStrictGitSHA1(trimmed) ||
		isSafeCommitURL(trimmed) ||
		isBenignKebabOrWorktreeSlug(trimmed)
}

func isCleanAssignmentName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		b := name[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '_' || b == '.' || b == '-'
		if !ok {
			return false
		}
	}
	return true
}

func hasSecretEnvHint(name string) bool {
	upper := strings.ToUpper(name)
	for _, h := range [...]string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASS", "AUTH"} {
		if strings.Contains(upper, h) {
			return true
		}
	}
	return false
}

func isCleanSecretAssignment(trimmed, name, val string) bool {
	if name == "" || val == "" || val == "=" || strings.HasSuffix(trimmed, "==") {
		return false
	}
	if strings.ContainsAny(trimmed, ";,&") {
		return false
	}
	if !isCleanAssignmentName(name) {
		return false
	}
	if !secret.IsName(name) && !hasSecretEnvHint(name) {
		return false
	}
	return !secret.LooksLikeSecret(name)
}

func parseHex4(s string) (rune, bool) {
	if len(s) != 4 {
		return 0, false
	}
	var v rune
	for i := range 4 {
		b := s[i]
		var nib rune
		switch {
		case b >= '0' && b <= '9':
			nib = rune(b - '0')
		case b >= 'a' && b <= 'f':
			nib = rune(b-'a') + 10
		case b >= 'A' && b <= 'F':
			nib = rune(b-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | nib
	}
	return v, true
}

func decodeUnicodeEscapes(s string) (string, bool) {
	if !strings.Contains(s, `\u`) && !strings.Contains(s, `\/`) {
		return s, false
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); {
		if i+6 <= len(s) && s[i] == '\\' && s[i+1] == 'u' {
			if r, ok := parseHex4(s[i+2 : i+6]); ok {
				b.WriteRune(r)
				i += 6
				changed = true
				continue
			}
		}
		if i+2 <= len(s) && s[i] == '\\' && s[i+1] == '/' {
			b.WriteByte('/')
			i += 2
			changed = true
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), changed
}

func hasSecretSubvalue(s string) bool {
	if !strings.ContainsAny(s, ":=") {
		return false
	}
	for _, sep := range [...]string{":", "="} {
		rest := s
		for {
			_, after, ok := strings.Cut(rest, sep)
			if !ok {
				break
			}
			rest = after
			cand := after
			if cut := strings.IndexAny(cand, ",;&"); cut >= 0 {
				cand = cand[:cut]
			}
			cand = strings.Trim(cand, "\"'`()[]{}<>,;")
			lower := strings.ToLower(cand)
			if cand != "" && lower != "webhook" && lower != "webhooks" &&
				!isBenignBoardToken(cand) && secret.LooksLikeSecret(cand) {
				return true
			}
		}
	}
	return false
}

func hasSecretSuffix(s string) bool {
	if !strings.ContainsAny(s, "-/") {
		return false
	}
	for i := 0; i < len(s)-1; i++ {
		if s[i] == '-' || s[i] == '/' {
			suffix := s[i+1:]
			lower := strings.ToLower(suffix)
			if suffix != "" && lower != "webhook" && lower != "webhooks" &&
				!isBenignBoardToken(suffix) && secret.LooksLikeSecret(suffix) {
				return true
			}
		}
	}
	return false
}

func tokenLooksLikeSecret(tok, trimmed string) bool {
	if trimmed == "" {
		return false
	}
	if secret.LooksLikeSecret(trimmed) || hasSecretSubvalue(trimmed) || hasSecretSuffix(trimmed) {
		return true
	}
	if _, frag, hasFrag := strings.Cut(trimmed, "#"); hasFrag && frag != "" && secret.LooksLikeSecret(frag) {
		return true
	}
	if unescaped, ok := decodeUnicodeEscapes(tok); ok {
		unescTrimmed := strings.Trim(unescaped, "\"'`()[]{}<>,;")
		if secret.LooksLikeSecret(unescaped) ||
			(unescTrimmed != "" && (secret.LooksLikeSecret(unescTrimmed) || hasSecretSubvalue(unescTrimmed) || hasSecretSuffix(unescTrimmed))) ||
			lineHasSecret(unescaped) {
			return true
		}
	}
	return false
}

func hasClosingQuote(s string, q byte) bool {
	escaped := false
	for i := range len(s) {
		if escaped {
			escaped = false
			continue
		}
		if q == '"' && s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == q {
			return true
		}
	}
	return false
}

func unclosedQuote(s string) byte {
	if len(s) == 0 || (s[0] != '"' && s[0] != '\'') {
		return 0
	}
	q := s[0]
	if hasClosingQuote(s[1:], q) {
		return 0
	}
	return q
}

func secretAssignmentOpenQuote(tok string) byte {
	if rawName, rawVal, hasEq := strings.Cut(tok, "="); hasEq {
		name := strings.Trim(rawName, "\"'`()[]{}<>,;")
		if q := unclosedQuote(rawVal); q != 0 && isCleanAssignmentName(name) && (secret.IsName(name) || hasSecretEnvHint(name)) {
			return q
		}
	}
	if idx := strings.LastIndexByte(tok, ':'); idx >= 0 {
		rawName := tok[:idx]
		if comma := strings.LastIndexByte(rawName, ','); comma >= 0 {
			rawName = rawName[comma+1:]
		}
		name := strings.Trim(rawName, "\"'`()[]{}<>,;")
		rawVal := tok[idx+1:]
		if q := unclosedQuote(rawVal); q != 0 && isCleanAssignmentName(name) && (secret.IsName(name) || hasSecretEnvHint(name)) {
			return q
		}
	}
	return 0
}

func redactLine(rawLine string) string {
	line := strings.ReplaceAll(rawLine, "\t", " ")
	lineFlagged := lineHasSecret(line)

	rawTokens := strings.Split(line, " ")
	tokens := make([]string, 0, len(rawTokens))
	afterScheme := false
	afterAuthHeader := false
	var openSecretQuote byte
	for i := 0; i < len(rawTokens); {
		tok := rawTokens[i]
		if openSecretQuote != 0 {
			if hasClosingQuote(tok, openSecretQuote) {
				openSecretQuote = 0
			}
			afterScheme = false
			afterAuthHeader = false
			i++
			continue
		}

		trimmed := strings.Trim(tok, "\"'`()[]{}<>,;")
		lower := strings.ToLower(trimmed)
		decodedTok, _ := decodeUnicodeEscapes(tok)
		schemeWord := strings.ToLower(strings.Trim(decodedTok, ":\"'`()[]{}<>,;"))

		if afterScheme {
			if trimmed == "" {
				tokens = append(tokens, tok)
				i++
				continue
			}
			if afterAuthHeader && (schemeWord == "bearer" || schemeWord == "basic" || schemeWord == "token") {
				tokens = append(tokens, tok)
				afterAuthHeader = false
				i++
				continue
			}
			tokens = append(tokens, secret.Hidden)
			if q := unclosedQuote(tok); q != 0 {
				openSecretQuote = q
			}
			afterScheme = false
			afterAuthHeader = false
			i++
			continue
		}

		if consumed := redactFlagToken(tok, trimmed, rawTokens[i+1:], lineFlagged, &tokens); consumed > 0 {
			if consumed >= 2 {
				if q := unclosedQuote(rawTokens[i+consumed-1]); q != 0 {
					openSecretQuote = q
				}
			}
			afterScheme = false
			afterAuthHeader = false
			i += consumed
			continue
		}

		_, trimmedSecretLine := secret.FirstLine(trimmed)
		benign := !trimmedSecretLine && isBenignBoardToken(trimmed)
		isSecretTok := !benign && (trimmedSecretLine || (lower != "webhook" && lower != "webhooks" && tokenLooksLikeSecret(tok, trimmed)))
		isSecretURL := !benign && strings.Contains(trimmed, "://") &&
			(strings.Contains(lower, "webhook") || strings.Contains(lower, "://hooks.") || trimmedSecretLine || tokenLooksLikeSecret(tok, trimmed))
		openQ := secretAssignmentOpenQuote(tok)

		var replaced string
		if isSecretURL {
			replaced = secret.Hidden
		} else if name, val, hasEq := strings.Cut(trimmed, "="); hasEq &&
			isCleanSecretAssignment(trimmed, name, val) &&
			(isSecretTok || openQ != 0) {
			replaced = name + "=" + secret.Hidden
		} else if (trimmed != "" && isSecretTok) || openQ != 0 {
			replaced = secret.Hidden
		} else {
			replaced = tok
		}
		if openQ != 0 {
			openSecretQuote = openQ
		}

		schemeSuffix := schemeWord
		if idx := strings.LastIndexAny(schemeWord, ":="); idx >= 0 {
			if after := strings.Trim(schemeWord[idx+1:], ":\"'`()[]{}<>,;"); after != "" {
				schemeSuffix = after
			}
		}
		afterAuthHeader = schemeWord == "authorization"
		afterDecodedSecretKey := decodedTok != tok && strings.HasSuffix(decodedTok, ":") && secret.IsName(schemeWord)
		afterScheme = afterAuthHeader ||
			afterDecodedSecretKey ||
			schemeSuffix == "bearer" ||
			schemeSuffix == "basic" ||
			(lineFlagged && schemeSuffix == "token")
		tokens = append(tokens, replaced)
		i++
	}
	line = strings.Join(tokens, " ")
	if lineHasSecret(line) {
		return redactLineFallback(line)
	}
	return line
}

func redactLineFallback(line string) string {
	if left, _, ok := strings.Cut(line, ":"); ok && !lineHasSecret(left) && strings.TrimSpace(left) != "" && !strings.Contains(left, "/") {
		cand := left + ": " + secret.Hidden
		if !lineHasSecret(cand) {
			return cand
		}
	}
	if left, _, ok := strings.Cut(line, "="); ok && !lineHasSecret(left) && strings.TrimSpace(left) != "" {
		cand := left + "= " + secret.Hidden
		if !lineHasSecret(cand) {
			return cand
		}
	}
	return secret.Hidden
}

func redactAndCap(s string, maxBytes int) string {
	if s == "" {
		return ""
	}
	out := TruncateUTF8(RedactText(s), maxBytes)
	if textHasSecret(out) {
		return TruncateUTF8(secret.Hidden, maxBytes)
	}
	return out
}

func redactOptAndCap(opt *string, maxBytes int) *string {
	if opt == nil {
		return nil
	}
	v := redactAndCap(*opt, maxBytes)
	return &v
}

func sanitizeURL(url string) string {
	if url == "" {
		return ""
	}
	redacted := RedactText(url)
	if redacted != url || !IsSafeHTTPURL(redacted) {
		return ""
	}
	return url
}

func sanitizeOptURL(opt *string) *string {
	if opt == nil {
		return nil
	}
	clean := sanitizeURL(*opt)
	if clean == "" {
		return nil
	}
	return &clean
}

func sanitizeChoices(choices []string) []string {
	if len(choices) > MaxChoices {
		choices = choices[:MaxChoices]
	}
	kept := choices[:0]
	for _, c := range choices {
		c = redactAndCap(c, MaxChoiceBytes)
		if strings.TrimSpace(c) != "" {
			kept = append(kept, c)
		}
	}
	return kept
}

func sanitizePreviews(previews []PreviewRef) []PreviewRef {
	kept := previews[:0]
	for _, p := range previews {
		if !IsValidAttachmentID(p.AttachmentID) {
			continue
		}
		if len(kept) >= MaxPreviewsPerItem {
			break
		}
		p.Title = redactAndCap(p.Title, MaxHeadlineBytes)
		p.MIMEType = redactOptAndCap(p.MIMEType, MaxHeadlineBytes)
		if p.SHA256 != nil {
			trimmed := strings.TrimSpace(*p.SHA256)
			if IsValidSHA256Hex(trimmed) {
				lower := strings.ToLower(trimmed)
				p.SHA256 = &lower
			} else {
				p.SHA256 = nil
			}
		}
		kept = append(kept, p)
	}
	return kept
}

func isSafeBoardIdentifier(id string) bool {
	if !IsValidT3ID(id) || lineHasSecret(id) {
		return false
	}
	return isStrictBoardUUID(id) || isBenignKebabOrWorktreeSlug(id) || !tokenLooksLikeSecret(id, id)
}

func sanitizeIdentifier(id string, maxBytes int) string {
	if id == "" {
		return ""
	}
	if isSafeBoardIdentifier(id) {
		return TruncateUTF8(id, maxBytes)
	}
	return redactAndCap(id, maxBytes)
}

func sanitizeIdentifierFlag(id string, maxBytes int) (string, bool) {
	if id == "" {
		return "", false
	}
	if isSafeBoardIdentifier(id) {
		return TruncateUTF8(id, maxBytes), false
	}
	return redactAndCapFlag(id, maxBytes)
}

func sanitizeProject(p *Project) {
	p.ProjectID = sanitizeIdentifier(p.ProjectID, MaxHeadlineBytes)
	p.Title = redactAndCap(p.Title, MaxHeadlineBytes)
	p.RepoName = redactAndCap(p.RepoName, MaxHeadlineBytes)
}

func sanitizePR(pr *PR) {
	pr.Repository = redactAndCap(pr.Repository, MaxHeadlineBytes)
	pr.URL = sanitizeURL(pr.URL)
	pr.Title = redactAndCap(pr.Title, MaxHeadlineBytes)
	pr.ReviewDecision = redactOptAndCap(pr.ReviewDecision, MaxHeadlineBytes)
	pr.HeadBranch = redactOptAndCap(pr.HeadBranch, MaxHeadlineBytes)
}

func sanitizeBlocker(b *Blocker) {
	if b.RequestID != nil && !IsValidT3ID(*b.RequestID) {
		b.RequestID = nil
	}
	if b.WorkflowRunID != nil && !IsValidT3ID(*b.WorkflowRunID) {
		b.WorkflowRunID = nil
	}
	if b.WorkflowWaitName != nil && !IsValidT3ID(*b.WorkflowWaitName) {
		b.WorkflowWaitName = nil
	}
	b.Headline = redactAndCap(b.Headline, MaxHeadlineBytes)
	b.Detail = redactOptAndCap(b.Detail, MaxSnippetBytes)
	b.Choices = sanitizeChoices(b.Choices)
}

func sanitizeThread(t *Thread) {
	t.ProjectID = sanitizeIdentifier(t.ProjectID, MaxHeadlineBytes)
	t.Title = redactAndCap(t.Title, MaxHeadlineBytes)
	if t.ParentThreadID != nil && !IsValidT3ID(*t.ParentThreadID) {
		t.ParentThreadID = nil
	}
	if t.RootThreadID != nil && !IsValidT3ID(*t.RootThreadID) {
		t.RootThreadID = nil
	}
	if t.Relationship != nil && *t.Relationship != "subagent" && *t.Relationship != "fork" {
		t.Relationship = nil
	}
	t.Branch = redactOptAndCap(t.Branch, MaxHeadlineBytes)
	t.UpdatedAt = redactAndCap(t.UpdatedAt, MaxHeadlineBytes)
	t.SnoozedUntil = redactOptAndCap(t.SnoozedUntil, MaxHeadlineBytes)
	if len(t.PullRequests) > MaxPRsPerThread {
		t.PullRequests = t.PullRequests[:MaxPRsPerThread]
	}
	for i := range t.PullRequests {
		sanitizePR(&t.PullRequests[i])
	}
	if len(t.Blockers) > MaxBlockersPerThread {
		t.Blockers = t.Blockers[:MaxBlockersPerThread]
	}
	for i := range t.Blockers {
		sanitizeBlocker(&t.Blockers[i])
	}
	t.Previews = sanitizePreviews(t.Previews)
	sanitizeContextRef(t.ContextRef)
	t.LastAssistantSnippet = redactOptAndCap(t.LastAssistantSnippet, MaxSnippetBytes)
}

func sanitizeContextRef(ref *ThreadContextRef) {
	if ref == nil {
		return
	}
	trimmed := strings.TrimSpace(ref.SHA256)
	if IsValidSHA256Hex(trimmed) {
		ref.SHA256 = strings.ToLower(trimmed)
	}
}

func sanitizeNeed(n *NeedItem, reportMachineID string) {
	n.ID = sanitizeIdentifier(n.ID, MaxHeadlineBytes)
	n.MachineID = reportMachineID
	n.MachineName = redactAndCap(n.MachineName, MaxHeadlineBytes)
	n.ProjectTitle = redactAndCap(n.ProjectTitle, MaxHeadlineBytes)
	if n.EnvironmentID != nil && !IsValidT3ID(*n.EnvironmentID) {
		n.EnvironmentID = nil
	}
	n.Headline = redactAndCap(n.Headline, MaxHeadlineBytes)
	n.ContextSnippet = redactAndCap(n.ContextSnippet, MaxSnippetBytes)
	n.Choices = sanitizeChoices(n.Choices)
	if n.CanReplyViaCLI && !IsValidT3ID(n.ThreadID) {
		n.CanReplyViaCLI = false
	}
	if n.WorkflowRunID != nil && !IsValidT3ID(*n.WorkflowRunID) {
		n.WorkflowRunID = nil
	}
	if n.WorkflowWaitName != nil && !IsValidT3ID(*n.WorkflowWaitName) {
		n.WorkflowWaitName = nil
	}
	n.Previews = sanitizePreviews(n.Previews)
	sanitizeContextRef(n.ContextRef)
	n.WorkstreamName = redactOptAndCap(n.WorkstreamName, MaxHeadlineBytes)
	n.UpdatedAt = redactAndCap(n.UpdatedAt, MaxHeadlineBytes)
}

func sanitizeWorkstream(ws *Workstream) {
	ws.ID = sanitizeIdentifier(ws.ID, MaxHeadlineBytes)
	ws.ProjectID = sanitizeIdentifier(ws.ProjectID, MaxHeadlineBytes)
	ws.WorkstreamName = redactOptAndCap(ws.WorkstreamName, MaxHeadlineBytes)
	ws.Title = redactAndCap(ws.Title, MaxHeadlineBytes)
	ws.OwnedPaths = redactOptAndCap(ws.OwnedPaths, MaxHeadlineBytes)
	ws.Branch = redactOptAndCap(ws.Branch, MaxHeadlineBytes)
	ws.ThreadRef = redactOptAndCap(ws.ThreadRef, MaxHeadlineBytes)
	ws.PRURL = sanitizeOptURL(ws.PRURL)
	ws.Verification = redactOptAndCap(ws.Verification, MaxHeadlineBytes)
	ws.ReviewStatus = redactOptAndCap(ws.ReviewStatus, MaxHeadlineBytes)
	ws.Notes = redactOptAndCap(ws.Notes, MaxSnippetBytes)
}

func sanitizeDoneItem(d *DoneItem) {
	d.ID = sanitizeIdentifier(d.ID, MaxHeadlineBytes)
	d.ProjectID = sanitizeIdentifier(d.ProjectID, MaxHeadlineBytes)
	d.WorkstreamName = redactOptAndCap(d.WorkstreamName, MaxHeadlineBytes)
	d.Title = redactAndCap(d.Title, MaxHeadlineBytes)
	d.PROrCommit = redactOptAndCap(d.PROrCommit, MaxHeadlineBytes)
	d.PRURL = sanitizeOptURL(d.PRURL)
	d.Notes = redactOptAndCap(d.Notes, MaxSnippetBytes)
	d.CompletedAt = redactOptAndCap(d.CompletedAt, MaxHeadlineBytes)
}

// Sanitize redacts secrets from every free-text field and enforces strict list
// cardinality and UTF-8 byte bounds across the entire report.
func (r *MachineReport) Sanitize() {
	r.MachineName = redactAndCap(r.MachineName, MaxHeadlineBytes)
	if len(r.Projects) > MaxProjects {
		r.Projects = r.Projects[:MaxProjects]
	}
	for i := range r.Projects {
		sanitizeProject(&r.Projects[i])
	}
	if len(r.Threads) > MaxThreads {
		r.Threads = r.Threads[:MaxThreads]
	}
	for i := range r.Threads {
		sanitizeThread(&r.Threads[i])
	}
	if len(r.WaitingOnYou) > MaxNeeds {
		r.WaitingOnYou = r.WaitingOnYou[:MaxNeeds]
	}
	for i := range r.WaitingOnYou {
		sanitizeNeed(&r.WaitingOnYou[i], r.MachineID)
	}
	if len(r.Workstreams) > MaxWorkstreams {
		r.Workstreams = r.Workstreams[:MaxWorkstreams]
	}
	for i := range r.Workstreams {
		sanitizeWorkstream(&r.Workstreams[i])
	}
	if len(r.RecentDone) > MaxRecentDone {
		r.RecentDone = r.RecentDone[:MaxRecentDone]
	}
	for i := range r.RecentDone {
		sanitizeDoneItem(&r.RecentDone[i])
	}
	sanitizeCoordExtras(&r.WorkstreamSummaries, &r.ActiveLocks, &r.AgentNotes)
}

// Sanitize redacts secrets from Message and caps it at MaxActionMessageBytes.
func (r *ActionResult) Sanitize() {
	r.Message = redactAndCap(r.Message, MaxActionMessageBytes)
}

// Sanitize redacts secrets from every message's Text, enforces strict role allowlist
// and per-message byte caps, and drops oldest turns first so the canonical marshaled
// JSON fits within MaxThreadContextBytes while preserving the newest reply.
func (c *ThreadContext) Sanitize() {
	if c == nil {
		return
	}
	kept := make([]ThreadContextMessage, 0, len(c.Messages))
	for _, m := range c.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		text := strings.ReplaceAll(m.Text, "\x00", "")
		text = redactAndCap(text, MaxContextMessageBodyBytes)
		if strings.TrimSpace(text) == "" {
			continue
		}
		kept = append(kept, ThreadContextMessage{
			ID:        strings.TrimSpace(m.ID),
			Role:      role,
			Text:      text,
			CreatedAt: redactAndCap(m.CreatedAt, MaxHeadlineBytes),
		})
	}
	if len(kept) > MaxContextMessages {
		kept = kept[len(kept)-MaxContextMessages:]
		c.Truncated = true
	}
	if c.TotalTurns < len(kept) {
		c.TotalTurns = len(kept)
	}
	if c.TotalTurns > len(kept) {
		c.Truncated = true
	}
	c.Messages = kept

	for len(c.Messages) > 0 {
		raw, err := json.Marshal(c)
		if err == nil && len(raw) <= MaxThreadContextBytes {
			return
		}
		if len(c.Messages) > 1 {
			c.Messages = c.Messages[1:]
			c.Truncated = true
			continue
		}
		// Single newest message still exceeds MaxThreadContextBytes (e.g. heavy JSON escaping):
		// scale its Text proportionally so heavily escaped payloads retain most of the budget
		// instead of collapsing to 1 byte.
		c.Truncated = true
		curLen := len(c.Messages[0].Text)
		if len(raw) <= MaxThreadContextBytes || curLen <= 1 {
			break
		}
		budget := max(MaxThreadContextBytes-256, 1)
		target := int((int64(curLen) * int64(budget)) / int64(len(raw)))
		if target >= curLen {
			target = curLen - 1
		}
		if target < 1 {
			target = 1
		}
		trimmed := TruncateUTF8(c.Messages[0].Text, target)
		if textHasSecret(trimmed) {
			trimmed = secret.Hidden
		}
		if strings.TrimSpace(trimmed) == "" {
			c.Messages = nil
			return
		}
		c.Messages[0].Text = trimmed
	}
}
