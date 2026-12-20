package client

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// Keeper copies user-owned files and folders into ~/.local/state/mixtape-client/replaced/YYYY-MM-DD/...
// before mxtp replaces or removes them, ensuring nothing is ever lost.
type Keeper struct {
	replacedDir string
	home        string
	now         uint64
}

// NewKeeper constructs a Keeper rooted at replacedDir for home at Unix time now.
func NewKeeper(replacedDir, home string, now uint64) Keeper {
	return Keeper{
		replacedDir: replacedDir,
		home:        home,
		now:         now,
	}
}

// Home returns the home directory associated with this Keeper.
func (k Keeper) Home() string {
	return k.home
}

// ReplacedDir returns the root backup directory.
func (k Keeper) ReplacedDir() string {
	return k.replacedDir
}

func (k Keeper) dateDir() string {
	t := time.Unix(int64(k.now), 0).UTC() //nolint:gosec // unix timestamp fits int64
	return filepath.Join(k.replacedDir, t.Format("2006-01-02"))
}

func (k Keeper) destFor(original string) string {
	rel := original
	if r, err := filepath.Rel(k.home, original); err == nil && !strings.HasPrefix(r, "..") {
		rel = r
	} else {
		rel = strings.TrimLeft(filepath.Clean(original), string(filepath.Separator))
	}
	base := filepath.Join(k.dateDir(), rel)
	if _, err := os.Lstat(base); os.IsNotExist(err) {
		return base
	}
	for i := 1; i < 10000; i++ {
		cand := fmt.Sprintf("%s.%d", base, i)
		if _, err := os.Lstat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return fmt.Sprintf("%s.%d", base, time.Now().UnixNano())
}

// File keeps a single file's bytes under replaced/YYYY-MM-DD/... and returns the backup path.
func (k Keeper) File(original string, data []byte, executable bool) (string, error) {
	dst := k.destFor(original)
	if err := ensurePrivateDir(filepath.Dir(dst)); err != nil {
		return "", err
	}
	mode := fs.FileMode(0o600)
	if executable {
		mode = 0o700
	}
	if err := safefs.WriteAtomicPath(dst, data, mode); err != nil {
		return "", err
	}
	return dst, nil
}

// Folder keeps a read store.Tree under replaced/YYYY-MM-DD/... and returns the backup path.
func (k Keeper) Folder(original string, tree store.Tree) (string, error) {
	dst := k.destFor(original)
	if err := ensurePrivateDir(dst); err != nil {
		return "", err
	}
	for _, item := range tree.Files {
		target := filepath.Join(dst, filepath.FromSlash(item.Rel))
		if err := ensurePrivateDir(filepath.Dir(target)); err != nil {
			return "", err
		}
		mode := fs.FileMode(0o600)
		if item.Executable {
			mode = 0o700
		}
		if err := safefs.WriteAtomicPath(target, item.Bytes, mode); err != nil {
			return "", err
		}
	}
	return dst, nil
}

// FolderFor returns a backup path for an artifact mirror directory.
func (k Keeper) FolderFor(original string) string {
	return k.destFor(original)
}

// KeptPair maps an original file path to its kept backup path.
type KeptPair struct {
	Original string
	Copy     string
}

// RecentUnder returns up to limit recent backup files whose original path was under prefix.
func (k Keeper) RecentUnder(prefix string, limit int) []KeptPair {
	if limit <= 0 {
		return nil
	}
	relPrefix, err := filepath.Rel(k.home, prefix)
	if err != nil || strings.HasPrefix(relPrefix, "..") {
		return nil
	}
	entries, err := os.ReadDir(k.replacedDir)
	if err != nil {
		return nil
	}
	dates := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			dates = append(dates, e.Name())
		}
	}
	slices.Sort(dates)
	slices.Reverse(dates)

	var out []KeptPair
	for _, d := range dates {
		root := filepath.Join(k.replacedDir, d, relPrefix)
		if _, statErr := os.Stat(root); statErr != nil {
			continue
		}
		walkErr := filepath.WalkDir(root, func(p string, de fs.DirEntry, wErr error) error {
			if wErr != nil || de.IsDir() {
				return nil //nolint:nilerr // skip unreadable backup entries
			}
			if len(out) >= limit {
				return fs.SkipAll
			}
			sub, rErr := filepath.Rel(filepath.Join(k.replacedDir, d), p)
			if rErr != nil {
				return nil //nolint:nilerr // skip paths outside date dir
			}
			out = append(out, KeptPair{
				Original: filepath.Join(k.home, sub),
				Copy:     p,
			})
			return nil
		})
		if walkErr != nil {
			_ = walkErr
		}
		if len(out) >= limit {
			break
		}
	}
	return out
}
