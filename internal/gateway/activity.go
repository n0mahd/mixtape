//go:build unix

package gateway

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// LogKeep is the maximum number of activity entries kept in memory and after compaction.
	LogKeep = 500
	// LogMaxQueue caps queued entries awaiting flush before folding into an unwritten count.
	LogMaxQueue = 2 * LogKeep
)

const crockfordAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

func randomCrockford(prefix string, length int) string {
	var b strings.Builder
	b.Grow(len(prefix) + length)
	b.WriteString(prefix)
	buf := make([]byte, length)
	if _, err := rand.Read(buf); err != nil {
		// Fallback is unreachable on healthy OS CSPRNG, keep deterministic length.
		for i := range length {
			b.WriteByte(crockfordAlphabet[i%len(crockfordAlphabet)])
		}
		return b.String()
	}
	for _, v := range buf {
		b.WriteByte(crockfordAlphabet[v&31])
	}
	return b.String()
}

// NewCallRef generates a short unique call reference such as `call_9f2a7k3m1x4p8q`.
func NewCallRef() string {
	return randomCrockford("call_", 14)
}

// IsCallRef reports whether text is an exact `call_<14 Crockford chars>` reference.
func IsCallRef(text string) bool {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), "call_")
	if !ok || len(rest) != 14 {
		return false
	}
	for i := range len(rest) {
		if strings.IndexByte(crockfordAlphabet, rest[i]) < 0 {
			return false
		}
	}
	return true
}

// Verdict is the structured outcome of one gateway activity entry.
type Verdict string

const (
	// VerdictAllowed indicates the tool call succeeded.
	VerdictAllowed Verdict = "allowed"
	// VerdictDenied indicates the request was refused by auth, scope, or allowlist policy.
	VerdictDenied Verdict = "denied"
	// VerdictApprovalPending indicates the tool call paused awaiting owner approval.
	VerdictApprovalPending Verdict = "approval_pending"
	// VerdictApproved indicates an owner-approved tool call was resumed and executed.
	VerdictApproved Verdict = "approved"
	// VerdictDeclined indicates the owner declined an approval request.
	VerdictDeclined Verdict = "declined"
	// VerdictError indicates an upstream or internal error occurred.
	VerdictError Verdict = "error"
)

// Slug returns the snake_case serialization of v.
func (v Verdict) Slug() string {
	return string(v)
}

// Label returns a human-readable label for v.
func (v Verdict) Label() string {
	switch v {
	case VerdictAllowed:
		return "Allowed"
	case VerdictDenied:
		return "Denied"
	case VerdictApprovalPending:
		return "Needs approval"
	case VerdictApproved:
		return "Approved"
	case VerdictDeclined:
		return "Declined"
	case VerdictError:
		return "Error"
	}
	return "Denied"
}

// ParseVerdict parses a verdict slug.
func ParseVerdict(s string) (Verdict, bool) {
	switch Verdict(s) {
	case VerdictAllowed, VerdictDenied, VerdictApprovalPending, VerdictApproved, VerdictDeclined, VerdictError:
		return Verdict(s), true
	default:
		return "", false
	}
}

// LogFilter filters activity entries in UseLog.Query.
type LogFilter struct {
	// Q is a substring query or exact `call_...` reference (exact ref ignores other filters).
	Q       string
	Server  string
	Machine string
	Verdict *Verdict
	Limit   int
}

// LogEntry is one line in <state>/gateway-log.jsonl. Arguments, results, and
// secrets are never stored.
type LogEntry struct {
	At         uint64   `json:"at"`
	Machine    string   `json:"machine"`
	Server     string   `json:"server"`
	Tool       string   `json:"tool"`
	Allowed    bool     `json:"allowed"`
	Reason     string   `json:"reason"`
	Times      uint32   `json:"times,omitempty"`
	CallRef    string   `json:"call_ref,omitempty"`
	Verdict    *Verdict `json:"verdict"`
	DurationMs *uint64  `json:"duration_ms,omitempty"`
	HTTPStatus *uint16  `json:"http_status,omitempty"`
}

type logEntryWire struct {
	At         uint64   `json:"at"`
	Machine    string   `json:"machine"`
	Server     string   `json:"server"`
	Tool       string   `json:"tool"`
	Allowed    bool     `json:"allowed"`
	Reason     string   `json:"reason"`
	Times      uint32   `json:"times,omitempty"`
	CallRef    string   `json:"call_ref,omitempty"`
	Verdict    *Verdict `json:"verdict"`
	DurationMs *uint64  `json:"duration_ms,omitempty"`
	HTTPStatus *uint16  `json:"http_status,omitempty"`
}

