package agents

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// StoreErrorKind categorizes agent workspace StateStore failures.
type StoreErrorKind uint8

const (
	// StoreErrInvalid indicates invalid slug or SyncState validation failure.
	StoreErrInvalid StoreErrorKind = iota + 1
	// StoreErrNotFound indicates no persisted SyncState exists for the workspace.
	StoreErrNotFound
	// StoreErrFailed indicates an underlying storage failure.
	StoreErrFailed
)

// StoreError explains why a StateStore operation failed.
type StoreError struct {
	Kind    StoreErrorKind
	Slug    kernel.Slug
	Message string
}

func (e StoreError) Error() string {
	switch e.Kind {
	case StoreErrInvalid, StoreErrFailed:
		return e.Message
	case StoreErrNotFound:
		return fmt.Sprintf("agent workspace state %q not found", e.Slug)
	}
	return e.Message
}

// StateStore is the hexagonal persistence port for per-workspace SyncState.
// Sync state lives out-of-git under hub state and never stores secrets.
type StateStore interface {
	Load(slug kernel.Slug) (SyncState, bool, error)
	Save(state SyncState) error
	Delete(slug kernel.Slug) (bool, error)
	List() ([]SyncState, error)
}

// MemoryStateStore is a pure, thread-safe in-memory StateStore fake for unit
// and contract tests (mirroring internal/core/board and internal/core/cookies).
type MemoryStateStore struct {
	mu     sync.Mutex
	states map[kernel.Slug]SyncState
}

// NewMemoryStateStore returns an empty in-memory agent workspace StateStore.
func NewMemoryStateStore() *MemoryStateStore {
	return &MemoryStateStore{
		states: make(map[kernel.Slug]SyncState),
	}
}

// Load returns a defensive copy of slug's SyncState, or (zero, false, nil) if absent.
func (s *MemoryStateStore) Load(slug kernel.Slug) (SyncState, bool, error) {
	validSlug, err := kernel.NewSlug(string(slug))
	if err != nil {
		return SyncState{}, false, StoreError{Kind: StoreErrInvalid, Slug: slug, Message: err.Error()}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[validSlug]
	if !ok {
		return SyncState{}, false, nil
	}
	return cloneSyncState(st), true, nil
}

// Save validates and persists a defensive copy of state.
func (s *MemoryStateStore) Save(state SyncState) error {
	validSlug, err := kernel.NewSlug(string(state.Slug))
	if err != nil {
		return StoreError{Kind: StoreErrInvalid, Slug: state.Slug, Message: err.Error()}
	}
	if !state.Provider.Valid() {
		return StoreError{
			Kind:    StoreErrInvalid,
			Slug:    validSlug,
			Message: fmt.Sprintf("invalid provider %q", state.Provider),
		}
	}
	cp := cloneSyncState(state)
	cp.Slug = validSlug

	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[validSlug] = cp
	return nil
}

// Delete removes slug's SyncState and reports whether an entry existed.
func (s *MemoryStateStore) Delete(slug kernel.Slug) (bool, error) {
	validSlug, err := kernel.NewSlug(string(slug))
	if err != nil {
		return false, StoreError{Kind: StoreErrInvalid, Slug: slug, Message: err.Error()}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.states[validSlug]; !ok {
		return false, nil
	}
	delete(s.states, validSlug)
	return true, nil
}

// List returns defensive copies of all stored SyncStates in deterministic slug order.
func (s *MemoryStateStore) List() ([]SyncState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SyncState, 0, len(s.states))
	for _, st := range s.states {
		out = append(out, cloneSyncState(st))
	}
	slices.SortFunc(out, func(a, b SyncState) int {
		return cmp.Compare(string(a.Slug), string(b.Slug))
	})
	return out, nil
}

func cloneSyncState(st SyncState) SyncState {
	out := st
	if st.Files != nil {
		out.Files = maps.Clone(st.Files)
	} else {
		out.Files = make(map[string]FileSyncEntry)
	}
	out.Conflicts = slices.Clone(st.Conflicts)
	out.LastMigrationPaths = slices.Clone(st.LastMigrationPaths)
	return out
}

// ProviderCapabilities declares which sync directions an agent provider adapter supports.
type ProviderCapabilities struct {
	CanPull bool `json:"can_pull"`
	CanPush bool `json:"can_push"`
}

// Provider is the hexagonal adapter port implemented by external agent platform
// adapters (OpenBot, GrokBot, Muse) in Phase 1/2 outside internal/core/.
type Provider interface {
	Kind() ProviderKind
	Capabilities() ProviderCapabilities
	Fetch(ctx context.Context, cfg WorkspaceConfig, auth *kernel.SecretString) (RemoteSnapshot, error)
	Push(ctx context.Context, cfg WorkspaceConfig, auth *kernel.SecretString, files []RemoteFile) error
}

// Discoverer is the hexagonal adapter port implemented by agent platform
// adapters that can enumerate available agents (metadata and counts only,
// never prompt/memory bodies or credentials).
type Discoverer interface {
	Discover(ctx context.Context, cfg WorkspaceConfig, auth *kernel.SecretString) ([]DiscoveredAgent, error)
}
