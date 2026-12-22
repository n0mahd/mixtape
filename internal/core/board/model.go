// Package board holds Mixtape Live Work Board's pure bounded domain model,
// zero-regex .t3-project/board.md parser, assistant-question classifier,
// secret redaction, wire DTOs, and hexagonal Store port.
package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Schema and cardinality bounds for Live Work Board payloads.
const (
	SchemaVersion               uint32 = 1
	MaxProjects                        = 64
	MaxThreads                         = 256
	MaxNeeds                           = 128
	MaxWorkstreams                     = 256
	MaxRecentDone                      = 64
	MaxPreviewsPerItem                 = 8
	MaxChoices                         = 8
	MaxPRsPerThread                    = 16
	MaxBlockersPerThread               = 16
	MaxHeadlineBytes                   = 240
	MaxChoiceBytes                     = 160
	MaxSnippetBytes                    = 800
	MaxActionMessageBytes              = 16 * 1024
	MaxThreadContextBytes              = 128 * 1024
	MaxContextMessages                 = 8
	MaxContextMessageBodyBytes         = 48 * 1024
	MaxReportBytes                     = 512 * 1024
	MaxT3IDBytes                       = 160
	MaxAttachmentIDBytes               = 128
	MaxURLBytes                        = 512
	MaxPendingActionsPerMachine        = 64
	MaxClaimedActionsPerMachine        = 64
	MaxRecentResults                   = 128
	MaxJSONDepth                       = 64
)

// ValidationErrorKind categorizes board report and action validation failures.
type ValidationErrorKind uint8

const (
	// ErrUnsupportedSchemaVersion indicates an unknown schema_version.
	ErrUnsupportedSchemaVersion ValidationErrorKind = iota + 1
	// ErrInvalidID indicates an invalid identifier field.
	ErrInvalidID
	// ErrInvalidRelationship indicates a thread relationship other than "subagent" or "fork".
	ErrInvalidRelationship
	// ErrEmptyField indicates a required text field was empty or whitespace-only.
	ErrEmptyField
	// ErrOversized indicates a field or aggregate payload exceeded its maximum bound.
	ErrOversized
	// ErrInvalidExpiry indicates expires_at <= created_at.
	ErrInvalidExpiry
	// ErrInvalidURL indicates a non-HTTP(S) or unsafe URL.
	ErrInvalidURL
	// ErrInvalidJSON indicates malformed or over-nested RFC 8259 JSON.
	ErrInvalidJSON
	// ErrInvalidText indicates disallowed control characters (such as NUL).
	ErrInvalidText
)

// ValidationError explains why a board report, preview reference, or action failed validation.
type ValidationError struct {
	Kind    ValidationErrorKind
	Field   string
	Version uint32
	Value   string
	Len     int
	Max     int
}

func (e ValidationError) Error() string {
	switch e.Kind {
	case ErrUnsupportedSchemaVersion:
		return fmt.Sprintf("unsupported board schema version: %d (expected %d)", e.Version, SchemaVersion)
	case ErrInvalidID:
		return fmt.Sprintf("invalid identifier in field `%s`", e.Field)
	case ErrInvalidRelationship:
		return fmt.Sprintf("invalid thread relationship `%s` (expected `subagent` or `fork`)", e.Value)
	case ErrEmptyField:
		return fmt.Sprintf("required field `%s` must not be empty", e.Field)
	case ErrOversized:
		return fmt.Sprintf("field `%s` length %d exceeds maximum %d", e.Field, e.Len, e.Max)
	case ErrInvalidExpiry:
		return "action `expires_at` must be strictly greater than `created_at`"
	case ErrInvalidURL:
		return fmt.Sprintf("invalid URL in field `%s` (only http:// and https:// URLs are allowed)", e.Field)
	case ErrInvalidJSON:
		return "field `value_json` is not valid RFC 8259 JSON"
	case ErrInvalidText:
		return fmt.Sprintf("field `%s` contains disallowed control characters", e.Field)
	}
	return "board validation error"
}

// IsValidT3ID validates a strict ASCII allowlist identifier for T3 IDs
// (1..=160 bytes of [A-Za-z0-9._:-], rejecting leading '-', leading '.', and '..').
func IsValidT3ID(id string) bool {
	if id == "" || len(id) > MaxT3IDBytes ||
		strings.HasPrefix(id, "-") || strings.HasPrefix(id, ".") ||
		strings.Contains(id, "..") {
		return false
	}
	for i := range len(id) {
		b := id[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_' || b == '.' || b == ':'
		if !ok {
			return false
		}
	}
	return true
}

// IsValidAttachmentID validates a preview attachment stem (1..=128 bytes of [A-Za-z0-9_-],
// rejecting leading '-').
func IsValidAttachmentID(id string) bool {
	if id == "" || len(id) > MaxAttachmentIDBytes || strings.HasPrefix(id, "-") {
		return false
	}
	for i := range len(id) {
		b := id[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_'
		if !ok {
			return false
		}
	}
	return true
}

// ParsePreviewFilename strictly parses "<attachment_id>.<ext>" into (stem, ext)
// with the closed extension allowlist (html, png, jpg, jpeg, webp).
func ParsePreviewFilename(file string) (stem, ext string, ok bool) {
	idx := strings.LastIndexByte(file, '.')
	if idx < 0 {
		return "", "", false
	}
	stem = file[:idx]
	ext = file[idx+1:]
	if !IsValidAttachmentID(stem) {
		return "", "", false
	}
	switch ext {
	case "html", "png", "jpg", "jpeg", "webp":
		return stem, ext, true
	default:
		return "", "", false
	}
}

// ValidateReport validates a MachineReport envelope, fields, bounds, and byte budget.
func ValidateReport(report *MachineReport) error {
	if report == nil {
		return ValidationError{Kind: ErrEmptyField, Field: "report"}
	}
	return report.Validate()
}

// IsValidSHA256Hex returns true when s is an exact 64-character ASCII hex digest.
func IsValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		ok := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
		if !ok {
			return false
		}
	}
	return true
}

// IsValidJSON validates input against RFC 8259 with a strict nesting-depth cap (MaxJSONDepth).
func IsValidJSON(input string) bool {
	v := jsonValidator{s: input}
	if !v.parseValue(0) {
		return false
	}
	v.skipWS()
	return v.pos == len(v.s)
}

type jsonValidator struct {
	s   string
	pos int
}

func (v *jsonValidator) peek() (byte, bool) {
	if v.pos >= len(v.s) {
		return 0, false
	}
	return v.s[v.pos], true
}

func (v *jsonValidator) skipWS() {
	for v.pos < len(v.s) {
		switch v.s[v.pos] {
		case ' ', '\t', '\n', '\r':
			v.pos++
		default:
			return
		}
	}
}

func (v *jsonValidator) parseValue(depth int) bool {
	v.skipWS()
	b, ok := v.peek()
	if !ok {
		return false
	}
	switch {
	case b == '{':
		return v.parseObject(depth)
	case b == '[':
		return v.parseArray(depth)
	case b == '"':
		return v.parseString()
	case b == 't':
		return v.expect("true")
	case b == 'f':
		return v.expect("false")
	case b == 'n':
		return v.expect("null")
	case b == '-' || (b >= '0' && b <= '9'):
		return v.parseNumber()
	default:
		return false
	}
}

