package webauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// DefaultMaxJSONBytes is the default maximum JSON state file size accepted on
// load (4 MiB), matching crates/mixtape-web/src/json_store.rs.
const DefaultMaxJSONBytes int64 = 4 * 1024 * 1024

var (
	// ErrUnsafePath reports a symlinked ancestor/target or non-regular file.
	ErrUnsafePath = errors.New("webauth: unsafe state file path")
	// ErrTooLarge reports that a JSON state file exceeds its configured byte cap.
	ErrTooLarge = errors.New("webauth: state file exceeded size limit")
	// ErrCorruptJSON reports that a JSON state file could not be decoded cleanly.
	ErrCorruptJSON = errors.New("webauth: corrupt state JSON")
)

// JSONFile configures hardened 0600 atomic JSON persistence backed by
// internal/safefs. It refuses symlinks and non-regular files on both read and
// write, caps read (and optionally write) byte sizes, and writes atomically
// with mode 0600.
type JSONFile struct {
	path       string
	maxBytes   int64
	capWrites  bool
	pretty     bool
	privateDir bool
}

// NewJSONFile returns a JSONFile for path with DefaultMaxJSONBytes and pretty
// JSON serialization.
func NewJSONFile(path string) *JSONFile {
	return &JSONFile{
		path:     path,
		maxBytes: DefaultMaxJSONBytes,
		pretty:   true,
	}
}

// MaxBytes returns a copy of f with its maximum read/write cap set to n bytes.
func (f *JSONFile) MaxBytes(n int64) *JSONFile {
	cp := *f
	cp.maxBytes = n
	return &cp
}

// CapWrites returns a copy of f that also refuses to write payloads larger
// than MaxBytes.
func (f *JSONFile) CapWrites() *JSONFile {
	cp := *f
	cp.capWrites = true
	return &cp
}

// Compact returns a copy of f that serializes compact JSON instead of pretty
// indented JSON.
func (f *JSONFile) Compact() *JSONFile {
	cp := *f
	cp.pretty = false
	return &cp
}

// PrivateDir returns a copy of f that creates a missing parent directory with
// mode 0700 on Save.
func (f *JSONFile) PrivateDir() *JSONFile {
	cp := *f
	cp.privateDir = true
	return &cp
}

// Path returns the configured file path.
func (f *JSONFile) Path() string {
	if f == nil {
		return ""
	}
	return f.path
}

// LoadStrict reads and decodes the JSON file into dst. It returns (false, nil)
// when the file (or its parent directory) does not exist, and fails closed on
// symlinks, non-regular files, oversized files, I/O errors, or corrupt JSON.
func (f *JSONFile) LoadStrict(dst any) (bool, error) {
	if f == nil || f.path == "" {
		return false, fmt.Errorf("%w: empty path", ErrUnsafePath)
	}
	dir := filepath.Dir(f.path)
	if dir == "" || dir == f.path {
		return false, fmt.Errorf("%w: state path has no parent", ErrUnsafePath)
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return false, wrapSafeFSError(err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return false, fmt.Errorf("%w: state directory is a symlink or not a directory", ErrUnsafePath)
	}

	raw, err := safefs.ReadBoundedRegular(f.path, f.maxBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, wrapSafeFSError(err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, fmt.Errorf("%w: %w", ErrCorruptJSON, err)
	}
	return true, nil
}

// LoadOptional reads and decodes the JSON file into dst, returning false when
// absent or unreadable.
func (f *JSONFile) LoadOptional(dst any) bool {
	ok, err := f.LoadStrict(dst)
	return err == nil && ok
}

// Save writes value atomically with mode 0600, refusing symlinks at both the
// parent directory and the target file.
func (f *JSONFile) Save(value any) error {
	if f == nil || f.path == "" {
		return fmt.Errorf("%w: empty path", ErrUnsafePath)
	}
	dir := filepath.Dir(f.path)
	if dir == "" || dir == f.path {
		return fmt.Errorf("%w: invalid state path", ErrUnsafePath)
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return wrapSafeFSError(err)
	}

	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check state folder: %w", err)
		}
		if f.privateDir {
			if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
				return fmt.Errorf("create state folder: %w", mkErr)
			}
			if chErr := os.Chmod(dir, 0o700); chErr != nil { // #nosec G302 -- 0700 private directory permissions required for state dir
				return fmt.Errorf("secure state folder: %w", chErr)
			}
		} else {
			return fmt.Errorf("state folder does not exist: %w", err)
		}
	} else if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return fmt.Errorf("%w: state folder is a symlink or not a directory", ErrUnsafePath)
	}

	if targetInfo, lstatErr := os.Lstat(f.path); lstatErr == nil {
		if targetInfo.Mode()&os.ModeSymlink != 0 || !targetInfo.Mode().IsRegular() {
			return fmt.Errorf("%w: %s is a symlink or not a regular file", ErrUnsafePath, filepath.Base(f.path))
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return fmt.Errorf("check state file: %w", lstatErr)
	}

	payload, err := marshalJSON(value, f.pretty)
	if err != nil {
		return err
	}
	if f.capWrites && int64(len(payload)) > f.maxBytes {
		return fmt.Errorf("%w: state store exceeds maximum file size", ErrTooLarge)
	}
	if err := safefs.WriteAtomicPath(f.path, payload, 0o600); err != nil {
		return wrapSafeFSError(err)
	}
	return nil
}