// MarshalJSON omits `times` when equal to 1 (matching Rust's skip_serializing_if = "is_one").
func (e LogEntry) MarshalJSON() ([]byte, error) {
	w := logEntryWire(e)
	if w.Times <= 1 {
		w.Times = 0
	}
	return json.Marshal(w)
}

// UnmarshalJSON defaults `times` to 1 when omitted or zero.
func (e *LogEntry) UnmarshalJSON(data []byte) error {
	var w logEntryWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	if w.Times == 0 {
		w.Times = 1
	}
	*e = LogEntry(w)
	return nil
}

// EffectiveVerdict returns e.Verdict when set, otherwise Allowed or Denied from e.Allowed.
func (e LogEntry) EffectiveVerdict() Verdict {
	if e.Verdict != nil {
		return *e.Verdict
	}
	if e.Allowed {
		return VerdictAllowed
	}
	return VerdictDenied
}

func (e LogEntry) repeats(other LogEntry) bool {
	return !e.Allowed &&
		!other.Allowed &&
		e.Machine == other.Machine &&
		e.Server == other.Server &&
		e.Tool == other.Tool &&
		e.Reason == other.Reason
}

func (e LogEntry) equalCore(other LogEntry) bool {
	if e.At != other.At || e.Machine != other.Machine || e.Server != other.Server ||
		e.Tool != other.Tool || e.Allowed != other.Allowed || e.Reason != other.Reason ||
		e.Times != other.Times || e.CallRef != other.CallRef {
		return false
	}
	if (e.Verdict == nil) != (other.Verdict == nil) {
		return false
	}
	if e.Verdict != nil && other.Verdict != nil && *e.Verdict != *other.Verdict {
		return false
	}
	return true
}

