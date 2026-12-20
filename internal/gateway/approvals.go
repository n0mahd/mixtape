//go:build unix

package gateway

import (
	"errors"
	"slices"
	"sync"
)

const (
	// ApprovalTTLSecs is the 15-minute lifetime of a pending tool approval request.
	ApprovalTTLSecs uint64 = 15 * 60
	// maxPendingApprovals caps in-memory approval requests so callers cannot exhaust RAM.
	maxPendingApprovals = 256
)

// ApprovalState tracks the lifecycle of one human tool-approval request.
type ApprovalState string

const (
	// ApprovalPending means the request is awaiting owner review on the hub.
	ApprovalPending ApprovalState = "pending"
	// ApprovalApproved means the owner approved execution (not yet resumed).
	ApprovalApproved ApprovalState = "approved"
	// ApprovalDeclined means the owner declined execution.
	ApprovalDeclined ApprovalState = "declined"
	// ApprovalConsumed means the originating machine already resumed this approval once.
	ApprovalConsumed ApprovalState = "consumed"
)

// Label returns a human-readable label for the approval state.
func (s ApprovalState) Label() string {
	switch s {
	case ApprovalPending:
		return "Waiting for review"
	case ApprovalApproved:
		return "Approved"
	case ApprovalDeclined:
		return "Declined"
	case ApprovalConsumed:
		return "Completed"
	}
	return "Waiting for review"
}

// PendingApproval represents a single in-memory paused tool invocation.
type PendingApproval struct {
	ID        string        `json:"id"`
	CallRef   string        `json:"call_ref"`
	Machine   string        `json:"machine"`
	Server    string        `json:"server"`
	Tool      string        `json:"tool"`
	Arguments any           `json:"arguments"`
	CreatedAt uint64        `json:"created_at"`
	ExpiresAt uint64        `json:"expires_at"`
	State     ApprovalState `json:"state"`
	DecidedAt *uint64       `json:"decided_at"`
}

// Sentinel errors returned when resuming an approval request.
var (
	ErrApprovalNotFound        = errors.New("no approval request with that ID (it may have expired)")
	ErrApprovalWrongMachine    = errors.New("that approval request belongs to another machine")
	ErrApprovalExpired         = errors.New("that approval request expired before it was resumed")
	ErrApprovalStillPending    = errors.New("that tool call is still waiting for owner approval on the hub")
	ErrApprovalDeclined        = errors.New("the owner declined that tool call")
	ErrApprovalAlreadyConsumed = errors.New("that approval was already used")
	ErrApprovalNotFoundDecide  = errors.New("that approval request wasn't found or has expired")
	ErrApprovalAlreadyAnswered = errors.New("that approval request was already answered")
)

// ApprovalStore holds in-memory tool call approval requests (never written to disk).
type ApprovalStore struct {
	mu    sync.Mutex
	items map[string]PendingApproval
}

// NewApprovalStore creates an empty ApprovalStore.
func NewApprovalStore() *ApprovalStore {
	return &ApprovalStore{
		items: make(map[string]PendingApproval),
	}
}

func (s *ApprovalStore) pruneLocked(now uint64) {
	if s.items == nil {
		s.items = make(map[string]PendingApproval)
	}
	for k, v := range s.items {
		if v.ExpiresAt <= now {
			delete(s.items, k)
		}
	}
	for len(s.items) >= maxPendingApprovals {
		var oldestKey string
		var oldestTime uint64
		first := true
		for k, v := range s.items {
			if first || v.CreatedAt < oldestTime {
				oldestKey = k
				oldestTime = v.CreatedAt
				first = false
			}
		}
		if first {
			break
		}
		delete(s.items, oldestKey)
	}
}

// Create stores a new pending approval request with a 15-minute TTL.
func (s *ApprovalStore) Create(callRef, machine, server, tool string, arguments any) PendingApproval {
	now := nowUnix()
	item := PendingApproval{
		ID:        randomCrockford("apr_", 16),
		CallRef:   callRef,
		Machine:   CleanText(machine, 64),
		Server:    CleanText(server, 64),
		Tool:      CleanText(tool, 128),
		Arguments: arguments,
		CreatedAt: now,
		ExpiresAt: now + ApprovalTTLSecs,
		State:     ApprovalPending,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	s.items[item.ID] = item
	return item
}

// Get returns the approval request by ID if present and unexpired.
func (s *ApprovalStore) Get(id string) (PendingApproval, bool) {
	now := nowUnix()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	item, ok := s.items[id]
	return item, ok
}

// ListPending returns all currently pending unexpired approval requests, newest first.
func (s *ApprovalStore) ListPending() []PendingApproval {
	now := nowUnix()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	var out []PendingApproval
	for _, v := range s.items {
		if v.State == ApprovalPending {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b PendingApproval) int {
		if a.CreatedAt > b.CreatedAt {
			return -1
		}
		if a.CreatedAt < b.CreatedAt {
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
	return out
}

// Decide marks a pending approval request as Approved or Declined.
func (s *ApprovalStore) Decide(id string, approve bool) (PendingApproval, error) {
	now := nowUnix()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	item, ok := s.items[id]
	if !ok {
		return PendingApproval{}, ErrApprovalNotFoundDecide
	}
	if item.State != ApprovalPending {
		return PendingApproval{}, ErrApprovalAlreadyAnswered
	}
	if approve {
		item.State = ApprovalApproved
	} else {
		item.State = ApprovalDeclined
	}
	decided := now
	item.DecidedAt = &decided
	s.items[id] = item
	return item, nil
}

// ConsumeForMachine atomically marks an Approved request as Consumed for its
// originating machine so each approval can be executed at most once.
func (s *ApprovalStore) ConsumeForMachine(id, machine string) (PendingApproval, error) {
	now := nowUnix()
	machine = CleanText(machine, 64)
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok {
		return PendingApproval{}, ErrApprovalNotFound
	}
	if item.Machine != machine {
		return PendingApproval{}, ErrApprovalWrongMachine
	}
	if item.ExpiresAt <= now {
		delete(s.items, id)
		return PendingApproval{}, ErrApprovalExpired
	}
	switch item.State {
	case ApprovalPending:
		return PendingApproval{}, ErrApprovalStillPending
	case ApprovalDeclined:
		return PendingApproval{}, ErrApprovalDeclined
	case ApprovalConsumed:
		return PendingApproval{}, ErrApprovalAlreadyConsumed
	case ApprovalApproved:
		item.State = ApprovalConsumed
		s.items[id] = item
		return item, nil
	}
	return PendingApproval{}, ErrApprovalNotFound
}
