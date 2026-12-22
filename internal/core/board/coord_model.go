package board

import (
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

// Bounds for optional coordinator roll-ups, active locks, and agent notes on MachineReport.
const (
	MaxWorkstreamSummaries = 64
	MaxActiveLocks         = 32
	MaxAgentNotes          = 32
	MaxAgentNoteBodyBytes  = 600
)

// WorkstreamSummaryStatus is the plain-English live roll-up status for a feature workstream.
type WorkstreamSummaryStatus string

const (
	// SummaryInProgress indicates active or queued work with nothing awaiting deploy yet.
	SummaryInProgress WorkstreamSummaryStatus = "in_progress"
	// SummaryReadyToDeploy indicates one or more merged items awaiting live deploy.
	SummaryReadyToDeploy WorkstreamSummaryStatus = "ready_to_deploy"
	// SummaryLive indicates all tracked items in the workstream are done and live.
	SummaryLive WorkstreamSummaryStatus = "live"
)

// WorkstreamSummary is a bounded feature roll-up from `.t3-project/coord.db`.
type WorkstreamSummary struct {
	ProjectID     string                  `json:"project_id"`
	Slug          string                  `json:"slug"`
	Title         string                  `json:"title"`
	Status        WorkstreamSummaryStatus `json:"status"`
	DoneCount     uint32                  `json:"done_count"`
	TotalCount    uint32                  `json:"total_count"`
	MergedCount   uint32                  `json:"merged_count,omitempty"`
	NextMilestone string                  `json:"next_milestone,omitempty"`
}

// ActiveLock is an unexpired exclusive resource lock from `.t3-project/coord.db`.
type ActiveLock struct {
	ProjectID  string `json:"project_id"`
	Resource   string `json:"resource"`
	Owner      string `json:"owner"`
	TaskID     string `json:"task_id,omitempty"`
	TaskTitle  string `json:"task_title,omitempty"`
	AcquiredAt string `json:"acquired_at,omitempty"`
	ExpiresAt  string `json:"expires_at"`
}

// AgentNoteKind distinguishes coordinator announcements from worker notes.
type AgentNoteKind string

const (
	// AgentNoteAnnounce is a coordinator broadcast from `announce`.
	AgentNoteAnnounce AgentNoteKind = "announce"
	// AgentNoteEntry is a sibling discovery note from `notes`.
	AgentNoteEntry AgentNoteKind = "note"
)

// AgentNote is a bounded, secret-redacted note or announcement from `.t3-project/coord.db`.
type AgentNote struct {
	ProjectID string        `json:"project_id"`
	Kind      AgentNoteKind `json:"kind"`
	Author    string        `json:"author,omitempty"`
	Topic     string        `json:"topic,omitempty"`
	TaskID    string        `json:"task_id,omitempty"`
	Message   string        `json:"message"`
	CreatedAt string        `json:"created_at,omitempty"`
	Redacted  bool          `json:"redacted,omitempty"`
}

// RedactSecrets redacts any secret material from input and reports whether anything
// was masked. Guarantees secret.FirstLine(out) returns (_, false).
func RedactSecrets(input string) (string, bool) {
	if input == "" {
		return "", false
	}
	bounded := input
	if len(bounded) > MaxReportBytes {
		bounded = TruncateUTF8(bounded, MaxReportBytes)
	}
	out := RedactText(bounded)
	canonical := strings.Join(splitLines(strings.ReplaceAll(bounded, "\t", " ")), "\n")
	didRedact := out != canonical || textHasSecret(bounded)
	return out, didRedact
}

// IsTimestampAfter returns true when ts parses as a valid RFC 3339 timestamp strictly
// greater than nowISO. Empty, expired, or malformed timestamps return false.
func IsTimestampAfter(ts, nowISO string) bool {
	trimmed := strings.TrimSpace(ts)
	if trimmed == "" {
		return false
	}
	s1, n1, ok1 := parseISO8601UTC(trimmed)
	if !ok1 {
		return false
	}
	s2, n2, ok2 := parseISO8601UTC(strings.TrimSpace(nowISO))
	if !ok2 {
		return trimmed > strings.TrimSpace(nowISO)
	}
	return compareUTCTime(s1, n1, s2, n2) > 0
}

// SlugifyWorkstream produces a stable lowercase ASCII slug for a workstream name.
func SlugifyWorkstream(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.TrimSpace(name) {
		if b.Len() >= 64 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if r >= 'A' && r <= 'Z' {
			b.WriteRune(r + ('a' - 'A'))
			prevDash = false
		} else if b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

func estimateCoordExtrasBytes(summaries []WorkstreamSummary, locks []ActiveLock, notes []AgentNote) int {
	total := 0
	for _, s := range summaries {
		total += 120 + len(s.ProjectID) + len(s.Slug) + len(s.Title) + len(s.Status) + len(s.NextMilestone)
	}
	for _, l := range locks {
		total += 120 + len(l.ProjectID) + len(l.Resource) + len(l.Owner) + len(l.TaskID) + len(l.TaskTitle) + len(l.AcquiredAt) + len(l.ExpiresAt)
	}
	for _, n := range notes {
		total += 120 + len(n.ProjectID) + len(n.Kind) + len(n.Author) + len(n.Topic) + len(n.TaskID) + len(n.Message) + len(n.CreatedAt)
	}
	return total
}

func validateCoordExtras(summaries []WorkstreamSummary, locks []ActiveLock, notes []AgentNote) error {
	if err := checkLen("workstream_summaries", len(summaries), MaxWorkstreamSummaries); err != nil {
		return err
	}
	for _, s := range summaries {
		if err := validateWorkstreamSummary(s); err != nil {
			return err
		}
	}
	if err := checkLen("active_locks", len(locks), MaxActiveLocks); err != nil {
		return err
	}
	for _, l := range locks {
		if err := validateActiveLock(l); err != nil {
			return err
		}
	}
	if err := checkLen("agent_notes", len(notes), MaxAgentNotes); err != nil {
		return err
	}
	for _, n := range notes {
		if err := validateAgentNote(n); err != nil {
			return err
		}
	}
	return nil
}

func validateWorkstreamSummary(s WorkstreamSummary) error {
	if err := checkLen("workstream_summaries.project_id", len(s.ProjectID), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("workstream_summaries.slug", len(s.Slug), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("workstream_summaries.title", len(s.Title), MaxHeadlineBytes); err != nil {
		return err
	}
	switch s.Status {
	case SummaryInProgress, SummaryReadyToDeploy, SummaryLive:
	default:
		return ValidationError{Kind: ErrInvalidText, Field: "workstream_summaries.status"}
	}
	return checkLen("workstream_summaries.next_milestone", len(s.NextMilestone), MaxHeadlineBytes)
}

func validateActiveLock(l ActiveLock) error {
	if err := checkLen("active_locks.project_id", len(l.ProjectID), MaxHeadlineBytes); err != nil {
		return err
	}
	if strings.TrimSpace(l.Resource) == "" {
		return ValidationError{Kind: ErrEmptyField, Field: "active_locks.resource"}
	}
	if err := checkLen("active_locks.resource", len(l.Resource), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("active_locks.owner", len(l.Owner), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("active_locks.task_id", len(l.TaskID), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("active_locks.task_title", len(l.TaskTitle), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("active_locks.acquired_at", len(l.AcquiredAt), MaxHeadlineBytes); err != nil {
		return err
	}
	if strings.TrimSpace(l.ExpiresAt) == "" {
		return ValidationError{Kind: ErrEmptyField, Field: "active_locks.expires_at"}
	}
	return checkLen("active_locks.expires_at", len(l.ExpiresAt), MaxHeadlineBytes)
}

func validateAgentNote(n AgentNote) error {
	if err := checkLen("agent_notes.project_id", len(n.ProjectID), MaxHeadlineBytes); err != nil {
		return err
	}
	switch n.Kind {
	case AgentNoteAnnounce, AgentNoteEntry:
	default:
		return ValidationError{Kind: ErrInvalidText, Field: "agent_notes.kind"}
	}
	if err := checkLen("agent_notes.author", len(n.Author), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("agent_notes.topic", len(n.Topic), MaxHeadlineBytes); err != nil {
		return err
	}
	if err := checkLen("agent_notes.task_id", len(n.TaskID), MaxHeadlineBytes); err != nil {
		return err
	}
	if strings.TrimSpace(n.Message) == "" {
		return ValidationError{Kind: ErrEmptyField, Field: "agent_notes.message"}
	}
	if err := checkLen("agent_notes.message", len(n.Message), MaxAgentNoteBodyBytes); err != nil {
		return err
	}
	return checkLen("agent_notes.created_at", len(n.CreatedAt), MaxHeadlineBytes)
}

func redactAndCapFlag(s string, maxBytes int) (string, bool) {
	if s == "" {
		return "", false
	}
	redacted, did := RedactSecrets(s)
	out := TruncateUTF8(redacted, maxBytes)
	if textHasSecret(out) {
		return TruncateUTF8(secret.Hidden, maxBytes), true
	}
	return out, did
}

func sanitizeCoordExtras(summaries *[]WorkstreamSummary, locks *[]ActiveLock, notes *[]AgentNote) {
	if len(*summaries) > MaxWorkstreamSummaries {
		*summaries = (*summaries)[:MaxWorkstreamSummaries]
	}
	keptSummaries := (*summaries)[:0]
	for _, s := range *summaries {
		s.ProjectID = sanitizeIdentifier(s.ProjectID, MaxHeadlineBytes)
		s.Title = strings.TrimSpace(redactAndCap(s.Title, MaxHeadlineBytes))
		if s.Title == "" {
			continue
		}
		s.Slug = strings.TrimSpace(sanitizeIdentifier(s.Slug, MaxHeadlineBytes))
		if s.Slug == "" {
			s.Slug = SlugifyWorkstream(s.Title)
		}
		if s.Slug == "" {
			s.Slug = "workstream"
		}
		switch s.Status {
		case SummaryInProgress, SummaryReadyToDeploy, SummaryLive:
		default:
			if s.TotalCount > 0 && s.DoneCount >= s.TotalCount {
				s.Status = SummaryLive
			} else if s.MergedCount > 0 {
				s.Status = SummaryReadyToDeploy
			} else {
				s.Status = SummaryInProgress
			}
		}
		s.NextMilestone = strings.TrimSpace(redactAndCap(s.NextMilestone, MaxHeadlineBytes))
		keptSummaries = append(keptSummaries, s)
	}
	*summaries = keptSummaries

	if len(*locks) > MaxActiveLocks {
		*locks = (*locks)[:MaxActiveLocks]
	}
	keptLocks := (*locks)[:0]
	for _, l := range *locks {
		l.ProjectID = sanitizeIdentifier(l.ProjectID, MaxHeadlineBytes)
		l.Resource = strings.TrimSpace(redactAndCap(l.Resource, MaxHeadlineBytes))
		l.Owner = strings.TrimSpace(redactAndCap(l.Owner, MaxHeadlineBytes))
		l.TaskID = strings.TrimSpace(sanitizeIdentifier(l.TaskID, MaxHeadlineBytes))
		l.TaskTitle = strings.TrimSpace(redactAndCap(l.TaskTitle, MaxHeadlineBytes))
		l.AcquiredAt = strings.TrimSpace(redactAndCap(l.AcquiredAt, MaxHeadlineBytes))
		l.ExpiresAt = strings.TrimSpace(redactAndCap(l.ExpiresAt, MaxHeadlineBytes))
		if l.Resource == "" || l.ExpiresAt == "" {
			continue
		}
		keptLocks = append(keptLocks, l)
	}
	*locks = keptLocks

	if len(*notes) > MaxAgentNotes {
		*notes = (*notes)[:MaxAgentNotes]
	}
	keptNotes := (*notes)[:0]
	for _, n := range *notes {
		var r0, r1, r2, r3, r4, r5 bool
		n.ProjectID, r0 = sanitizeIdentifierFlag(n.ProjectID, MaxHeadlineBytes)
		if n.Kind != AgentNoteAnnounce && n.Kind != AgentNoteEntry {
			n.Kind = AgentNoteEntry
		}
		n.Author, r1 = redactAndCapFlag(strings.TrimSpace(n.Author), MaxHeadlineBytes)
		n.Topic, r2 = redactAndCapFlag(strings.TrimSpace(n.Topic), MaxHeadlineBytes)
		n.TaskID, r3 = sanitizeIdentifierFlag(strings.TrimSpace(n.TaskID), MaxHeadlineBytes)
		n.Message, r4 = redactAndCapFlag(strings.TrimSpace(n.Message), MaxAgentNoteBodyBytes)
		n.CreatedAt, r5 = redactAndCapFlag(strings.TrimSpace(n.CreatedAt), MaxHeadlineBytes)
		if r0 || r1 || r2 || r3 || r4 || r5 {
			n.Redacted = true
		}
		if strings.TrimSpace(n.Message) == "" {
			continue
		}
		keptNotes = append(keptNotes, n)
	}
	*notes = keptNotes
}

func cloneCoordExtras(dst *MachineReport, src MachineReport) {
	dst.WorkstreamSummaries = slices.Clone(src.WorkstreamSummaries)
	dst.ActiveLocks = slices.Clone(src.ActiveLocks)
	dst.AgentNotes = slices.Clone(src.AgentNotes)
}
