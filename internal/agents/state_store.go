//go:build unix

// Package agents provides Mixtape's I/O adapters for external agent workspaces:
// symlink-safe out-of-git SyncState persistence (<stateDir>/agents/<slug>.json)
// and read-only provider collectors (OpenBot SQLite + workspace reader).
package agents

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	agentStateSubdir  = "agents"
	maxStateFileBytes = 4 * 1024 * 1024
)

var _ coreagents.StateStore = (*FileStateStore)(nil)

// FileStateStore persists per-workspace SyncState JSON files under
// <stateDir>/agents/<slug>.json using 0700 directories, 0600 atomic writes,
// strict symlink refusal, and slug validation.
type FileStateStore struct {
	dir string
	mu  sync.Mutex
}

// OpenFileStateStore prepares <stateDir>/agents with mode 0700 (refusing any
// symlinked ancestors or target) and returns a thread-safe FileStateStore.
func OpenFileStateStore(stateDir string) (*FileStateStore, error) {
	if strings.TrimSpace(stateDir) == "" || strings.ContainsRune(stateDir, 0) {
		return nil, coreagents.StoreError{
			Kind:    coreagents.StoreErrInvalid,
			Message: "state directory path cannot be empty",
		}
	}
	dir := filepath.Join(filepath.Clean(stateDir), agentStateSubdir)
	if err := ensurePrivateStateDir(dir); err != nil {
		return nil, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Message: fmt.Sprintf("cannot prepare agent state directory: %s", err),
		}
	}
	return &FileStateStore{dir: dir}, nil
}

// Dir returns the directory holding persisted agent sync state JSON files.
func (s *FileStateStore) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// Load reads and validates the persisted SyncState for slug, returning
// (zero, false, nil) when no state file exists yet.
func (s *FileStateStore) Load(slug kernel.Slug) (coreagents.SyncState, bool, error) {
	validSlug, err := kernel.NewSlug(string(slug))
	if err != nil {
		return coreagents.SyncState{}, false, coreagents.StoreError{
			Kind:    coreagents.StoreErrInvalid,
			Slug:    slug,
			Message: err.Error(),
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	root, openErr := safefs.OpenRootNoSymlinkAncestors(s.dir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return coreagents.SyncState{}, false, nil
		}
		return coreagents.SyncState{}, false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot open agent state directory: %s", openErr),
		}
	}
	defer closeQuiet(root)

	st, exists, readErr := readStateFromRoot(root, validSlug)
	if readErr != nil {
		return coreagents.SyncState{}, false, readErr
	}
	return st, exists, nil
}

// Save validates and atomically persists state to <stateDir>/agents/<slug>.json
// with mode 0600, refusing symlinks along every path component.
func (s *FileStateStore) Save(state coreagents.SyncState) error {
	validSlug, err := kernel.NewSlug(string(state.Slug))
	if err != nil {
		return coreagents.StoreError{
			Kind:    coreagents.StoreErrInvalid,
			Slug:    state.Slug,
			Message: err.Error(),
		}
	}
	if !state.Provider.Valid() {
		return coreagents.StoreError{
			Kind:    coreagents.StoreErrInvalid,
			Slug:    validSlug,
			Message: fmt.Sprintf("invalid provider %q", state.Provider),
		}
	}

	cp := cloneSyncStateForDisk(state, validSlug)
	data, mErr := json.MarshalIndent(cp, "", "  ")
	if mErr != nil {
		return coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot encode agent state: %s", mErr),
		}
	}
	data = append(data, '\n')
	if len(data) > maxStateFileBytes {
		return coreagents.StoreError{
			Kind:    coreagents.StoreErrInvalid,
			Slug:    validSlug,
			Message: fmt.Sprintf("agent state exceeds %d byte limit", maxStateFileBytes),
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if dirErr := ensurePrivateStateDir(s.dir); dirErr != nil {
		return coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot prepare agent state directory: %s", dirErr),
		}
	}
	root, openErr := safefs.OpenRootNoSymlinkAncestors(s.dir)
	if openErr != nil {
		return coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot open agent state directory: %s", openErr),
		}
	}
	defer closeQuiet(root)

	filename := string(validSlug) + ".json"
	if linfo, lErr := root.Lstat(filename); lErr == nil {
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return coreagents.StoreError{
				Kind:    coreagents.StoreErrFailed,
				Slug:    validSlug,
				Message: fmt.Sprintf("refusing to overwrite symlink or non-regular state file %s", filename),
			}
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot inspect state file %s: %s", filename, lErr),
		}
	}

	if wErr := safefs.WriteAtomic(root.Raw(), filename, data, 0o600); wErr != nil {
		return coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot write agent state file: %s", wErr),
		}
	}
	return nil
}