// CleanText strips control characters and Unicode bidi/zero-width overrides and
// bounds the string to at most maxRunes runes.
func CleanText(text string, maxRunes int) string {
	if maxRunes <= 0 || text == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range text {
		if unicode.IsControl(r) || isBidiOrZeroWidth(r) {
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func isBidiOrZeroWidth(r rune) bool {
	return r == '\u061C' ||
		(r >= '\u200B' && r <= '\u200F') ||
		(r >= '\u202A' && r <= '\u202E') ||
		(r >= '\u2060' && r <= '\u2069') ||
		r == '\uFEFF'
}

// UseLog stores bounded gateway activity in memory and asynchronously persists
// JSONL lines to <state>/gateway-log.jsonl (mode 0600).
type UseLog struct {
	path string

	writeMu sync.Mutex
	stateMu sync.Mutex

	entries   []LogEntry
	onDisk    int
	queue     []LogEntry
	unwritten uint64
	scheduled bool

	bgWG sync.WaitGroup
}

// OpenUseLog loads up to LogKeep most recent entries from <stateDir>/gateway-log.jsonl.
func OpenUseLog(stateDir string) *UseLog {
	path := filepath.Join(stateDir, "gateway-log.jsonl")
	var all []LogEntry
	// #nosec G304 -- stateDir is hub-configured state directory.
	if data, err := os.ReadFile(path); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			var e LogEntry
			if uErr := json.Unmarshal(sc.Bytes(), &e); uErr == nil {
				all = append(all, e)
			}
		}
	}
	onDisk := len(all)
	if len(all) > LogKeep {
		all = all[len(all)-LogKeep:]
	}
	entries := make([]LogEntry, len(all))
	copy(entries, all)
	return &UseLog{
		path:    path,
		entries: entries,
		onDisk:  onDisk,
	}
}

func (l *UseLog) rememberLocked(e LogEntry) {
	l.entries = append(l.entries, e)
	if len(l.entries) > LogKeep {
		l.entries = l.entries[len(l.entries)-LogKeep:]
	}
}

// Record stores an activity entry immediately in memory and schedules an
// asynchronous write to gateway-log.jsonl.
func (l *UseLog) Record(entry LogEntry) {
	if entry.Times == 0 {
		entry.Times = 1
	}

	l.stateMu.Lock()
	folded := false
	if len(l.queue) > 0 && len(l.entries) > 0 {
		lastQ := &l.queue[len(l.queue)-1]
		lastShown := &l.entries[len(l.entries)-1]
		if lastQ.repeats(entry) && lastShown.equalCore(*lastQ) {
			if lastQ.Times < ^uint32(0) {
				lastQ.Times++
			}
			lastQ.At = entry.At
			*lastShown = *lastQ
			folded = true
		}
	}
	if !folded {
		if len(l.queue) < LogMaxQueue {
			l.queue = append(l.queue, entry)
		} else {
			l.unwritten++
		}
		l.rememberLocked(entry)
	}
	startWriter := !l.scheduled
	l.scheduled = true
	l.stateMu.Unlock()

	if startWriter {
		l.bgWG.Add(1)
		go func() {
			defer l.bgWG.Done()
			l.Flush()
		}()
	}
}

// Flush synchronously writes all queued entries to disk, compacting the file
// when line count reaches 2 * LogKeep.
func (l *UseLog) Flush() {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()

	for {
		l.stateMu.Lock()
		if len(l.queue) == 0 && l.unwritten == 0 {
			l.scheduled = false
			l.stateMu.Unlock()
			return
		}
		batch := l.queue
		l.queue = nil
		unwritten := l.unwritten
		l.unwritten = 0
		if unwritten > 0 {
			vErr := VerdictError
			note := LogEntry{
				At:      nowUnix(),
				Allowed: false,
				Reason:  fmt.Sprintf("%d uses not logged: the log fell behind", unwritten),
				Times:   1,
				Verdict: &vErr,
			}
			batch = append(batch, note)
			l.rememberLocked(note)
		}
		var rewriteAll []LogEntry
		if l.onDisk+len(batch) >= 2*LogKeep {
			rewriteAll = make([]LogEntry, len(l.entries))
			copy(rewriteAll, l.entries)
		}
		l.stateMu.Unlock()

		var writeErr error
		var written int
		if rewriteAll != nil {
			writeErr = l.rewrite(rewriteAll)
			written = len(rewriteAll)
		} else {
			writeErr = l.appendBatch(batch)
			written = len(batch)
		}

		l.stateMu.Lock()
		if writeErr != nil {
			l.unwritten += uint64(len(batch))
			l.scheduled = false
			l.stateMu.Unlock()
			return
		}
		if rewriteAll != nil {
			l.onDisk = written
		} else {
			l.onDisk += written
		}
		l.stateMu.Unlock()
	}
}

// Close waits for background flush goroutines and flushes any remaining queued entries.
func (l *UseLog) Close() {
	l.bgWG.Wait()
	l.Flush()
}

// Recent returns up to n most recent entries, newest first.
func (l *UseLog) Recent(n int) []LogEntry {
	if n <= 0 {
		return []LogEntry{}
	}
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	total := len(l.entries)
	if n > total {
		n = total
	}
	out := make([]LogEntry, 0, n)
	for i := total - 1; i >= total-n; i-- {
		out = append(out, l.entries[i])
	}
	return out
}

// Query filters entries newest first. An exact `call_...` reference ignores all other filters.
func (l *UseLog) Query(filter LogFilter) []LogEntry {
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > LogKeep {
		limit = LogKeep
	}
	q := strings.TrimSpace(filter.Q)

	l.stateMu.Lock()
	defer l.stateMu.Unlock()

	if q != "" && IsCallRef(q) {
		var out []LogEntry
		for i := len(l.entries) - 1; i >= 0 && len(out) < limit; i-- {
			if strings.EqualFold(l.entries[i].CallRef, q) {
				out = append(out, l.entries[i])
			}
		}
		return out
	}

	qLower := strings.ToLower(q)
	var out []LogEntry
	for i := len(l.entries) - 1; i >= 0 && len(out) < limit; i-- {
		e := l.entries[i]
		if filter.Server != "" && !strings.EqualFold(e.Server, filter.Server) {
			continue
		}
		if filter.Machine != "" && !strings.EqualFold(e.Machine, filter.Machine) {
			continue
		}
		if filter.Verdict != nil && e.EffectiveVerdict() != *filter.Verdict {
			continue
		}
		if qLower != "" {
			matched := strings.Contains(strings.ToLower(e.CallRef), qLower) ||
				strings.Contains(strings.ToLower(e.Server), qLower) ||
				strings.Contains(strings.ToLower(e.Tool), qLower) ||
				strings.Contains(strings.ToLower(e.Machine), qLower) ||
				strings.Contains(strings.ToLower(e.Reason), qLower)
			if !matched {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

func marshalLogLines(entries []LogEntry) ([]byte, error) {
	var buf bytes.Buffer
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

func (l *UseLog) appendBatch(batch []LogEntry) error {
	if dir := filepath.Dir(l.path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	data, err := marshalLogLines(batch)
	if err != nil {
		return err
	}
	// #nosec G304 -- l.path is <stateDir>/gateway-log.jsonl.
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, wErr := f.Write(data)
	cErr := f.Close()
	if wErr != nil {
		return wErr
	}
	return cErr
}

func (l *UseLog) rewrite(entries []LogEntry) error {
	if dir := filepath.Dir(l.path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	data, err := marshalLogLines(entries)
	if err != nil {
		return err
	}
	return safefs.WriteAtomicPath(l.path, data, 0o600)
}
