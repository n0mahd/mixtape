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
	if input == "" {
		return ""
	}
	bounded := input
	if len(bounded) > MaxReportBytes {
		bounded = TruncateUTF8(bounded, MaxReportBytes)
	}

	var outLines []string
	inPrivateKey := false
	for _, rawLine := range splitLines(bounded) {
		if inPrivateKey {
			if endIdx := strings.Index(rawLine, "-----END "); endIdx >= 0 && strings.Contains(rawLine[endIdx:], "PRIVATE KEY") {
				inPrivateKey = false
				afterEnd := rawLine[endIdx+len("-----END "):]
				if beginIdx := strings.Index(afterEnd, "-----BEGIN "); beginIdx >= 0 && strings.Contains(afterEnd[beginIdx:], "PRIVATE KEY") {
					inPrivateKey = true
				}
			}
			continue
		}
		if beginIdx := strings.Index(rawLine, "-----BEGIN "); beginIdx >= 0 && strings.Contains(rawLine[beginIdx:], "PRIVATE KEY") {
			endIdx := strings.Index(rawLine[beginIdx:], "-----END ")
			if endIdx < 0 || !strings.Contains(rawLine[beginIdx+endIdx:], "PRIVATE KEY") {
				inPrivateKey = true
			}
			outLines = append(outLines, secret.Hidden)
			continue
		}
		outLines = append(outLines, redactLine(rawLine))
	}

	joined := strings.Join(outLines, "\n")
	if textHasSecret(joined) {
		lines := splitLines(joined)
		for i, l := range lines {
			if lineHasSecret(l) {
				lines[i] = secret.Hidden
			}
		}
		joined = strings.Join(lines, "\n")
		if textHasSecret(joined) {
			return secret.Hidden
		}
	}
	return joined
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

func lineHasSecret(line string) bool {
	if _, ok := secret.FirstLine(line); ok {
		return true
	}
	_, ok := secret.FirstLine(stripCommentAndMDPrefixes(line))
	return ok
}

func textHasSecret(text string) bool {
	if _, ok := secret.FirstLine(text); ok {
		return true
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

func redactFlagToken(tok, trimmed string, nextRaw string, hasNext, lineFlagged bool, tokens *[]string) int {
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
	if hasNext {
		nextTrimmed := strings.Trim(nextRaw, "\"'`()[]{}<>,;")
		if nextTrimmed != "" {
			pair := []string{trimmed, nextTrimmed}
			if secret.InArgs(pair) {
				masked := secret.MaskArgs(pair)
				*tokens = append(*tokens, tok)
				if len(masked) > 1 {
					*tokens = append(*tokens, masked[1])
				} else {
					*tokens = append(*tokens, secret.Hidden)
				}
				return 2
			}
		}
	}
	return 0
}

func redactLine(rawLine string) string {
	normalized := strings.ReplaceAll(rawLine, "\t", " ")
	line := secret.MaskSecrets(normalized)
	lineFlagged := lineHasSecret(line)

	rawTokens := strings.Split(line, " ")
	tokens := make([]string, 0, len(rawTokens))
	afterScheme := false
	for i := 0; i < len(rawTokens); {
		tok := rawTokens[i]
		trimmed := strings.Trim(tok, "\"'`()[]{}<>,;")
		lower := strings.ToLower(trimmed)

		if afterScheme && trimmed != "" {
			tokens = append(tokens, secret.Hidden)
			afterScheme = false
			i++
			continue
		}

		nextRaw := ""
		hasNext := i+1 < len(rawTokens)
		if hasNext {
			nextRaw = rawTokens[i+1]
		}
		if consumed := redactFlagToken(tok, trimmed, nextRaw, hasNext, lineFlagged, &tokens); consumed > 0 {
			afterScheme = false
			i += consumed
			continue
		}

		isSecretURL := strings.Contains(trimmed, "://") &&
			(strings.Contains(lower, "webhook") || strings.Contains(lower, "://hooks.") || secret.LooksLikeSecret(trimmed))
		_, trimmedSecretLine := secret.FirstLine(trimmed)

		var replaced string
		if isSecretURL {
			replaced = secret.Hidden
		} else if name, val, hasEq := strings.Cut(trimmed, "="); hasEq && name != "" && val != "" &&
			(secret.LooksLikeSecret(trimmed) || trimmedSecretLine) {
			replaced = name + "=" + secret.Hidden
		} else if trimmed != "" && (trimmedSecretLine || (!strings.Contains(lower, "webhook") && secret.LooksLikeSecret(trimmed))) {
			replaced = secret.Hidden
		} else {
			replaced = tok
		}

		schemeWord := strings.ToLower(strings.TrimRight(trimmed, ":"))
		afterScheme = lineFlagged && (schemeWord == "bearer" || schemeWord == "basic" || schemeWord == "token")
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

func sanitizeProject(p *Project) {
	p.ProjectID = redactAndCap(p.ProjectID, MaxHeadlineBytes)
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
	t.ProjectID = redactAndCap(t.ProjectID, MaxHeadlineBytes)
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
	n.ID = redactAndCap(n.ID, MaxHeadlineBytes)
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
	ws.ID = redactAndCap(ws.ID, MaxHeadlineBytes)
	ws.ProjectID = redactAndCap(ws.ProjectID, MaxHeadlineBytes)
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
	d.ID = redactAndCap(d.ID, MaxHeadlineBytes)
	d.ProjectID = redactAndCap(d.ProjectID, MaxHeadlineBytes)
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
