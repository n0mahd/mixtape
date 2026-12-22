package board

import (
	"fmt"
	"slices"
	"sync"
)

// StoreErrorKind categorizes Live Work Board store failures.
type StoreErrorKind uint8

const (
	// StoreErrInvalid indicates domain or schema validation failure.
	StoreErrInvalid StoreErrorKind = iota + 1
	// StoreErrConflict indicates a duplicate action ID.
	StoreErrConflict
	// StoreErrQueueFull indicates the machine's pending action queue is at capacity.
	StoreErrQueueFull
	// StoreErrNotClaimed indicates the action was not actively claimed by this machine.
	StoreErrNotClaimed
	// StoreErrFailed indicates an underlying storage failure.
	StoreErrFailed
)

// StoreError explains why a Store operation was refused or failed.
type StoreError struct {
	Kind      StoreErrorKind
	Message   string
	ActionID  string
	MachineID string
}

func (e StoreError) Error() string {
	switch e.Kind {
	case StoreErrInvalid, StoreErrFailed:
		return e.Message
	case StoreErrConflict:
		return fmt.Sprintf("action `%s` already exists", e.ActionID)
	case StoreErrQueueFull:
		return fmt.Sprintf("action queue for machine `%s` is full", e.MachineID)
	case StoreErrNotClaimed:
		return fmt.Sprintf("action `%s` is not claimed by machine `%s`", e.ActionID, e.MachineID)
	}
	return e.Message
}

// Store is the hexagonal Live Work Board persistence and action-lease port
// (mirroring crates/mixtape-core/src/board/port.rs::BoardStore).
type Store interface {
	UpsertReport(report MachineReport) (bool, error)
	GetReport(machineID string) (*MachineReport, bool)
	ListReports() []MachineReport
	RemoveMachine(machineID string) bool
	EnqueueAction(req ActionRequest) error
	ClaimActions(machineID string, now uint64) []ActionRequest
	RecordActionResult(machineID string, result ActionResult) error
	ListRecentResults(limit int) []ActionResult
	ListActions(machineID string, now uint64, recentLimit int) ActionsSnapshot
}

type claimedLease struct {
	machineID string
	expiresAt uint64
	request   ActionRequest
}

type resultRecord struct {
	machineID string
	result    ActionResult
}

// MemoryStore is a pure, thread-safe in-memory Store fake for unit and contract tests.
type MemoryStore struct {
	mu            sync.Mutex
	reports       map[string]MachineReport
	pending       map[string][]ActionRequest
	claimed       map[string]claimedLease
	recentResults []resultRecord // newest at index 0
}

// NewMemoryStore creates an empty in-memory Live Work Board store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		reports: make(map[string]MachineReport),
		pending: make(map[string][]ActionRequest),
		claimed: make(map[string]claimedLease),
	}
}

// UpsertReport stores or updates a machine's latest MachineReport, returning true
// when semantic content changed and false when deduplicated or stale.
func (s *MemoryStore) UpsertReport(report MachineReport) (bool, error) {
	if err := report.ValidateEnvelope(); err != nil {
		return false, StoreError{Kind: StoreErrInvalid, Message: err.Error()}
	}
	report.Sanitize()
	if err := report.Validate(); err != nil {
		return false, StoreError{Kind: StoreErrInvalid, Message: err.Error()}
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
			return false, nil
		}
	}
	s.reports[report.MachineID] = cloneReport(report)
	return true, nil
}

// GetReport returns a defensive copy of machineID's latest report, if any.
func (s *MemoryStore) GetReport(machineID string) (*MachineReport, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reports[machineID]
	if !ok {
		return nil, false
	}
	cp := cloneReport(r)
	return &cp, true
}

// ListReports returns all stored machine reports in deterministic machine_id order.
func (s *MemoryStore) ListReports() []MachineReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.reports))
	for id := range s.reports {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]MachineReport, 0, len(ids))
	for _, id := range ids {
		out = append(out, cloneReport(s.reports[id]))
	}
	return out
}

// RemoveMachine purges all reports, pending/claimed actions, and recent results for machineID.
func (s *MemoryStore) RemoveMachine(machineID string) bool {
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
		if lease.machineID == machineID {
			delete(s.claimed, id)
			removed = true
		}
	}
	kept := s.recentResults[:0]
	for _, rec := range s.recentResults {
		if rec.machineID == machineID {
			removed = true
			continue
		}
		kept = append(kept, rec)
	}
	s.recentResults = kept
	return removed
}

