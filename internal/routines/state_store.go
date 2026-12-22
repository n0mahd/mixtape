//go:build unix

// Package routines provides Mixtape's I/O adapters for scheduled tasks and
// routines: symlink-safe out-of-git SyncState persistence
// (<stateDir>/routines/<source-key>.json) and read-only collectors (T3 Code
// statev2.sqlite scheduled_tasks).
package routines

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

	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	routinesStateSubdir = "routines"
	maxStateFileBytes   = 4 * 1024 * 1024
)

var _ coreroutines.StateStore = (*FileStateStore)(nil)

// FileStateStore persists per-source routine SyncState JSON files under
// <stateDir>/routines/<source-key>.json using 0700 directories, 0600 atomic
// writes, strict symlink refusal, and source-key slug validation.
type FileStateStore struct {
	dir string
	mu  sync.Mutex
}

// OpenFileStateStore prepares <stateDir>/routines with mode 0700 (refusing any
// symlinked ancestors or target) and returns a thread-safe FileStateStore.
func OpenFileStateStore(stateDir string) (*FileStateStore, error) {
	if strings.TrimSpace(stateDir) == "" || strings.ContainsRune(stateDir, 0) {
		return nil, coreroutines.StoreError{
			Kind:    coreroutines.StoreErrInvalid,
			Message: "state directory path cannot be empty",
		}
	}
	dir := filepath.Join(filepath.Clean(stateDir), routinesStateSubdir)
	if err := ensurePrivateStateDir(dir); err != nil {
		return nil, coreroutines.StoreError{
			Kind:    coreroutines.StoreErrFailed,
			Message: fmt.Sprintf("cannot prepare routines state directory: %s", err),
		}
	}
	return &FileStateStore{dir: dir}, nil
}

// Dir returns the directory holding persisted routine sync state JSON files.
func (s *FileStateStore) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// Load reads and validates the persisted SyncState for sourceKey, returning
// (zero, false, nil) when no state file exists yet.
func (s *FileStateStore) Load(sourceKey kernel.Slug) (coreroutines.SyncState, bool, error) {
	validKey, err := kernel.NewSlug(string(sourceKey))
	if err != nil {
		return coreroutines.SyncState{}, false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrInvalid,
			SourceKey: sourceKey,
			Message:   err.Error(),
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	root, openErr := safefs.OpenRootNoSymlinkAncestors(s.dir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return coreroutines.SyncState{}, false, nil
		}
		return coreroutines.SyncState{}, false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot open routines state directory: %s", openErr),
		}
	}
	defer closeQuiet(root)

	return readStateFromRoot(root, validKey)
}

// Save validates and atomically persists state to
// <stateDir>/routines/<source-key>.json with mode 0600, refusing symlinks
// along every path component.
func (s *FileStateStore) Save(state coreroutines.SyncState) error {
	validKey, err := kernel.NewSlug(string(state.SourceKey))
	if err != nil {
		return coreroutines.StoreError{
			Kind:      coreroutines.StoreErrInvalid,
			SourceKey: state.SourceKey,
			Message:   err.Error(),
		}
	}
	if !state.Source.Valid() {
		return coreroutines.StoreError{
			Kind:      coreroutines.StoreErrInvalid,
			SourceKey: validKey,
			Message:   fmt.Sprintf("invalid routine source %q", state.Source),
		}
	}

	cp := cloneSyncStateForDisk(state, validKey)
	data, mErr := json.MarshalIndent(cp, "", "  ")
	if mErr != nil {
		return coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot encode routine state: %s", mErr),
		}
	}
	data = append(data, '\n')
	if len(data) > maxStateFileBytes {
		return coreroutines.StoreError{
			Kind:      coreroutines.StoreErrInvalid,
			SourceKey: validKey,
			Message:   fmt.Sprintf("routine state exceeds %d byte limit", maxStateFileBytes),
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if dirErr := ensurePrivateStateDir(s.dir); dirErr != nil {
		return coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot prepare routines state directory: %s", dirErr),
		}
	}
	root, openErr := safefs.OpenRootNoSymlinkAncestors(s.dir)
	if openErr != nil {
		return coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot open routines state directory: %s", openErr),
		}
	}
	defer closeQuiet(root)

	filename := string(validKey) + ".json"
	if linfo, lErr := root.Lstat(filename); lErr == nil {
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return coreroutines.StoreError{
				Kind:      coreroutines.StoreErrFailed,
				SourceKey: validKey,
				Message:   fmt.Sprintf("refusing to overwrite symlink or non-regular state file %s", filename),
			}
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot inspect state file %s: %s", filename, lErr),
		}
	}

	if wErr := safefs.WriteAtomic(root.Raw(), filename, data, 0o600); wErr != nil {
		return coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot write routine state file: %s", wErr),
		}
	}
	return nil
}

