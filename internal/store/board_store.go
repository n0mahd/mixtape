package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	boardProjectDir         = ".t3-project"
	boardMarkdownFile       = "board.md"
	maxBoardMarkdownBytes   = 256 * 1024
	maxBoardStateBytes      = 16 << 20
	maxBoardPreviewBytes    = 4 << 20
	maxBoardPreviewsPerHost = 64
	maxBoardPreviewTotal    = 32 << 20
	maxBoardContextBytes    = board.MaxThreadContextBytes
	maxBoardContextsPerHost = 64
	maxBoardContextTotal    = 16 << 20
	maxEnvironmentIDBytes   = 256
)

// Compile-time check that *FSBoardStore satisfies board.Store.
var _ board.Store = (*FSBoardStore)(nil)

// ---------------------------------------------------------------- local project readers

// ReadProjectBoard reads and parses <repoRoot>/.t3-project/board.md, refusing
// symlinks along the path and capping size to 256 KiB. Returns (nil, nil) when missing.
func ReadProjectBoard(repoRoot string) (*board.ParsedMarkdown, error) {
	boardPath := filepath.Join(repoRoot, boardProjectDir, boardMarkdownFile)
	ok, err := checkNoSymlinksUnder(repoRoot, boardPath, false)
	if err != nil {
		return nil, errors.New("board.md path contains a symlink")
	}
	if !ok {
		return nil, nil //nolint:nilnil // missing board.md returns (nil, nil)
	}
	data, err := safefs.ReadBoundedRegular(boardPath, maxBoardMarkdownBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil //nolint:nilnil // missing board.md returns (nil, nil)
		}
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, errors.New("board.md is not valid UTF-8")
	}
	parsed := board.ParseMarkdown(string(data))
	return &parsed, nil
}