// Delete removes <stateDir>/agents/<slug>.json if present and reports whether
// a state file was removed.
func (s *FileStateStore) Delete(slug kernel.Slug) (bool, error) {
	validSlug, err := kernel.NewSlug(string(slug))
	if err != nil {
		return false, coreagents.StoreError{
			Kind:    coreagents.StoreErrInvalid,
			Slug:    slug,
			Message: err.Error(),
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	root, openErr := safefs.OpenRootNoSymlinkAncestors(s.dir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return false, nil
		}
		return false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot open agent state directory: %s", openErr),
		}
	}
	defer closeQuiet(root)

	filename := string(validSlug) + ".json"
	linfo, lErr := root.Lstat(filename)
	if lErr != nil {
		if errors.Is(lErr, os.ErrNotExist) {
			return false, nil
		}
		return false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot inspect state file %s: %s", filename, lErr),
		}
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("refusing to remove symlink or non-regular state file %s", filename),
		}
	}
	if rmErr := root.Remove(filename); rmErr != nil {
		if errors.Is(rmErr, os.ErrNotExist) {
			return false, nil
		}
		return false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    validSlug,
			Message: fmt.Sprintf("cannot remove agent state file: %s", rmErr),
		}
	}
	return true, nil
}

// List returns all valid persisted SyncStates in deterministic slug order.
func (s *FileStateStore) List() ([]coreagents.SyncState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	root, openErr := safefs.OpenRootNoSymlinkAncestors(s.dir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return []coreagents.SyncState{}, nil
		}
		return nil, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Message: fmt.Sprintf("cannot open agent state directory: %s", openErr),
		}
	}
	defer closeQuiet(root)

	f, fErr := root.OpenFile(".", os.O_RDONLY, 0)
	if fErr != nil {
		return nil, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Message: fmt.Sprintf("cannot list agent state directory: %s", fErr),
		}
	}
	entries, readErr := f.ReadDir(-1)
	closeQuiet(f)
	if readErr != nil {
		return nil, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Message: fmt.Sprintf("cannot list agent state directory: %s", readErr),
		}
	}

	out := make([]coreagents.SyncState, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if _, isTmp := safefs.IsTempName(name); isTmp {
			continue
		}
		stem, ok := strings.CutSuffix(name, ".json")
		if !ok {
			continue
		}
		slug, slugErr := kernel.NewSlug(stem)
		if slugErr != nil {
			continue
		}
		st, exists, stErr := readStateFromRoot(root, slug)
		if stErr != nil || !exists {
			continue
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b coreagents.SyncState) int {
		return cmp.Compare(string(a.Slug), string(b.Slug))
	})
	return out, nil
}

func readStateFromRoot(root *safefs.Root, slug kernel.Slug) (coreagents.SyncState, bool, error) {
	filename := string(slug) + ".json"
	raw, err := root.ReadFileCapped(filename, maxStateFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return coreagents.SyncState{}, false, nil
		}
		return coreagents.SyncState{}, false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    slug,
			Message: fmt.Sprintf("cannot read agent state %s: %s", filename, err),
		}
	}
	var st coreagents.SyncState
	if uErr := json.Unmarshal(raw, &st); uErr != nil {
		return coreagents.SyncState{}, false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    slug,
			Message: fmt.Sprintf("invalid agent state JSON in %s: %s", filename, uErr),
		}
	}
	if st.Slug != "" && st.Slug != slug {
		return coreagents.SyncState{}, false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    slug,
			Message: fmt.Sprintf("agent state file %s contains mismatched slug %q", filename, st.Slug),
		}
	}
	st.Slug = slug
	if !st.Provider.Valid() {
		return coreagents.SyncState{}, false, coreagents.StoreError{
			Kind:    coreagents.StoreErrFailed,
			Slug:    slug,
			Message: fmt.Sprintf("agent state file %s has invalid provider %q", filename, st.Provider),
		}
	}
	if st.Files == nil {
		st.Files = make(map[string]coreagents.FileSyncEntry)
	}
	return st, true, nil
}

func cloneSyncStateForDisk(st coreagents.SyncState, slug kernel.Slug) coreagents.SyncState {
	cp := st
	cp.Slug = slug
	if st.Files != nil {
		cp.Files = maps.Clone(st.Files)
	} else {
		cp.Files = make(map[string]coreagents.FileSyncEntry)
	}
	if len(st.Conflicts) > 0 {
		cp.Conflicts = slices.Clone(st.Conflicts)
		slices.SortFunc(cp.Conflicts, func(a, b coreagents.Conflict) int {
			return cmp.Compare(a.RelPath, b.RelPath)
		})
	} else {
		cp.Conflicts = nil
	}
	if len(st.LastMigrationPaths) > 0 {
		cp.LastMigrationPaths = slices.Clone(st.LastMigrationPaths)
		slices.Sort(cp.LastMigrationPaths)
		cp.LastMigrationPaths = slices.Compact(cp.LastMigrationPaths)
	} else {
		cp.LastMigrationPaths = nil
	}
	return cp
}

func ensurePrivateStateDir(dir string) error {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is not a real directory", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if chErr := os.Chmod(dir, 0o700); chErr != nil { //nolint:gosec // private 0700 state directory
			return chErr
		}
	}
	return nil
}

func closeQuiet(c interface{ Close() error }) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}