func (v *jsonValidator) expect(lit string) bool {
	if !strings.HasPrefix(v.s[v.pos:], lit) {
		return false
	}
	v.pos += len(lit)
	return true
}

func (v *jsonValidator) parseObject(depth int) bool {
	if depth >= MaxJSONDepth {
		return false
	}
	v.pos++
	v.skipWS()
	if b, ok := v.peek(); ok && b == '}' {
		v.pos++
		return true
	}
	for {
		v.skipWS()
		if !v.parseString() {
			return false
		}
		v.skipWS()
		if b, ok := v.peek(); !ok || b != ':' {
			return false
		}
		v.pos++
		if !v.parseValue(depth + 1) {
			return false
		}
		v.skipWS()
		b, ok := v.peek()
		if !ok {
			return false
		}
		switch b {
		case ',':
			v.pos++
		case '}':
			v.pos++
			return true
		default:
			return false
		}
	}
}

func (v *jsonValidator) parseArray(depth int) bool {
	if depth >= MaxJSONDepth {
		return false
	}
	v.pos++
	v.skipWS()
	if b, ok := v.peek(); ok && b == ']' {
		v.pos++
		return true
	}
	for {
		if !v.parseValue(depth + 1) {
			return false
		}
		v.skipWS()
		b, ok := v.peek()
		if !ok {
			return false
		}
		switch b {
		case ',':
			v.pos++
		case ']':
			v.pos++
			return true
		default:
			return false
		}
	}
}

func (v *jsonValidator) parseString() bool {
	if b, ok := v.peek(); !ok || b != '"' {
		return false
	}
	v.pos++
	for {
		b, ok := v.peek()
		if !ok {
			return false
		}
		switch {
		case b == '"':
			v.pos++
			return true
		case b == '\\':
			v.pos++
			esc, okEsc := v.peek()
			if !okEsc {
				return false
			}
			v.pos++
			switch esc {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				if v.pos+4 > len(v.s) {
					return false
				}
				for i := range 4 {
					h := v.s[v.pos+i]
					isHex := (h >= '0' && h <= '9') || (h >= 'a' && h <= 'f') || (h >= 'A' && h <= 'F')
					if !isHex {
						return false
					}
				}
				v.pos += 4
			default:
				return false
			}
		case b <= 0x1F:
			return false
		default:
			v.pos++
		}
	}
}

func (v *jsonValidator) parseNumber() bool {
	if b, ok := v.peek(); ok && b == '-' {
		v.pos++
	}
	b, ok := v.peek()
	if !ok {
		return false
	}
	switch {
	case b == '0':
		v.pos++
	case b >= '1' && b <= '9':
		v.pos++
		for {
			d, okD := v.peek()
			if !okD || d < '0' || d > '9' {
				break
			}
			v.pos++
		}
	default:
		return false
	}
	if b, ok = v.peek(); ok && b == '.' {
		v.pos++
		d, okD := v.peek()
		if !okD || d < '0' || d > '9' {
			return false
		}
		for {
			d, okD = v.peek()
			if !okD || d < '0' || d > '9' {
				break
			}
			v.pos++
		}
	}
	if b, ok = v.peek(); ok && (b == 'e' || b == 'E') {
		v.pos++
		if s, okS := v.peek(); okS && (s == '+' || s == '-') {
			v.pos++
		}
		d, okD := v.peek()
		if !okD || d < '0' || d > '9' {
			return false
		}
		for {
			d, okD = v.peek()
			if !okD || d < '0' || d > '9' {
				break
			}
			v.pos++
		}
	}
	return true
}

// IsValidMachineID validates machine identifiers stored in reports and action requests.
func IsValidMachineID(id string) bool {
	return len(id) <= 128 && IsValidT3ID(id)
}

// SanitizeMachineSlug normalizes an arbitrary machine label into a safe lowercase
// machine_id slug, falling back to "machine".
func SanitizeMachineSlug(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.TrimSpace(raw) {
		if b.Len() >= 64 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			b.WriteRune(r)
			prevDash = false
		} else if (r == '-' || r == '.' || unicode.IsSpace(r)) && b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.TrimRight(b.String(), "-")
	if slug == "" || !IsValidMachineID(slug) {
		return "machine"
	}
	return slug
}