// ReadEnvironmentID reads the local T3 Code environment ID from
// <t3UserdataDir>/environment-id (or <home>/.t3/userdata/environment-id), refusing symlinks.
func ReadEnvironmentID(t3UserdataDir string) (string, error) {
	idPath := filepath.Join(t3UserdataDir, "environment-id")
	ok, err := checkNoSymlinksUnder(t3UserdataDir, idPath, false)
	if err != nil {
		return "", errors.New("environment-id path contains a symlink")
	}
	if !ok {
		return "", nil
	}
	data, err := safefs.ReadBoundedRegular(idPath, maxEnvironmentIDBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if !board.IsValidT3ID(id) {
		return "", errors.New("environment-id is invalid")
	}
	return id, nil
}

// ResolveAttachmentPath resolves a validated attachment filename inside
// <t3UserdataDir>/attachments/ while refusing traversal and symlinks.
func ResolveAttachmentPath(t3UserdataDir, file string) (string, error) {
	if _, _, ok := board.ParsePreviewFilename(file); !ok {
		return "", errors.New("invalid attachment filename")
	}
	attachDir := filepath.Join(t3UserdataDir, "attachments")
	full := filepath.Join(attachDir, file)
	ok, err := checkNoSymlinksUnder(t3UserdataDir, full, false)
	if err != nil {
		return "", errors.New("attachment path contains a symlink")
	}
	if !ok {
		return "", os.ErrNotExist
	}
	return full, nil
}

// ReadAttachmentBytes reads a bounded attachment image from <t3UserdataDir>/attachments/<file>.
func ReadAttachmentBytes(t3UserdataDir, file string) ([]byte, error) {
	full, err := ResolveAttachmentPath(t3UserdataDir, file)
	if err != nil {
		return nil, err
	}
	return safefs.ReadBoundedRegular(full, maxBoardPreviewBytes)
}

// ---------------------------------------------------------------- Hub FSBoardStore

type persistedBoardLease struct {
	MachineID string               `json:"machine_id"`
	ExpiresAt uint64               `json:"expires_at"`
	Request   *board.ActionRequest `json:"request,omitempty"`
}

type persistedBoardResult struct {
	MachineID string             `json:"machine_id"`
	Result    board.ActionResult `json:"result"`
}

type persistedBoardState struct {
	Version       uint32                           `json:"version"`
	Reports       map[string]board.MachineReport   `json:"reports"`
	Pending       map[string][]board.ActionRequest `json:"pending"`
	Claimed       map[string]persistedBoardLease   `json:"claimed"`
	RecentResults []persistedBoardResult           `json:"recent_results"`
}

// FSBoardStore is the durable filesystem implementation of board.Store persisted
// under <stateDir>/board/{state.json, previews/<machine_id>/<file>, contexts/<machine_id>/<sha256>.json}
// with 0700/0600 permissions and strict symlink refusal.
type FSBoardStore struct {
	dir        string
	statePath  string
	previewDir string
	contextDir string

	mu            sync.Mutex
	reports       map[string]board.MachineReport
	pending       map[string][]board.ActionRequest
	claimed       map[string]persistedBoardLease
	recentResults []persistedBoardResult
}

// OpenFSBoardStore opens or initializes an FSBoardStore under stateDir/board.
func OpenFSBoardStore(stateDir string) (*FSBoardStore, error) {
	dir := filepath.Join(stateDir, "board")
	previewDir := filepath.Join(dir, "previews")
	contextDir := filepath.Join(dir, "contexts")
	if err := os.MkdirAll(previewDir, 0o700); err != nil {
		return nil, board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	if ok, err := checkNoSymlinksUnder(stateDir, previewDir, false); err != nil || !ok {
		return nil, board.StoreError{Kind: board.StoreErrFailed, Message: "board store directory contains a symlink"}
	}
	if err := os.MkdirAll(contextDir, 0o700); err != nil {
		return nil, board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	if ok, err := checkNoSymlinksUnder(stateDir, contextDir, false); err != nil || !ok {
		return nil, board.StoreError{Kind: board.StoreErrFailed, Message: "board context directory contains a symlink"}
	}
	s := &FSBoardStore{
		dir:        dir,
		statePath:  filepath.Join(dir, "state.json"),
		previewDir: previewDir,
		contextDir: contextDir,
		reports:    make(map[string]board.MachineReport),
		pending:    make(map[string][]board.ActionRequest),
		claimed:    make(map[string]persistedBoardLease),
	}
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *FSBoardStore) loadLocked() error {
	data, err := safefs.ReadBoundedRegular(s.statePath, maxBoardStateBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	var st persistedBoardState
	if err := json.Unmarshal(data, &st); err != nil {
		return board.StoreError{Kind: board.StoreErrFailed, Message: fmt.Sprintf("corrupt board state.json: %v", err)}
	}
	if st.Reports != nil {
		s.reports = st.Reports
	}
	if st.Pending != nil {
		s.pending = st.Pending
	}
	if st.Claimed != nil {
		s.claimed = st.Claimed
	}
	s.recentResults = st.RecentResults
	return nil
}

func (s *FSBoardStore) saveLocked() error {
	st := persistedBoardState{
		Version:       board.SchemaVersion,
		Reports:       s.reports,
		Pending:       s.pending,
		Claimed:       s.claimed,
		RecentResults: s.recentResults,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	data = append(data, '\n')
	if err := safefs.WriteAtomicPath(s.statePath, data, 0o600); err != nil {
		return board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	return nil
}

// UpsertReport validates, sanitizes, and stores a machine's latest MachineReport,
// persisting state.json atomically and returning true if semantic content changed.
func (s *FSBoardStore) UpsertReport(report board.MachineReport) (bool, error) {
	if err := report.ValidateEnvelope(); err != nil {
		return false, board.StoreError{Kind: board.StoreErrInvalid, Message: err.Error()}
	}
	report.Sanitize()
	if err := report.Validate(); err != nil {
		return false, board.StoreError{Kind: board.StoreErrInvalid, Message: err.Error()}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.reports[report.MachineID]; ok {
		if report.CollectedAt < existing.CollectedAt {
			return false, nil
		}
		if existing.ContentEq(report) {
			existing.CollectedAt = report.CollectedAt
			s.reports[report.MachineID] = existing
			if err := s.saveLocked(); err != nil {
				return false, err
			}
			return false, nil
		}
	}
	s.reports[report.MachineID] = deepCopyReport(report)
	if err := s.saveLocked(); err != nil {
		return false, err
	}
	return true, nil
}

// GetReport returns a defensive copy of machineID's latest report.
func (s *FSBoardStore) GetReport(machineID string) (*board.MachineReport, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reports[machineID]
	if !ok {
		return nil, false
	}
	cp := deepCopyReport(r)
	return &cp, true
}

// ListReports returns all stored machine reports in deterministic machine_id order.
func (s *FSBoardStore) ListReports() []board.MachineReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.reports))
	for id := range s.reports {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]board.MachineReport, 0, len(ids))
	for _, id := range ids {
		out = append(out, deepCopyReport(s.reports[id]))
	}
	return out
}

// RemoveMachine removes all state and cached preview images for machineID.
func (s *FSBoardStore) RemoveMachine(machineID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := false
	if _, ok := s.reports[machineID]; ok {
		delete(s.reports, machineID)
		removed = true
	}
	if q, ok := s.pending[machineID]; ok {
		delete(s.pending, machineID)
		if len(q) > 0 {
			removed = true
		}
	}
	for id, lease := range s.claimed {
		if lease.MachineID == machineID {
			delete(s.claimed, id)
			removed = true
		}
	}
	kept := s.recentResults[:0]
	for _, rec := range s.recentResults {
		if rec.MachineID == machineID {
			removed = true
			continue
		}
		kept = append(kept, rec)
	}
	s.recentResults = kept
	if board.IsValidMachineID(machineID) {
		pDir := filepath.Join(s.previewDir, machineID)
		if _, err := os.Lstat(pDir); err == nil {
			removeSealedQuiet(pDir)
			removed = true
		}
		cDir := filepath.Join(s.contextDir, machineID)
		if _, err := os.Lstat(cDir); err == nil {
			removeSealedQuiet(cDir)
			removed = true
		}
	}
	if removed {
		if err := s.saveLocked(); err != nil {
			return removed
		}
	}
	return removed
}

// EnqueueAction queues a validated ActionRequest and persists state.json.
func (s *FSBoardStore) EnqueueAction(req board.ActionRequest) error {
	if err := req.Validate(); err != nil {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: err.Error()}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for id, lease := range s.claimed {
		if lease.ExpiresAt <= req.CreatedAt {
			delete(s.claimed, id)
		}
	}
	for mid, q := range s.pending {
		live := q[:0]
		for _, existing := range q {
			if existing.ExpiresAt > req.CreatedAt {
				live = append(live, existing)
			}
		}
		s.pending[mid] = live
	}

	if _, ok := s.claimed[req.ID]; ok {
		return board.StoreError{Kind: board.StoreErrConflict, ActionID: req.ID}
	}
	for _, q := range s.pending {
		for _, existing := range q {
			if existing.ID == req.ID {
				return board.StoreError{Kind: board.StoreErrConflict, ActionID: req.ID}
			}
		}
	}
	for _, rec := range s.recentResults {
		if rec.Result.ID == req.ID {
			return board.StoreError{Kind: board.StoreErrConflict, ActionID: req.ID}
		}
	}

	queue := s.pending[req.TargetMachineID]
	if len(queue) >= board.MaxPendingActionsPerMachine {
		return board.StoreError{Kind: board.StoreErrQueueFull, MachineID: req.TargetMachineID}
	}
	s.pending[req.TargetMachineID] = append(queue, req)
	return s.saveLocked()
}

// ClaimActions claims up to MaxClaimedActionsPerMachine unexpired pending actions for machineID.
func (s *FSBoardStore) ClaimActions(machineID string, now uint64) []board.ActionRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for id, lease := range s.claimed {
		if lease.ExpiresAt <= now {
			delete(s.claimed, id)
			changed = true
		}
	}
	queue, ok := s.pending[machineID]
	if !ok {
		if changed {
			if err := s.saveLocked(); err != nil {
				return []board.ActionRequest{}
			}
		}
		return []board.ActionRequest{}
	}
	delete(s.pending, machineID)
	changed = true

	activeClaims := 0
	for _, lease := range s.claimed {
		if lease.MachineID == machineID {
			activeClaims++
		}
	}
	remainingSlots := max(board.MaxClaimedActionsPerMachine-activeClaims, 0)

	live := make([]board.ActionRequest, 0)
	var deferred []board.ActionRequest
	for _, req := range queue {
		if req.ExpiresAt <= now {
			continue
		}
		if remainingSlots > 0 {
			reqCopy := req
			s.claimed[req.ID] = persistedBoardLease{MachineID: machineID, ExpiresAt: req.ExpiresAt, Request: &reqCopy}
			live = append(live, req)
			remainingSlots--
		} else {
			deferred = append(deferred, req)
		}
	}
	if len(deferred) > 0 {
		s.pending[machineID] = deferred
	}
	if changed {
		if err := s.saveLocked(); err != nil {
			return live
		}
	}
	return live
}

// RecordActionResult records the outcome of an actively claimed action for machineID.
func (s *FSBoardStore) RecordActionResult(machineID string, result board.ActionResult) error {
	if !board.IsValidMachineID(machineID) {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid machine_id"}
	}
	if !board.IsValidT3ID(result.ID) {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid action id"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for id, lease := range s.claimed {
		if lease.MachineID == machineID && lease.ExpiresAt <= result.FinishedAt {
			delete(s.claimed, id)
		}
	}
	lease, ok := s.claimed[result.ID]
	if !ok || lease.MachineID != machineID || lease.ExpiresAt <= result.FinishedAt {
		return board.StoreError{Kind: board.StoreErrNotClaimed, ActionID: result.ID, MachineID: machineID}
	}
	delete(s.claimed, result.ID)
	result.Sanitize()
	s.recentResults = append([]persistedBoardResult{{MachineID: machineID, Result: result}}, s.recentResults...)
	if len(s.recentResults) > board.MaxRecentResults {
		s.recentResults = s.recentResults[:board.MaxRecentResults]
	}
	return s.saveLocked()
}

// ListRecentResults returns up to limit most recent ActionResult entries, newest first.
func (s *FSBoardStore) ListRecentResults(limit int) []board.ActionResult {
	if limit <= 0 {
		return []board.ActionResult{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := min(limit, len(s.recentResults))
	out := make([]board.ActionResult, 0, n)
	for i := range n {
		out = append(out, s.recentResults[i].Result)
	}
	return out
}

// ListActions prunes expired pending/claimed actions as of now and returns
// pending, claimed, and recent action results, optionally filtered to machineID.
func (s *FSBoardStore) ListActions(machineID string, now uint64, recentLimit int) board.ActionsSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	changed := false
	for id, lease := range s.claimed {
		if lease.ExpiresAt <= now {
			delete(s.claimed, id)
			changed = true
		}
	}
	for mid, q := range s.pending {
		live := make([]board.ActionRequest, 0, len(q))
		for _, existing := range q {
			if existing.ExpiresAt > now {
				live = append(live, existing)
			} else {
				changed = true
			}
		}
		if len(live) == 0 {
			if len(q) > 0 {
				changed = true
			}
			delete(s.pending, mid)
		} else {
			s.pending[mid] = live
		}
	}
	if changed {
		if err := s.saveLocked(); err != nil {
			_ = err
		}
	}

	pending := make([]board.ActionRequest, 0)
	if machineID != "" {
		pending = append(pending, s.pending[machineID]...)
	} else {
		mids := make([]string, 0, len(s.pending))
		for mid := range s.pending {
			mids = append(mids, mid)
		}
		slices.Sort(mids)
		for _, mid := range mids {
			pending = append(pending, s.pending[mid]...)
		}
	}

	claimed := make([]board.ActionRequest, 0)
	for _, lease := range s.claimed {
		if machineID != "" && lease.MachineID != machineID {
			continue
		}
		if lease.Request == nil || lease.Request.Action.Value == nil {
			continue
		}
		claimed = append(claimed, *lease.Request)
	}
	slices.SortFunc(claimed, func(a, b board.ActionRequest) int {
		if a.TargetMachineID != b.TargetMachineID {
			if a.TargetMachineID < b.TargetMachineID {
				return -1
			}
			return 1
		}
		if a.CreatedAt != b.CreatedAt {
			if a.CreatedAt < b.CreatedAt {
				return -1
			}
			return 1
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})

	recent := make([]board.ActionResult, 0)
	if recentLimit > 0 {
		for _, rec := range s.recentResults {
			if machineID != "" && rec.MachineID != machineID {
				continue
			}
			recent = append(recent, rec.Result)
			if len(recent) >= recentLimit {
				break
			}
		}
	}

	return (board.ActionsSnapshot{
		Pending:       pending,
		Claimed:       claimed,
		RecentResults: recent,
	}).Redacted()
}

// StorePreview verifies expectedSHA256 (when non-empty), enforces per-machine 64-file
// and 32 MiB preview caps, and atomically writes <state>/board/previews/<machineID>/<file>
// at mode 0600 (refusing symlinks).
func (s *FSBoardStore) StorePreview(machineID, file string, data []byte, expectedSHA256 string) error {
	if !board.IsValidMachineID(machineID) {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid machine_id"}
	}
	if _, _, ok := board.ParsePreviewFilename(file); !ok {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid preview filename"}
	}
	if uint64(len(data)) > maxBoardPreviewBytes {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "preview image exceeds 4 MiB limit"}
	}
	if expectedSHA256 != "" {
		sum := sha256.Sum256(data)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), expectedSHA256) {
			return board.StoreError{Kind: board.StoreErrInvalid, Message: "preview SHA-256 mismatch"}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	mDir := filepath.Join(s.previewDir, machineID)
	if err := os.MkdirAll(mDir, 0o700); err != nil {
		return board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	dst := filepath.Join(mDir, file)
	if ok, err := checkNoSymlinksUnder(s.dir, dst, true); err != nil || !ok {
		return board.StoreError{Kind: board.StoreErrFailed, Message: "preview path contains a symlink"}
	}
	if err := safefs.WriteAtomicPath(dst, data, 0o600); err != nil {
		return board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	s.enforceFileCapsLocked(mDir, maxBoardPreviewsPerHost, maxBoardPreviewTotal)
	return nil
}

// HasPreview reports whether <state>/board/previews/<machineID>/<file> exists as a regular file.
func (s *FSBoardStore) HasPreview(machineID, file string) bool {
	if !board.IsValidMachineID(machineID) {
		return false
	}
	if _, _, ok := board.ParsePreviewFilename(file); !ok {
		return false
	}
	full := filepath.Join(s.previewDir, machineID, file)
	ok, err := checkNoSymlinksUnder(s.dir, full, false)
	if err != nil || !ok {
		return false
	}
	fi, err := os.Lstat(full)
	if err != nil || fi == nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular()
}

// ReadPreview reads a stored preview image, refusing symlinks and traversal.
func (s *FSBoardStore) ReadPreview(machineID, file string) ([]byte, error) {
	if !board.IsValidMachineID(machineID) {
		return nil, board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid machine_id"}
	}
	if _, _, ok := board.ParsePreviewFilename(file); !ok {
		return nil, board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid preview filename"}
	}
	full := filepath.Join(s.previewDir, machineID, file)
	ok, err := checkNoSymlinksUnder(s.dir, full, false)
	if err != nil {
		return nil, board.StoreError{Kind: board.StoreErrFailed, Message: "preview path contains a symlink"}
	}
	if !ok {
		return nil, os.ErrNotExist
	}
	return safefs.ReadBoundedRegular(full, maxBoardPreviewBytes)
}

// StoreContext verifies machineID, sha256Hex, SHA-256 content match, and ThreadContext
// validity, then atomically writes <state>/board/contexts/<machineID>/<sha256>.json at
// mode 0600 (refusing symlinks) and enforces per-machine 64-file and 16 MiB caps.
func (s *FSBoardStore) StoreContext(machineID, sha256Hex string, data []byte) error {
	if !board.IsValidMachineID(machineID) {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid machine_id"}
	}
	if !board.IsValidSHA256Hex(sha256Hex) {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid context sha256"}
	}
	if len(data) == 0 || len(data) > maxBoardContextBytes {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "thread context exceeds 128 KiB limit"}
	}
	shaLower := strings.ToLower(sha256Hex)
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != shaLower {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "context SHA-256 mismatch"}
	}
	var ctx board.ThreadContext
	if err := json.Unmarshal(data, &ctx); err != nil {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid thread context JSON"}
	}
	if err := ctx.Validate(); err != nil {
		return board.StoreError{Kind: board.StoreErrInvalid, Message: err.Error()}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	mDir := filepath.Join(s.contextDir, machineID)
	if err := os.MkdirAll(mDir, 0o700); err != nil {
		return board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	dst := filepath.Join(mDir, shaLower+".json")
	if ok, err := checkNoSymlinksUnder(s.dir, dst, true); err != nil || !ok {
		return board.StoreError{Kind: board.StoreErrFailed, Message: "context path contains a symlink"}
	}
	if err := safefs.WriteAtomicPath(dst, data, 0o600); err != nil {
		return board.StoreError{Kind: board.StoreErrFailed, Message: err.Error()}
	}
	s.enforceFileCapsLocked(mDir, maxBoardContextsPerHost, maxBoardContextTotal)
	return nil
}

// HasContext reports whether <state>/board/contexts/<machineID>/<sha256>.json exists as a regular file.
func (s *FSBoardStore) HasContext(machineID, sha256Hex string) bool {
	if !board.IsValidMachineID(machineID) || !board.IsValidSHA256Hex(sha256Hex) {
		return false
	}
	full := filepath.Join(s.contextDir, machineID, strings.ToLower(sha256Hex)+".json")
	ok, err := checkNoSymlinksUnder(s.dir, full, false)
	if err != nil || !ok {
		return false
	}
	fi, err := os.Lstat(full)
	if err != nil || fi == nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular()
}

// ReadContext reads and validates a stored ThreadContext blob, refusing symlinks and traversal.
func (s *FSBoardStore) ReadContext(machineID, sha256Hex string) (*board.ThreadContext, error) {
	if !board.IsValidMachineID(machineID) {
		return nil, board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid machine_id"}
	}
	if !board.IsValidSHA256Hex(sha256Hex) {
		return nil, board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid context sha256"}
	}
	full := filepath.Join(s.contextDir, machineID, strings.ToLower(sha256Hex)+".json")
	ok, err := checkNoSymlinksUnder(s.dir, full, false)
	if err != nil {
		return nil, board.StoreError{Kind: board.StoreErrFailed, Message: "context path contains a symlink"}
	}
	if !ok {
		return nil, os.ErrNotExist
	}
	data, err := safefs.ReadBoundedRegular(full, maxBoardContextBytes)
	if err != nil {
		return nil, err
	}
	var ctx board.ThreadContext
	if err := json.Unmarshal(data, &ctx); err != nil {
		return nil, board.StoreError{Kind: board.StoreErrInvalid, Message: "invalid thread context JSON"}
	}
	if err := ctx.Validate(); err != nil {
		return nil, board.StoreError{Kind: board.StoreErrInvalid, Message: err.Error()}
	}
	return &ctx, nil
}

func (s *FSBoardStore) enforceFileCapsLocked(machineDir string, maxFiles int, maxTotal uint64) {
	entries, err := os.ReadDir(machineDir)
	if err != nil {
		return
	}
	type fileInfo struct {
		path  string
		size  uint64
		mtime int64
	}
	files := make([]fileInfo, 0, len(entries))
	var total uint64
	for _, e := range entries {
		if isTempName(e.Name()) {
			continue
		}
		full := filepath.Join(machineDir, e.Name())
		fi, err := os.Lstat(full)
		if err != nil || fi == nil || !fi.Mode().IsRegular() || fi.Size() < 0 {
			continue
		}
		sz := uint64(fi.Size()) // #nosec G115 -- non-negative checked above
		files = append(files, fileInfo{path: full, size: sz, mtime: fi.ModTime().UnixNano()})
		total += sz
	}
	// Evict oldest files first when exceeding per-machine file count or total byte cap.
	sort.Slice(files, func(i, j int) bool {
		if files[i].mtime != files[j].mtime {
			return files[i].mtime < files[j].mtime
		}
		return files[i].path < files[j].path
	})
	for len(files) > 0 && (len(files) > maxFiles || total > maxTotal) {
		victim := files[0]
		files = files[1:]
		if err := os.Remove(victim.path); err == nil {
			if total >= victim.size {
				total -= victim.size
			} else {
				total = 0
			}
		}
	}
}

func deepCopyReport(r board.MachineReport) board.MachineReport {
	raw, err := json.Marshal(r)
	if err != nil {
		return r
	}
	var cp board.MachineReport
	if err := json.Unmarshal(raw, &cp); err != nil {
		return r
	}
	return cp
}