// Remove deletes the file if present, ignoring os.ErrNotExist.
func (f *JSONFile) Remove() error {
	if f == nil || f.path == "" {
		return nil
	}
	err := os.Remove(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func marshalJSON(v any, pretty bool) ([]byte, error) {
	if !pretty {
		return mcrypto.MarshalCanonicalJSON(v)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func wrapSafeFSError(err error) error {
	switch {
	case errors.Is(err, safefs.ErrTooLarge):
		return fmt.Errorf("%w: %w", ErrTooLarge, err)
	case errors.Is(err, safefs.ErrSymlink),
		errors.Is(err, safefs.ErrNotRegular),
		errors.Is(err, safefs.ErrNotDir),
		errors.Is(err, safefs.ErrPathEscapes),
		errors.Is(err, safefs.ErrChanged),
		errors.Is(err, safefs.ErrInvalidPath):
		return fmt.Errorf("%w: %w", ErrUnsafePath, err)
	default:
		return err
	}
}

// JSONStore is a mutex-guarded in-memory value backed by a JSONFile. Disk
// writes always happen before the in-memory copy is updated so a failed save
// leaves in-memory state unchanged.
type JSONStore[T any] struct {
	file  *JSONFile
	mu    sync.Mutex
	data  T
	clone func(T) T
}

// OpenJSONStoreStrict opens a JSONStore failing closed if an existing file is
// corrupt, oversized, or symlinked. When the file does not exist, initial is
// used. cloneFunc must return a deep copy of T so Update can roll back safely.
func OpenJSONStoreStrict[T any](file *JSONFile, initial T, cloneFunc func(T) T) (*JSONStore[T], error) {
	val := initial
	found, err := file.LoadStrict(&val)
	if err != nil {
		return nil, err
	}
	if !found {
		val = initial
	}
	return &JSONStore[T]{
		file:  file,
		data:  val,
		clone: cloneFunc,
	}, nil
}

// OpenJSONStoreOptional opens a JSONStore falling back to initial if the file
// is absent or unreadable.
func OpenJSONStoreOptional[T any](file *JSONFile, initial T, cloneFunc func(T) T) *JSONStore[T] {
	val := initial
	if !file.LoadOptional(&val) {
		val = initial
	}
	return &JSONStore[T]{
		file:  file,
		data:  val,
		clone: cloneFunc,
	}
}

// Get returns a cloned snapshot of the current in-memory value.
func (s *JSONStore[T]) Get() T {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clone != nil {
		return s.clone(s.data)
	}
	return s.data
}

// Write persists value to disk first and updates in-memory state only on
// success.
func (s *JSONStore[T]) Write(value T) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.file.Save(value); err != nil {
		return err
	}
	if s.clone != nil {
		s.data = s.clone(value)
	} else {
		s.data = value
	}
	return nil
}

// Update mutates a candidate clone of the state. If mutate reports persist ==
// true, the candidate is saved atomically to disk before updating memory; if
// saving fails, in-memory state remains unchanged.
func (s *JSONStore[T]) Update(mutate func(*T) (persist bool, err error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var candidate T
	if s.clone != nil {
		candidate = s.clone(s.data)
	} else {
		candidate = s.data
	}
	persist, err := mutate(&candidate)
	if err != nil {
		return err
	}
	if persist {
		if saveErr := s.file.Save(candidate); saveErr != nil {
			return saveErr
		}
	}
	s.data = candidate
	return nil
}