// IsSafeHTTPURL returns true when url is a bounded http:// or https:// URL free of
// whitespace and control characters.
func IsSafeHTTPURL(url string) bool {
	if url == "" || len(url) > MaxURLBytes {
		return false
	}
	rest, ok := strings.CutPrefix(url, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(url, "http://")
	}
	if !ok || rest == "" {
		return false
	}
	for _, r := range url {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// TruncateUTF8 truncates s to at most maxBytes UTF-8 bytes without splitting a rune.
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// ThreadStatus is the lifecycle state of a tracked agent thread.
type ThreadStatus string

const (
	// ThreadActive means a turn is actively running.
	ThreadActive ThreadStatus = "active"
	// ThreadWaitingOnYou means the thread is blocked waiting on the owner.
	ThreadWaitingOnYou ThreadStatus = "waiting_on_you"
	// ThreadIdle is the default idle state.
	ThreadIdle ThreadStatus = "idle"
	// ThreadCompleted means the latest turn completed cleanly.
	ThreadCompleted ThreadStatus = "completed"
	// ThreadFailed means the latest turn failed.
	ThreadFailed ThreadStatus = "failed"
	// ThreadArchived means the thread is archived.
	ThreadArchived ThreadStatus = "archived"
)

// PrState is a pull request's lifecycle state.
type PrState string

const (
	// PrOpen is an open pull request.
	PrOpen PrState = "open"
	// PrMerged is a merged pull request.
	PrMerged PrState = "merged"
	// PrClosed is a closed pull request.
	PrClosed PrState = "closed"
)

// ChecksState is the aggregate CI check status for a pull request.
type ChecksState string

const (
	// ChecksPassing means all checks passed.
	ChecksPassing ChecksState = "passing"
	// ChecksFailing means one or more checks failed.
	ChecksFailing ChecksState = "failing"
	// ChecksPending means checks are still running.
	ChecksPending ChecksState = "pending"
	// ChecksUnknown means check status is unknown.
	ChecksUnknown ChecksState = "unknown"
)

// BlockerKind classifies what is waiting on the owner.
type BlockerKind string

const (
	// BlockerApprovalRequest is a tool or action approval gate.
	BlockerApprovalRequest BlockerKind = "approval_request"
	// BlockerUserInputRequest is an explicit ask_question prompt.
	BlockerUserInputRequest BlockerKind = "user_input_request"
	// BlockerSecretRequest is a request_secret prompt.
	BlockerSecretRequest BlockerKind = "secret_request"
	// BlockerLinkRequest is an environment-link pairing prompt.
	BlockerLinkRequest BlockerKind = "link_request"
	// BlockerWorkflowWait is a paused workflow wait state.
	BlockerWorkflowWait BlockerKind = "workflow_wait"
	// BlockerAssistantQuestion is a classified direct question in the last assistant turn.
	BlockerAssistantQuestion BlockerKind = "assistant_question"
	// BlockerBoardMdWaiting is an item from `.t3-project/board.md` `## Waiting on You`.
	BlockerBoardMdWaiting BlockerKind = "board_md_waiting"
)

// PreviewKind identifies a visual preview attachment type.
type PreviewKind string

const (
	// PreviewHTMLRender is an html_render visual artifact.
	PreviewHTMLRender PreviewKind = "html_render"
	// PreviewImage is a raster image preview.
	PreviewImage PreviewKind = "image"
)

// WorkstreamPhase is the phase of a tracked workstream.
// Invariant: Merged != Done (WorkstreamMergedAwaitingDeploy.IsDone() == false).
type WorkstreamPhase string

const (
	// WorkstreamWorking means active work is underway.
	WorkstreamWorking WorkstreamPhase = "working"
	// WorkstreamReadyForReview means a PR is awaiting review.
	WorkstreamReadyForReview WorkstreamPhase = "ready_for_review"
	// WorkstreamMergedAwaitingDeploy means merged to main, not yet deployed/verified live.
	WorkstreamMergedAwaitingDeploy WorkstreamPhase = "merged_awaiting_deploy"
	// WorkstreamBlocked means blocked on external input or dependency.
	WorkstreamBlocked WorkstreamPhase = "blocked"
	// WorkstreamDone means deployed and verified end-to-end.
	WorkstreamDone WorkstreamPhase = "done"
)

// IsDone returns true ONLY for WorkstreamDone, never for WorkstreamMergedAwaitingDeploy.
func (p WorkstreamPhase) IsDone() bool {
	return p == WorkstreamDone
}

// SubagentCounts tracks direct/nested subagent counts under a thread.
type SubagentCounts struct {
	Running   uint32 `json:"running"`
	Completed uint32 `json:"completed"`
	Failed    uint32 `json:"failed"`
	Total     uint32 `json:"total"`
}

// Project describes one workspace on a machine's Live Work Board.
type Project struct {
	ProjectID  string `json:"project_id"`
	Title      string `json:"title"`
	RepoName   string `json:"repo_name"`
	HasBoardMd bool   `json:"has_board_md"`
}

// PR describes one pull request linked to a thread.
type PR struct {
	Repository     string      `json:"repository"`
	Number         uint64      `json:"number"`
	URL            string      `json:"url"`
	Title          string      `json:"title"`
	State          PrState     `json:"state"`
	IsDraft        bool        `json:"is_draft"`
	ChecksState    ChecksState `json:"checks_state"`
	ReviewDecision *string     `json:"review_decision,omitempty"`
	HeadBranch     *string     `json:"head_branch,omitempty"`
}

// Blocker describes one structured blocker or question on a thread.
type Blocker struct {
	Kind             BlockerKind `json:"kind"`
	RequestID        *string     `json:"request_id,omitempty"`
	Headline         string      `json:"headline"`
	Detail           *string     `json:"detail,omitempty"`
	Choices          []string    `json:"choices"`
	CanReplyViaCLI   bool        `json:"can_reply_via_cli"`
	WorkflowRunID    *string     `json:"workflow_run_id,omitempty"`
	WorkflowWaitName *string     `json:"workflow_wait_name,omitempty"`
}

// PreviewRef references a validated local preview attachment stem (never a raw path).
type PreviewRef struct {
	AttachmentID string      `json:"attachment_id"`
	Kind         PreviewKind `json:"kind"`
	Title        string      `json:"title"`
	MIMEType     *string     `json:"mime_type,omitempty"`
	Height       *uint32     `json:"height,omitempty"`
	SHA256       *string     `json:"sha256,omitempty"`
	SizeBytes    *uint64     `json:"size_bytes,omitempty"`
}

// Filename returns the canonical safe filename "<attachment_id>.<ext>".
func (p PreviewRef) Filename() (string, bool) {
	if !IsValidAttachmentID(p.AttachmentID) {
		return "", false
	}
	var ext string
	switch p.Kind {
	case PreviewHTMLRender:
		ext = "html"
	case PreviewImage:
		mime := ""
		if p.MIMEType != nil {
			mime = strings.ToLower(strings.TrimSpace(*p.MIMEType))
		}
		switch mime {
		case "image/jpeg", "image/jpg":
			ext = "jpg"
		case "image/webp":
			ext = "webp"
		default:
			ext = "png"
		}
	default:
		return "", false
	}
	return p.AttachmentID + "." + ext, true
}

// Validate checks attachment_id, optional sha256, and string bounds.
func (p PreviewRef) Validate() error {
	if !IsValidAttachmentID(p.AttachmentID) {
		return ValidationError{Kind: ErrInvalidID, Field: "attachment_id"}
	}
	if err := checkLen("preview.title", len(p.Title), MaxHeadlineBytes); err != nil {
		return err
	}
	if p.MIMEType != nil {
		if err := checkLen("preview.mime_type", len(*p.MIMEType), MaxHeadlineBytes); err != nil {
			return err
		}
	}
	if p.SHA256 != nil && !IsValidSHA256Hex(*p.SHA256) {
		return ValidationError{Kind: ErrInvalidID, Field: "preview.sha256"}
	}
	return nil
}

func (p PreviewRef) estimatedBytes() int {
	return 120 + len(p.AttachmentID) + len(p.Title) + optStrLen(p.MIMEType) + optStrLen(p.SHA256)
}

// ThreadContextRef references a content-addressed multi-turn ThreadContext blob.
type ThreadContextRef struct {
	SHA256       string `json:"sha256"`
	MessageCount int    `json:"message_count"`
	ByteLen      int    `json:"byte_len"`
}

// Validate checks sha256 hex digest, message_count, and byte_len bounds.
func (r ThreadContextRef) Validate() error {
	if !IsValidSHA256Hex(r.SHA256) {
		return ValidationError{Kind: ErrInvalidID, Field: "context_ref.sha256"}
	}
	if r.MessageCount < 1 {
		return ValidationError{Kind: ErrEmptyField, Field: "context_ref.message_count"}
	}
	if r.MessageCount > MaxContextMessages {
		return ValidationError{Kind: ErrOversized, Field: "context_ref.message_count", Len: r.MessageCount, Max: MaxContextMessages}
	}
	if r.ByteLen < 1 {
		return ValidationError{Kind: ErrEmptyField, Field: "context_ref.byte_len"}
	}
	if r.ByteLen > MaxThreadContextBytes {
		return ValidationError{Kind: ErrOversized, Field: "context_ref.byte_len", Len: r.ByteLen, Max: MaxThreadContextBytes}
	}
	return nil
}

func (r ThreadContextRef) estimatedBytes() int {
	return 128 + len(r.SHA256)
}

// ThreadContextMessage is one sanitized user or assistant turn in a ThreadContext.
type ThreadContextMessage struct {
	ID        string `json:"id"`
	Role      string `json:"role"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// ThreadContext is a content-addressed multi-turn transcript excerpt for a thread.
type ThreadContext struct {
	ThreadID   string                 `json:"thread_id"`
	Messages   []ThreadContextMessage `json:"messages"`
	TotalTurns int                    `json:"total_turns,omitempty"`
	Truncated  bool                   `json:"truncated,omitempty"`
}

// Validate checks thread_id, message bounds, strict role allowlist, non-empty text,
// and total canonical marshaled JSON size <= MaxThreadContextBytes.
func (c ThreadContext) Validate() error {
	if !IsValidT3ID(c.ThreadID) {
		return ValidationError{Kind: ErrInvalidID, Field: "thread_id"}
	}
	if len(c.Messages) == 0 {
		return ValidationError{Kind: ErrEmptyField, Field: "messages"}
	}
	if len(c.Messages) > MaxContextMessages {
		return ValidationError{Kind: ErrOversized, Field: "messages", Len: len(c.Messages), Max: MaxContextMessages}
	}
	if c.TotalTurns < 0 {
		return ValidationError{Kind: ErrInvalidText, Field: "total_turns"}
	}
	for _, m := range c.Messages {
		if !IsValidT3ID(m.ID) {
			return ValidationError{Kind: ErrInvalidID, Field: "messages.id"}
		}
		if m.Role != "user" && m.Role != "assistant" {
			return ValidationError{Kind: ErrInvalidText, Field: "messages.role"}
		}
		if strings.ContainsRune(m.Text, '\x00') {
			return ValidationError{Kind: ErrInvalidText, Field: "messages.text"}
		}
		if strings.TrimSpace(m.Text) == "" {
			return ValidationError{Kind: ErrEmptyField, Field: "messages.text"}
		}
		if err := checkLen("messages.text", len(m.Text), MaxContextMessageBodyBytes); err != nil {
			return err
		}
		if err := checkLen("messages.created_at", len(m.CreatedAt), MaxHeadlineBytes); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return ValidationError{Kind: ErrInvalidJSON}
	}
	return checkLen("thread_context", len(raw), MaxThreadContextBytes)
}

// Thread describes one agent thread observed on a machine.
type Thread struct {
	ThreadID             string            `json:"thread_id"`
	ProjectID            string            `json:"project_id"`
	Title                string            `json:"title"`
	ParentThreadID       *string           `json:"parent_thread_id,omitempty"`
	RootThreadID         *string           `json:"root_thread_id,omitempty"`
	Relationship         *string           `json:"relationship,omitempty"`
	Status               ThreadStatus      `json:"status"`
	Branch               *string           `json:"branch,omitempty"`
	UpdatedAt            string            `json:"updated_at"`
	Unsettled            bool              `json:"unsettled"`
	SnoozedUntil         *string           `json:"snoozed_until,omitempty"`
	SubagentCounts       SubagentCounts    `json:"subagent_counts"`
	PullRequests         []PR              `json:"pull_requests"`
	Blockers             []Blocker         `json:"blockers"`
	Previews             []PreviewRef      `json:"previews"`
	LastAssistantSnippet *string           `json:"last_assistant_snippet,omitempty"`
	ContextRef           *ThreadContextRef `json:"context_ref,omitempty"`
	IsCoordinator        bool              `json:"is_coordinator"`
}

// NeedItem is a unified "Needs you" card.
type NeedItem struct {
	ID               string            `json:"id"`
	MachineID        string            `json:"machine_id"`
	MachineName      string            `json:"machine_name"`
	ProjectTitle     string            `json:"project_title"`
	ThreadID         string            `json:"thread_id"`
	EnvironmentID    *string           `json:"environment_id,omitempty"`
	Headline         string            `json:"headline"`
	ContextSnippet   string            `json:"context_snippet"`
	Kind             BlockerKind       `json:"kind"`
	Choices          []string          `json:"choices"`
	CanReplyViaCLI   bool              `json:"can_reply_via_cli"`
	WorkflowRunID    *string           `json:"workflow_run_id,omitempty"`
	WorkflowWaitName *string           `json:"workflow_wait_name,omitempty"`
	Previews         []PreviewRef      `json:"previews"`
	ContextRef       *ThreadContextRef `json:"context_ref,omitempty"`
	WorkstreamName   *string           `json:"workstream_name,omitempty"`
	UpdatedAt        string            `json:"updated_at"`
	SourcePriority   uint8             `json:"source_priority"`
}

// Workstream is one tracked workstream row.
type Workstream struct {
	ID             string          `json:"id"`
	ProjectID      string          `json:"project_id"`
	WorkstreamName *string         `json:"workstream_name,omitempty"`
	Title          string          `json:"title"`
	Phase          WorkstreamPhase `json:"phase"`
	OwnedPaths     *string         `json:"owned_paths,omitempty"`
	Branch         *string         `json:"branch,omitempty"`
	ThreadRef      *string         `json:"thread_ref,omitempty"`
	PRNumber       *uint64         `json:"pr_number,omitempty"`
	PRURL          *string         `json:"pr_url,omitempty"`
	Verification   *string         `json:"verification,omitempty"`
	ReviewStatus   *string         `json:"review_status,omitempty"`
	Notes          *string         `json:"notes,omitempty"`
}

// DoneItem is one recently completed (deployed & verified) workstream item.
type DoneItem struct {
	ID             string  `json:"id"`
	ProjectID      string  `json:"project_id"`
	WorkstreamName *string `json:"workstream_name,omitempty"`
	Title          string  `json:"title"`
	PROrCommit     *string `json:"pr_or_commit,omitempty"`
	PRNumber       *uint64 `json:"pr_number,omitempty"`
	PRURL          *string `json:"pr_url,omitempty"`
	Notes          *string `json:"notes,omitempty"`
	CompletedAt    *string `json:"completed_at,omitempty"`
}

// MachineReport is the snapshot reported by one paired machine to the hub.
type MachineReport struct {
	SchemaVersion        uint32              `json:"schema_version"`
	MachineID            string              `json:"machine_id"`
	MachineName          string              `json:"machine_name"`
	EnvironmentID        *string             `json:"environment_id,omitempty"`
	CollectedAt          uint64              `json:"collected_at"`
	RemoteActionsEnabled bool                `json:"remote_actions_enabled"`
	Projects             []Project           `json:"projects"`
	Threads              []Thread            `json:"threads"`
	WaitingOnYou         []NeedItem          `json:"waiting_on_you"`
	Workstreams          []Workstream        `json:"workstreams"`
	RecentDone           []DoneItem          `json:"recent_done"`
	WorkstreamSummaries  []WorkstreamSummary `json:"workstream_summaries,omitempty"`
	ActiveLocks          []ActiveLock        `json:"active_locks,omitempty"`
	AgentNotes           []AgentNote         `json:"agent_notes,omitempty"`
}

// ContentEq returns true when every semantic field matches other, ignoring CollectedAt.
func (r MachineReport) ContentEq(other MachineReport) bool {
	a := r
	b := other
	a.CollectedAt = 0
	b.CollectedAt = 0
	ba, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ba) == string(bb)
}

// EstimatedBytes returns a deterministic byte-budget estimate of r's serialized footprint.
func (r MachineReport) EstimatedBytes() int {
	total := 128 + len(r.MachineID) + len(r.MachineName) + optStrLen(r.EnvironmentID)
	for _, p := range r.Projects {
		total += 64 + len(p.ProjectID) + len(p.Title) + len(p.RepoName)
	}
	for _, t := range r.Threads {
		total += estimateThreadBytes(t)
	}
	for _, n := range r.WaitingOnYou {
		total += estimateNeedBytes(n)
	}
	for _, ws := range r.Workstreams {
		total += estimateWorkstreamBytes(ws)
	}
	for _, d := range r.RecentDone {
		total += estimateDoneBytes(d)
	}
	total += estimateCoordExtrasBytes(r.WorkstreamSummaries, r.ActiveLocks, r.AgentNotes)
	return total
}

// ValidateEnvelope checks schema_version, machine_id, and environment_id.
func (r MachineReport) ValidateEnvelope() error {
	if r.SchemaVersion != SchemaVersion {
		return ValidationError{Kind: ErrUnsupportedSchemaVersion, Version: r.SchemaVersion}
	}
	if !IsValidMachineID(r.MachineID) {
		return ValidationError{Kind: ErrInvalidID, Field: "machine_id"}
	}
	if r.EnvironmentID != nil && !IsValidT3ID(*r.EnvironmentID) {
		return ValidationError{Kind: ErrInvalidID, Field: "environment_id"}
	}
	return nil
}

// Validate checks envelope, identifiers, relationships, URLs, cardinalities, and MaxReportBytes.
func (r MachineReport) Validate() error {
	if err := r.ValidateEnvelope(); err != nil {
		return err
	}
	if err := checkLen("machine_name", len(r.MachineName), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("projects", len(r.Projects), MaxProjects); err != nil {
		return err
	}
	if err := checkLen("threads", len(r.Threads), MaxThreads); err != nil {
		return err
	}
	if err := checkLen("waiting_on_you", len(r.WaitingOnYou), MaxNeeds); err != nil {
		return err
	}
	if err := checkLen("workstreams", len(r.Workstreams), MaxWorkstreams); err != nil {
		return err
	}
	if err := checkLen("recent_done", len(r.RecentDone), MaxRecentDone); err != nil {
		return err
	}
	for _, p := range r.Projects {
		if err := validateProject(p); err != nil {
			return err
		}
	}
	for _, t := range r.Threads {
		if err := validateThread(t); err != nil {
			return err
		}
	}
	for _, n := range r.WaitingOnYou {
		if err := validateNeed(n, r.MachineID); err != nil {
			return err
		}
	}
	for _, ws := range r.Workstreams {
		if err := validateWorkstream(ws); err != nil {
			return err
		}
	}
	for _, d := range r.RecentDone {
		if err := validateDoneItem(d); err != nil {
			return err
		}
	}
	if err := validateCoordExtras(r.WorkstreamSummaries, r.ActiveLocks, r.AgentNotes); err != nil {
		return err
	}
	return checkLen("report", r.EstimatedBytes(), MaxReportBytes)
}

func optStrLen(s *string) int {
	if s == nil {
		return 0
	}
	return len(*s)
}

func estimatePRBytes(pr PR) int {
	return 160 + len(pr.Repository) + len(pr.URL) + len(pr.Title) +
		optStrLen(pr.ReviewDecision) + optStrLen(pr.HeadBranch)
}

func estimateBlockerBytes(b Blocker) int {
	total := 140 + optStrLen(b.RequestID) + len(b.Headline) + optStrLen(b.Detail) +
		optStrLen(b.WorkflowRunID) + optStrLen(b.WorkflowWaitName)
	for _, c := range b.Choices {
		total += len(c) + 4
	}
	return total
}

func estimateThreadBytes(t Thread) int {
	total := 220 + len(t.ThreadID) + len(t.ProjectID) + len(t.Title) +
		optStrLen(t.ParentThreadID) + optStrLen(t.RootThreadID) + optStrLen(t.Relationship) +
		optStrLen(t.Branch) + len(t.UpdatedAt) + optStrLen(t.SnoozedUntil) +
		optStrLen(t.LastAssistantSnippet)
	for _, pr := range t.PullRequests {
		total += estimatePRBytes(pr)
	}
	for _, b := range t.Blockers {
		total += estimateBlockerBytes(b)
	}
	for _, p := range t.Previews {
		total += p.estimatedBytes()
	}
	if t.ContextRef != nil {
		total += t.ContextRef.estimatedBytes()
	}
	return total
}

func estimateNeedBytes(n NeedItem) int {
	total := 240 + len(n.ID) + len(n.MachineID) + len(n.MachineName) + len(n.ProjectTitle) +
		len(n.ThreadID) + optStrLen(n.EnvironmentID) + len(n.Headline) + len(n.ContextSnippet) +
		optStrLen(n.WorkflowRunID) + optStrLen(n.WorkflowWaitName) + optStrLen(n.WorkstreamName) + len(n.UpdatedAt)
	for _, c := range n.Choices {
		total += len(c) + 4
	}
	for _, p := range n.Previews {
		total += p.estimatedBytes()
	}
	if n.ContextRef != nil {
		total += n.ContextRef.estimatedBytes()
	}
	return total
}

func estimateWorkstreamBytes(ws Workstream) int {
	return 180 + len(ws.ID) + len(ws.ProjectID) + optStrLen(ws.WorkstreamName) + len(ws.Title) +
		optStrLen(ws.OwnedPaths) + optStrLen(ws.Branch) + optStrLen(ws.ThreadRef) +
		optStrLen(ws.PRURL) + optStrLen(ws.Verification) + optStrLen(ws.ReviewStatus) +
		optStrLen(ws.Notes)
}

func estimateDoneBytes(d DoneItem) int {
	return 140 + len(d.ID) + len(d.ProjectID) + optStrLen(d.WorkstreamName) + len(d.Title) +
		optStrLen(d.PROrCommit) + optStrLen(d.PRURL) + optStrLen(d.Notes) +
		optStrLen(d.CompletedAt)
}

func checkLen(field string, n, maxN int) error {
	if n > maxN {
		return ValidationError{Kind: ErrOversized, Field: field, Len: n, Max: maxN}
	}
	return nil
}

func checkOptLen(field string, s *string, maxN int) error {
	if s != nil {
		return checkLen(field, len(*s), maxN)
	}
	return nil
}

func validateOptT3ID(field string, s *string) error {
	if s != nil && !IsValidT3ID(*s) {
		return ValidationError{Kind: ErrInvalidID, Field: field}
	}
	return nil
}

func validateProject(p Project) error {
	if err := checkLen("project.project_id", len(p.ProjectID), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("project.title", len(p.Title), MaxHeadlineBytes); err != nil {
		return err
	}
	return checkLen("project.repo_name", len(p.RepoName), MaxHeadlineBytes)
}

func validatePR(pr PR) error {
	if err := checkLen("pull_requests.repository", len(pr.Repository), MaxHeadlineBytes); err != nil {
		return err
	}
	if pr.URL != "" && !IsSafeHTTPURL(pr.URL) {
		return ValidationError{Kind: ErrInvalidURL, Field: "pull_requests.url"}
	}
	if err := checkLen("pull_requests.title", len(pr.Title), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("pull_requests.review_decision", pr.ReviewDecision, MaxHeadlineBytes); err != nil {
		return err
	}
	return checkOptLen("pull_requests.head_branch", pr.HeadBranch, MaxHeadlineBytes)
}

func validateBlocker(b Blocker) error {
	if err := validateOptT3ID("blocker.request_id", b.RequestID); err != nil {
		return err
	}
	if err := validateOptT3ID("blocker.workflow_run_id", b.WorkflowRunID); err != nil {
		return err
	}
	if err := validateOptT3ID("blocker.workflow_wait_name", b.WorkflowWaitName); err != nil {
		return err
	}
	if err := checkLen("blocker.choices", len(b.Choices), MaxChoices); err != nil {
		return err
	}
	for _, c := range b.Choices {
		if err := checkLen("blocker.choices.item", len(c), MaxChoiceBytes); err != nil {
			return err
		}
	}
	if err := checkLen("blocker.headline", len(b.Headline), MaxHeadlineBytes); err != nil {
		return err
	}
	return checkOptLen("blocker.detail", b.Detail, MaxSnippetBytes)
}

func validateThread(t Thread) error {
	if !IsValidT3ID(t.ThreadID) {
		return ValidationError{Kind: ErrInvalidID, Field: "thread_id"}
	}
	if err := checkLen("thread.project_id", len(t.ProjectID), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("thread.title", len(t.Title), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := validateOptT3ID("parent_thread_id", t.ParentThreadID); err != nil {
		return err
	}
	if err := validateOptT3ID("root_thread_id", t.RootThreadID); err != nil {
		return err
	}
	if t.Relationship != nil && *t.Relationship != "subagent" && *t.Relationship != "fork" {
		return ValidationError{Kind: ErrInvalidRelationship, Value: *t.Relationship}
	}
	if err := checkOptLen("thread.branch", t.Branch, MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("thread.updated_at", len(t.UpdatedAt), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("thread.snoozed_until", t.SnoozedUntil, MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("thread.pull_requests", len(t.PullRequests), MaxPRsPerThread); err != nil {
		return err
	}
	for _, pr := range t.PullRequests {
		if err := validatePR(pr); err != nil {
			return err
		}
	}
	if err := checkLen("thread.blockers", len(t.Blockers), MaxBlockersPerThread); err != nil {
		return err
	}
	for _, b := range t.Blockers {
		if err := validateBlocker(b); err != nil {
			return err
		}
	}
	if err := checkLen("thread.previews", len(t.Previews), MaxPreviewsPerItem); err != nil {
		return err
	}
	for _, p := range t.Previews {
		if err := p.Validate(); err != nil {
			return err
		}
	}
	if t.ContextRef != nil {
		if err := t.ContextRef.Validate(); err != nil {
			return err
		}
	}
	return checkOptLen("thread.last_assistant_snippet", t.LastAssistantSnippet, MaxSnippetBytes)
}

func validateNeed(n NeedItem, reportMachineID string) error {
	if err := checkLen("waiting_on_you.id", len(n.ID), MaxHeadlineBytes); err != nil {
		return err
	}
	if !IsValidMachineID(n.MachineID) || n.MachineID != reportMachineID {
		return ValidationError{Kind: ErrInvalidID, Field: "waiting_on_you.machine_id"}
	}
	if err := checkLen("waiting_on_you.machine_name", len(n.MachineName), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("waiting_on_you.project_title", len(n.ProjectTitle), MaxHeadlineBytes); err != nil {
		return err
	}
	if n.Kind == BlockerBoardMdWaiting {
		if n.ThreadID != "" && !IsValidT3ID(n.ThreadID) {
			return ValidationError{Kind: ErrInvalidID, Field: "waiting_on_you.thread_id"}
		}
		if n.CanReplyViaCLI && !IsValidT3ID(n.ThreadID) {
			return ValidationError{Kind: ErrInvalidID, Field: "waiting_on_you.thread_id"}
		}
	} else if !IsValidT3ID(n.ThreadID) {
		return ValidationError{Kind: ErrInvalidID, Field: "waiting_on_you.thread_id"}
	}
	if err := validateOptT3ID("waiting_on_you.environment_id", n.EnvironmentID); err != nil {
		return err
	}
	if err := validateOptT3ID("waiting_on_you.workflow_run_id", n.WorkflowRunID); err != nil {
		return err
	}
	if err := validateOptT3ID("waiting_on_you.workflow_wait_name", n.WorkflowWaitName); err != nil {
		return err
	}
	if err := checkLen("waiting_on_you.choices", len(n.Choices), MaxChoices); err != nil {
		return err
	}
	for _, c := range n.Choices {
		if err := checkLen("waiting_on_you.choices.item", len(c), MaxChoiceBytes); err != nil {
			return err
		}
	}
	if err := checkLen("waiting_on_you.previews", len(n.Previews), MaxPreviewsPerItem); err != nil {
		return err
	}
	for _, p := range n.Previews {
		if err := p.Validate(); err != nil {
			return err
		}
	}
	if n.ContextRef != nil {
		if err := n.ContextRef.Validate(); err != nil {
			return err
		}
	}
	if err := checkLen("waiting_on_you.headline", len(n.Headline), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("waiting_on_you.context_snippet", len(n.ContextSnippet), MaxSnippetBytes); err != nil {
		return err
	}
	if err := checkOptLen("waiting_on_you.workstream_name", n.WorkstreamName, MaxHeadlineBytes); err != nil {
		return err
	}
	return checkLen("waiting_on_you.updated_at", len(n.UpdatedAt), MaxHeadlineBytes)
}

func validateWorkstream(ws Workstream) error {
	if err := checkLen("workstreams.id", len(ws.ID), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("workstreams.project_id", len(ws.ProjectID), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("workstreams.workstream_name", ws.WorkstreamName, MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("workstreams.title", len(ws.Title), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("workstreams.owned_paths", ws.OwnedPaths, MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("workstreams.branch", ws.Branch, MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("workstreams.thread_ref", ws.ThreadRef, MaxHeadlineBytes); err != nil {
		return err
	}
	if ws.PRURL != nil && !IsSafeHTTPURL(*ws.PRURL) {
		return ValidationError{Kind: ErrInvalidURL, Field: "workstreams.pr_url"}
	}
	if err := checkOptLen("workstreams.verification", ws.Verification, MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("workstreams.review_status", ws.ReviewStatus, MaxHeadlineBytes); err != nil {
		return err
	}
	return checkOptLen("workstreams.notes", ws.Notes, MaxSnippetBytes)
}

func validateDoneItem(d DoneItem) error {
	if err := checkLen("recent_done.id", len(d.ID), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("recent_done.project_id", len(d.ProjectID), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("recent_done.workstream_name", d.WorkstreamName, MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("recent_done.title", len(d.Title), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkOptLen("recent_done.pr_or_commit", d.PROrCommit, MaxHeadlineBytes); err != nil {
		return err
	}
	if d.PRURL != nil && !IsSafeHTTPURL(*d.PRURL) {
		return ValidationError{Kind: ErrInvalidURL, Field: "recent_done.pr_url"}
	}
	if err := checkOptLen("recent_done.notes", d.Notes, MaxSnippetBytes); err != nil {
		return err
	}
	return checkOptLen("recent_done.completed_at", d.CompletedAt, MaxHeadlineBytes)
}

// ActionVariant is the sealed sum type of allowlisted typed remote actions.
// Never carries an arbitrary shell command or argv.
//
//sumtype:decl
type ActionVariant interface {
	isActionVariant()
}

// ActionReplyThread sends a message to a thread.
type ActionReplyThread struct {
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
}

func (ActionReplyThread) isActionVariant() {}

// ActionSignalWorkflow sends a JSON value to a waiting workflow.
type ActionSignalWorkflow struct {
	RunID          string  `json:"run_id"`
	WaitName       string  `json:"wait_name"`
	ValueJSON      string  `json:"value_json"`
	IdempotencyKey *string `json:"idempotency_key,omitempty"`
}

func (ActionSignalWorkflow) isActionVariant() {}

// ActionWithdrawWorkflow withdraws a workflow wait.
type ActionWithdrawWorkflow struct {
	RunID    string  `json:"run_id"`
	WaitName string  `json:"wait_name"`
	Reason   *string `json:"reason,omitempty"`
}

func (ActionWithdrawWorkflow) isActionVariant() {}

// ActionResumeWorkflow resumes a workflow run.
type ActionResumeWorkflow struct {
	RunID string `json:"run_id"`
}

func (ActionResumeWorkflow) isActionVariant() {}

// ActionCancelWorkflow cancels a workflow run.
type ActionCancelWorkflow struct {
	RunID  string  `json:"run_id"`
	Reason *string `json:"reason,omitempty"`
}

func (ActionCancelWorkflow) isActionVariant() {}

// Action wraps ActionVariant with Rust-compatible internally tagged JSON (`{"type":"..."}`).
type Action struct {
	Value ActionVariant
}

func allSpaceOrControl(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validateOptionalReason(reason string) error {
	if strings.ContainsRune(reason, '\x00') {
		return ValidationError{Kind: ErrInvalidText, Field: "reason"}
	}
	if allSpaceOrControl(reason) {
		return ValidationError{Kind: ErrEmptyField, Field: "reason"}
	}
	return checkLen("reason", len(reason), MaxSnippetBytes)
}

// Validate checks all IDs, RFC 8259 JSON payloads, NUL-free text, and length bounds.
func (a Action) Validate() error {
	switch v := a.Value.(type) {
	case ActionReplyThread:
		if !IsValidT3ID(v.ThreadID) {
			return ValidationError{Kind: ErrInvalidID, Field: "thread_id"}
		}
		if strings.ContainsRune(v.Message, '\x00') {
			return ValidationError{Kind: ErrInvalidText, Field: "message"}
		}
		if allSpaceOrControl(v.Message) {
			return ValidationError{Kind: ErrEmptyField, Field: "message"}
		}
		return checkLen("message", len(v.Message), MaxActionMessageBytes)
	case ActionSignalWorkflow:
		if !IsValidT3ID(v.RunID) {
			return ValidationError{Kind: ErrInvalidID, Field: "run_id"}
		}
		if !IsValidT3ID(v.WaitName) {
			return ValidationError{Kind: ErrInvalidID, Field: "wait_name"}
		}
		if strings.TrimSpace(v.ValueJSON) == "" {
			return ValidationError{Kind: ErrEmptyField, Field: "value_json"}
		}
		if err := checkLen("value_json", len(v.ValueJSON), MaxActionMessageBytes); err != nil {
			return err
		}
		if !IsValidJSON(v.ValueJSON) {
			return ValidationError{Kind: ErrInvalidJSON}
		}
		return validateOptT3ID("idempotency_key", v.IdempotencyKey)
	case ActionWithdrawWorkflow:
		if !IsValidT3ID(v.RunID) {
			return ValidationError{Kind: ErrInvalidID, Field: "run_id"}
		}
		if !IsValidT3ID(v.WaitName) {
			return ValidationError{Kind: ErrInvalidID, Field: "wait_name"}
		}
		if v.Reason != nil {
			return validateOptionalReason(*v.Reason)
		}
		return nil
	case ActionResumeWorkflow:
		if !IsValidT3ID(v.RunID) {
			return ValidationError{Kind: ErrInvalidID, Field: "run_id"}
		}
		return nil
	case ActionCancelWorkflow:
		if !IsValidT3ID(v.RunID) {
			return ValidationError{Kind: ErrInvalidID, Field: "run_id"}
		}
		if v.Reason != nil {
			return validateOptionalReason(*v.Reason)
		}
		return nil
	default:
		return ValidationError{Kind: ErrEmptyField, Field: "action"}
	}
}

// MarshalJSON encodes Action matching Rust's `#[serde(tag = "type", rename_all = "snake_case")]`.
func (a Action) MarshalJSON() ([]byte, error) {
	switch v := a.Value.(type) {
	case ActionReplyThread:
		return json.Marshal(struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			Message  string `json:"message"`
		}{Type: "reply_thread", ThreadID: v.ThreadID, Message: v.Message})
	case ActionSignalWorkflow:
		return json.Marshal(struct {
			Type           string  `json:"type"`
			RunID          string  `json:"run_id"`
			WaitName       string  `json:"wait_name"`
			ValueJSON      string  `json:"value_json"`
			IdempotencyKey *string `json:"idempotency_key,omitempty"`
		}{Type: "signal_workflow", RunID: v.RunID, WaitName: v.WaitName, ValueJSON: v.ValueJSON, IdempotencyKey: v.IdempotencyKey})
	case ActionWithdrawWorkflow:
		return json.Marshal(struct {
			Type     string  `json:"type"`
			RunID    string  `json:"run_id"`
			WaitName string  `json:"wait_name"`
			Reason   *string `json:"reason,omitempty"`
		}{Type: "withdraw_workflow", RunID: v.RunID, WaitName: v.WaitName, Reason: v.Reason})
	case ActionResumeWorkflow:
		return json.Marshal(struct {
			Type  string `json:"type"`
			RunID string `json:"run_id"`
		}{Type: "resume_workflow", RunID: v.RunID})
	case ActionCancelWorkflow:
		return json.Marshal(struct {
			Type   string  `json:"type"`
			RunID  string  `json:"run_id"`
			Reason *string `json:"reason,omitempty"`
		}{Type: "cancel_workflow", RunID: v.RunID, Reason: v.Reason})
	default:
		return nil, errors.New("empty board action")
	}
}

// UnmarshalJSON decodes Rust's internally tagged BoardAction JSON.
func (a *Action) UnmarshalJSON(data []byte) error {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	switch head.Type {
	case "reply_thread":
		var v ActionReplyThread
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		a.Value = v
	case "signal_workflow":
		var v ActionSignalWorkflow
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		a.Value = v
	case "withdraw_workflow":
		var v ActionWithdrawWorkflow
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		a.Value = v
	case "resume_workflow":
		var v ActionResumeWorkflow
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		a.Value = v
	case "cancel_workflow":
		var v ActionCancelWorkflow
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		a.Value = v
	default:
		return fmt.Errorf("unknown board action type %q", head.Type)
	}
	return nil
}

// ActionRequest is a hub-queued, bounded-TTL action targeted at one machine.
type ActionRequest struct {
	ID              string `json:"id"`
	TargetMachineID string `json:"target_machine_id"`
	Action          Action `json:"action"`
	CreatedAt       uint64 `json:"created_at"`
	ExpiresAt       uint64 `json:"expires_at"`
}

// Validate checks request IDs, TTL, and the inner Action.
func (req ActionRequest) Validate() error {
	if !IsValidT3ID(req.ID) {
		return ValidationError{Kind: ErrInvalidID, Field: "id"}
	}
	if !IsValidMachineID(req.TargetMachineID) {
		return ValidationError{Kind: ErrInvalidID, Field: "target_machine_id"}
	}
	if req.ExpiresAt <= req.CreatedAt {
		return ValidationError{Kind: ErrInvalidExpiry}
	}
	return req.Action.Validate()
}

// ActionResult reports the execution outcome of a claimed ActionRequest.
type ActionResult struct {
	ID         string `json:"id"`
	OK         bool   `json:"ok"`
	Message    string `json:"message"`
	FinishedAt uint64 `json:"finished_at"`
}

func cloneStringPtr(s *string) *string {
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

func cloneUint32Ptr(v *uint32) *uint32 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func cloneUint64Ptr(v *uint64) *uint64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func clonePreviews(in []PreviewRef) []PreviewRef {
	if in == nil {
		return nil
	}
	out := make([]PreviewRef, len(in))
	for i, p := range in {
		out[i] = PreviewRef{
			AttachmentID: p.AttachmentID,
			Kind:         p.Kind,
			Title:        p.Title,
			MIMEType:     cloneStringPtr(p.MIMEType),
			Height:       cloneUint32Ptr(p.Height),
			SHA256:       cloneStringPtr(p.SHA256),
			SizeBytes:    cloneUint64Ptr(p.SizeBytes),
		}
	}
	return out
}

func cloneContextRef(ref *ThreadContextRef) *ThreadContextRef {
	if ref == nil {
		return nil
	}
	cp := *ref
	return &cp
}

func cloneReport(r MachineReport) MachineReport {
	out := r
	out.EnvironmentID = cloneStringPtr(r.EnvironmentID)
	out.Projects = slices.Clone(r.Projects)
	if r.Threads != nil {
		out.Threads = make([]Thread, len(r.Threads))
		for i, t := range r.Threads {
			tc := t
			tc.ParentThreadID = cloneStringPtr(t.ParentThreadID)
			tc.RootThreadID = cloneStringPtr(t.RootThreadID)
			tc.Relationship = cloneStringPtr(t.Relationship)
			tc.Branch = cloneStringPtr(t.Branch)
			tc.SnoozedUntil = cloneStringPtr(t.SnoozedUntil)
			tc.LastAssistantSnippet = cloneStringPtr(t.LastAssistantSnippet)
			if t.PullRequests != nil {
				tc.PullRequests = make([]PR, len(t.PullRequests))
				for j, pr := range t.PullRequests {
					prc := pr
					prc.ReviewDecision = cloneStringPtr(pr.ReviewDecision)
					prc.HeadBranch = cloneStringPtr(pr.HeadBranch)
					tc.PullRequests[j] = prc
				}
			}
			if t.Blockers != nil {
				tc.Blockers = make([]Blocker, len(t.Blockers))
				for j, b := range t.Blockers {
					bc := b
					bc.RequestID = cloneStringPtr(b.RequestID)
					bc.Detail = cloneStringPtr(b.Detail)
					bc.Choices = slices.Clone(b.Choices)
					bc.WorkflowRunID = cloneStringPtr(b.WorkflowRunID)
					bc.WorkflowWaitName = cloneStringPtr(b.WorkflowWaitName)
					tc.Blockers[j] = bc
				}
			}
			tc.Previews = clonePreviews(t.Previews)
			tc.ContextRef = cloneContextRef(t.ContextRef)
			out.Threads[i] = tc
		}
	}
	if r.WaitingOnYou != nil {
		out.WaitingOnYou = make([]NeedItem, len(r.WaitingOnYou))
		for i, n := range r.WaitingOnYou {
			nc := n
			nc.EnvironmentID = cloneStringPtr(n.EnvironmentID)
			nc.Choices = slices.Clone(n.Choices)
			nc.WorkflowRunID = cloneStringPtr(n.WorkflowRunID)
			nc.WorkflowWaitName = cloneStringPtr(n.WorkflowWaitName)
			nc.Previews = clonePreviews(n.Previews)
			nc.ContextRef = cloneContextRef(n.ContextRef)
			nc.WorkstreamName = cloneStringPtr(n.WorkstreamName)
			out.WaitingOnYou[i] = nc
		}
	}
	if r.Workstreams != nil {
		out.Workstreams = make([]Workstream, len(r.Workstreams))
		for i, ws := range r.Workstreams {
			wsc := ws
			wsc.WorkstreamName = cloneStringPtr(ws.WorkstreamName)
			wsc.OwnedPaths = cloneStringPtr(ws.OwnedPaths)
			wsc.Branch = cloneStringPtr(ws.Branch)
			wsc.ThreadRef = cloneStringPtr(ws.ThreadRef)
			wsc.PRNumber = cloneUint64Ptr(ws.PRNumber)
			wsc.PRURL = cloneStringPtr(ws.PRURL)
			wsc.Verification = cloneStringPtr(ws.Verification)
			wsc.ReviewStatus = cloneStringPtr(ws.ReviewStatus)
			wsc.Notes = cloneStringPtr(ws.Notes)
			out.Workstreams[i] = wsc
		}
	}
	if r.RecentDone != nil {
		out.RecentDone = make([]DoneItem, len(r.RecentDone))
		for i, d := range r.RecentDone {
			dc := d
			dc.WorkstreamName = cloneStringPtr(d.WorkstreamName)
			dc.PROrCommit = cloneStringPtr(d.PROrCommit)
			dc.PRNumber = cloneUint64Ptr(d.PRNumber)
			dc.PRURL = cloneStringPtr(d.PRURL)
			dc.Notes = cloneStringPtr(d.Notes)
			dc.CompletedAt = cloneStringPtr(d.CompletedAt)
			out.RecentDone[i] = dc
		}
	}
	cloneCoordExtras(&out, r)
	return out
}