// EnqueueAction queues a validated ActionRequest after pruning expired leases/actions.
func (s *MemoryStore) EnqueueAction(req ActionRequest) error {
	if err := req.Validate(); err != nil {
		return StoreError{Kind: StoreErrInvalid, Message: err.Error()}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for id, lease := range s.claimed {
		if lease.expiresAt <= req.CreatedAt {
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
		return StoreError{Kind: StoreErrConflict, ActionID: req.ID}
	}
	for _, q := range s.pending {
		for _, existing := range q {
			if existing.ID == req.ID {
				return StoreError{Kind: StoreErrConflict, ActionID: req.ID}
			}
		}
	}
	for _, rec := range s.recentResults {
		if rec.result.ID == req.ID {
			return StoreError{Kind: StoreErrConflict, ActionID: req.ID}
		}
	}

	queue := s.pending[req.TargetMachineID]
	if len(queue) >= MaxPendingActionsPerMachine {
		return StoreError{Kind: StoreErrQueueFull, MachineID: req.TargetMachineID}
	}
	s.pending[req.TargetMachineID] = append(queue, req)
	return nil
}

// ClaimActions claims up to MaxClaimedActionsPerMachine unexpired pending actions for machineID.
func (s *MemoryStore) ClaimActions(machineID string, now uint64) []ActionRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, lease := range s.claimed {
		if lease.expiresAt <= now {
			delete(s.claimed, id)
		}
	}
	queue, ok := s.pending[machineID]
	if !ok {
		return []ActionRequest{}
	}
	delete(s.pending, machineID)

	activeClaims := 0
	for _, lease := range s.claimed {
		if lease.machineID == machineID {
			activeClaims++
		}
	}
	remainingSlots := max(MaxClaimedActionsPerMachine-activeClaims, 0)

	live := make([]ActionRequest, 0)
	var deferred []ActionRequest
	for _, req := range queue {
		if req.ExpiresAt <= now {
			continue
		}
		if remainingSlots > 0 {
			s.claimed[req.ID] = claimedLease{machineID: machineID, expiresAt: req.ExpiresAt, request: req}
			live = append(live, req)
			remainingSlots--
		} else {
			deferred = append(deferred, req)
		}
	}
	if len(deferred) > 0 {
		s.pending[machineID] = deferred
	}
	return live
}

// RecordActionResult records the outcome for an actively claimed, unexpired action belonging
// to machineID, scoping lease pruning strictly to machineID.
func (s *MemoryStore) RecordActionResult(machineID string, result ActionResult) error {
	if !IsValidMachineID(machineID) {
		return StoreError{Kind: StoreErrInvalid, Message: "invalid machine_id"}
	}
	if !IsValidT3ID(result.ID) {
		return StoreError{Kind: StoreErrInvalid, Message: "invalid action id"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for id, lease := range s.claimed {
		if lease.machineID == machineID && lease.expiresAt <= result.FinishedAt {
			delete(s.claimed, id)
		}
	}
	lease, ok := s.claimed[result.ID]
	if !ok || lease.machineID != machineID || lease.expiresAt <= result.FinishedAt {
		return StoreError{Kind: StoreErrNotClaimed, ActionID: result.ID, MachineID: machineID}
	}
	delete(s.claimed, result.ID)
	result.Sanitize()
	s.recentResults = append([]resultRecord{{machineID: machineID, result: result}}, s.recentResults...)
	if len(s.recentResults) > MaxRecentResults {
		s.recentResults = s.recentResults[:MaxRecentResults]
	}
	return nil
}

// ListRecentResults returns up to limit most recent sanitized ActionResult entries, newest first.
func (s *MemoryStore) ListRecentResults(limit int) []ActionResult {
	if limit <= 0 {
		return []ActionResult{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := min(limit, len(s.recentResults))
	out := make([]ActionResult, 0, n)
	for i := range n {
		out = append(out, s.recentResults[i].result)
	}
	return out
}

// ListActions prunes expired pending/claimed actions as of now and returns
// pending, claimed, and recent action results, optionally filtered to machineID.
func (s *MemoryStore) ListActions(machineID string, now uint64, recentLimit int) ActionsSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	for id, lease := range s.claimed {
		if lease.expiresAt <= now {
			delete(s.claimed, id)
		}
	}
	for mid, q := range s.pending {
		live := q[:0]
		for _, existing := range q {
			if existing.ExpiresAt > now {
				live = append(live, existing)
			}
		}
		if len(live) == 0 {
			delete(s.pending, mid)
		} else {
			s.pending[mid] = live
		}
	}

	pending := make([]ActionRequest, 0)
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

	claimed := make([]ActionRequest, 0)
	for _, lease := range s.claimed {
		if machineID != "" && lease.machineID != machineID {
			continue
		}
		if lease.request.Action.Value == nil {
			continue
		}
		claimed = append(claimed, lease.request)
	}
	slices.SortFunc(claimed, compareActionRequests)

	recent := make([]ActionResult, 0)
	if recentLimit > 0 {
		for _, rec := range s.recentResults {
			if machineID != "" && rec.machineID != machineID {
				continue
			}
			recent = append(recent, rec.result)
			if len(recent) >= recentLimit {
				break
			}
		}
	}

	return (ActionsSnapshot{
		Pending:       pending,
		Claimed:       claimed,
		RecentResults: recent,
	}).Redacted()
}

func compareActionRequests(a, b ActionRequest) int {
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
}