// Delete removes <stateDir>/routines/<source-key>.json if present and reports
// whether a state file was removed.
func (s *FileStateStore) Delete(sourceKey kernel.Slug) (bool, error) {
	validKey, err := kernel.NewSlug(string(sourceKey))
	if err != nil {
		return false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrInvalid,
			SourceKey: sourceKey,
			Message:   err.Error(),
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	root, openErr := safefs.OpenRootNoSymlinkAncestors(s.dir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return false, nil
		}
		return false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot open routines state directory: %s", openErr),
		}
	}
	defer closeQuiet(root)

	filename := string(validKey) + ".json"
	linfo, lErr := root.Lstat(filename)
	if lErr != nil {
		if errors.Is(lErr, os.ErrNotExist) {
			return false, nil
		}
		return false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot inspect state file %s: %s", filename, lErr),
		}
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("refusing to remove symlink or non-regular state file %s", filename),
		}
	}
	if rmErr := root.Remove(filename); rmErr != nil {
		if errors.Is(rmErr, os.ErrNotExist) {
			return false, nil
		}
		return false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: validKey,
			Message:   fmt.Sprintf("cannot remove routine state file: %s", rmErr),
		}
	}
	return true, nil
}

// List returns all valid persisted SyncStates in deterministic sourceKey order.
func (s *FileStateStore) List() ([]coreroutines.SyncState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	root, openErr := safefs.OpenRootNoSymlinkAncestors(s.dir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return []coreroutines.SyncState{}, nil
		}
		return nil, coreroutines.StoreError{
			Kind:    coreroutines.StoreErrFailed,
			Message: fmt.Sprintf("cannot open routines state directory: %s", openErr),
		}
	}
	defer closeQuiet(root)

	f, fErr := root.OpenFile(".", os.O_RDONLY, 0)
	if fErr != nil {
		return nil, coreroutines.StoreError{
			Kind:    coreroutines.StoreErrFailed,
			Message: fmt.Sprintf("cannot list routines state directory: %s", fErr),
		}
	}
	entries, readErr := f.ReadDir(-1)
	closeQuiet(f)
	if readErr != nil {
		return nil, coreroutines.StoreError{
			Kind:    coreroutines.StoreErrFailed,
			Message: fmt.Sprintf("cannot list routines state directory: %s", readErr),
		}
	}

	out := make([]coreroutines.SyncState, 0, len(entries))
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
		key, keyErr := kernel.NewSlug(stem)
		if keyErr != nil {
			continue
		}
		st, exists, stErr := readStateFromRoot(root, key)
		if stErr != nil || !exists {
			continue
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b coreroutines.SyncState) int {
		return cmp.Compare(string(a.SourceKey), string(b.SourceKey))
	})
	return out, nil
}

func readStateFromRoot(root *safefs.Root, key kernel.Slug) (coreroutines.SyncState, bool, error) {
	filename := string(key) + ".json"
	raw, err := root.ReadFileCapped(filename, maxStateFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return coreroutines.SyncState{}, false, nil
		}
		return coreroutines.SyncState{}, false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: key,
			Message:   fmt.Sprintf("cannot read routine state %s: %s", filename, err),
		}
	}
	var st coreroutines.SyncState
	if uErr := json.Unmarshal(raw, &st); uErr != nil {
		return coreroutines.SyncState{}, false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: key,
			Message:   fmt.Sprintf("invalid routine state JSON in %s: %s", filename, uErr),
		}
	}
	if st.SourceKey != "" && st.SourceKey != key {
		return coreroutines.SyncState{}, false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: key,
			Message:   fmt.Sprintf("routine state file %s contains mismatched source_key %q", filename, st.SourceKey),
		}
	}
	st.SourceKey = key
	if !st.Source.Valid() {
		return coreroutines.SyncState{}, false, coreroutines.StoreError{
			Kind:      coreroutines.StoreErrFailed,
			SourceKey: key,
			Message:   fmt.Sprintf("routine state file %s has invalid source %q", filename, st.Source),
		}
	}
	if st.Routines == nil {
		st.Routines = make(map[kernel.Slug]coreroutines.RoutineSyncEntry)
	}
	return st, true, nil
}

func cloneSyncStateForDisk(st coreroutines.SyncState, key kernel.Slug) coreroutines.SyncState {
	cp := st
	cp.SourceKey = key
	if st.Routines != nil {
		cp.Routines = maps.Clone(st.Routines)
	} else {
		cp.Routines = make(map[kernel.Slug]coreroutines.RoutineSyncEntry)
	}
	if len(st.Conflicts) > 0 {
		cp.Conflicts = slices.Clone(st.Conflicts)
		slices.SortFunc(cp.Conflicts, func(a, b coreroutines.Conflict) int {
			return cmp.Compare(string(a.Slug), string(b.Slug))
		})
	} else {
		cp.Conflicts = nil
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
