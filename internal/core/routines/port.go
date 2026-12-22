package routines

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// StoreErrorKind categorizes routine StateStore failures.
type StoreErrorKind uint8

const (
	// StoreErrInvalid indicates an invalid source key or SyncState validation failure.
	StoreErrInvalid StoreErrorKind = iota + 1
	// StoreErrNotFound indicates no persisted SyncState exists for the source key.
	StoreErrNotFound
	// StoreErrFailed indicates an underlying storage failure.
	StoreErrFailed
)

// StoreError explains why a StateStore operation failed.
type StoreError struct {
	Kind      StoreErrorKind
	SourceKey kernel.Slug
	Message   string
}

func (e StoreError) Error() string {
	switch e.Kind {
	case StoreErrInvalid, StoreErrFailed:
		return e.Message
	case StoreErrNotFound:
		return fmt.Sprintf("routine sync state %q not found", e.SourceKey)
	}
	return e.Message
}

// StateStore is the hexagonal persistence port for per-source routine SyncState.
// Sync state lives out-of-git under hub state and never stores secrets.
type StateStore interface {
	Load(sourceKey kernel.Slug) (SyncState, bool, error)
	Save(state SyncState) error
	Delete(sourceKey kernel.Slug) (bool, error)
	List() ([]SyncState, error)
}

var _ StateStore = (*MemoryStateStore)(nil)

// MemoryStateStore is a pure, thread-safe in-memory StateStore fake for unit
// and contract tests.
type MemoryStateStore struct {
	mu     sync.Mutex
	states map[kernel.Slug]SyncState
}

// NewMemoryStateStore returns an empty in-memory routine StateStore.
func NewMemoryStateStore() *MemoryStateStore {
	return &MemoryStateStore{
		states: make(map[kernel.Slug]SyncState),
	}
}

// Load returns a defensive copy of sourceKey's SyncState, or (zero, false, nil) if absent.
func (s *MemoryStateStore) Load(sourceKey kernel.Slug) (SyncState, bool, error) {
	validKey, err := kernel.NewSlug(string(sourceKey))
	if err != nil {
		return SyncState{}, false, StoreError{Kind: StoreErrInvalid, SourceKey: sourceKey, Message: err.Error()}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[validKey]
	if !ok {
		return SyncState{}, false, nil
	}
	return cloneSyncState(st), true, nil
}

// Save validates and persists a defensive copy of state.
func (s *MemoryStateStore) Save(state SyncState) error {
	validKey, err := kernel.NewSlug(string(state.SourceKey))
	if err != nil {
		return StoreError{Kind: StoreErrInvalid, SourceKey: state.SourceKey, Message: err.Error()}
	}
	if !state.Source.Valid() {
		return StoreError{
			Kind:      StoreErrInvalid,
			SourceKey: validKey,
			Message:   fmt.Sprintf("invalid routine source %q", state.Source),
		}
	}
	cp := cloneSyncState(state)
	cp.SourceKey = validKey

	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[validKey] = cp
	return nil
}

// Delete removes sourceKey's SyncState and reports whether an entry existed.
func (s *MemoryStateStore) Delete(sourceKey kernel.Slug) (bool, error) {
	validKey, err := kernel.NewSlug(string(sourceKey))
	if err != nil {
		return false, StoreError{Kind: StoreErrInvalid, SourceKey: sourceKey, Message: err.Error()}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.states[validKey]; !ok {
		return false, nil
	}
	delete(s.states, validKey)
	return true, nil
}

// List returns defensive copies of all stored SyncStates in deterministic sourceKey order.
func (s *MemoryStateStore) List() ([]SyncState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SyncState, 0, len(s.states))
	for _, st := range s.states {
		out = append(out, cloneSyncState(st))
	}
	slices.SortFunc(out, func(a, b SyncState) int {
		return cmp.Compare(string(a.SourceKey), string(b.SourceKey))
	})
	return out, nil
}

func cloneSyncState(st SyncState) SyncState {
	out := st
	if st.Routines != nil {
		out.Routines = maps.Clone(st.Routines)
	} else {
		out.Routines = make(map[kernel.Slug]RoutineSyncEntry)
	}
	if len(st.Conflicts) > 0 {
		out.Conflicts = slices.Clone(st.Conflicts)
		slices.SortFunc(out.Conflicts, func(a, b Conflict) int {
			return cmp.Compare(string(a.Slug), string(b.Slug))
		})
	} else {
		out.Conflicts = nil
	}
	return out
}
