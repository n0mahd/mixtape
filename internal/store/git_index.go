package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/safefs"
)

// GitIndexCovers reports whether tracked (sorted repo-relative paths as returned
// by ReadGitIndexPaths) contains rel or any path inside rel.
func GitIndexCovers(tracked []string, rel string) bool {
	if len(tracked) == 0 {
		return false
	}
	trimmed := strings.TrimSuffix(rel, "/")
	if trimmed == "" {
		return false
	}
	idx, found := slices.BinarySearch(tracked, trimmed)
	if found {
		return true
	}
	if idx < len(tracked) {
		p := tracked[idx]
		if rest, ok := strings.CutPrefix(p, trimmed); ok && strings.HasPrefix(rest, "/") {
			return true
		}
	}
	return false
}

// ReadGitIndexPaths reads tracked repo-relative paths directly from .git/index
// (versions 2..4) without running git. It refuses symlinked .git or .git/index
// paths and non-directory .git entries.
func ReadGitIndexPaths(repoDir string) ([]string, error) {
	gitDir := filepath.Join(repoDir, ".git")
	indexPath := filepath.Join(gitDir, "index")
	if err := safefs.CheckNoSymlinksAlong(indexPath); err != nil {
		return nil, errors.New("its git index can't be read")
	}
	gitInfo, err := os.Lstat(gitDir)
	if err != nil || !gitInfo.IsDir() {
		return nil, errors.New("its git index can't be read")
	}
	if _, statErr := os.Lstat(indexPath); os.IsNotExist(statErr) {
		return nil, nil
	}
	raw, err := safefs.ReadBoundedRegular(indexPath, 64*1024*1024)
	if err != nil {
		return nil, errors.New("its git index can't be read")
	}
	hashLen := 20
	if cfgRaw, cErr := safefs.ReadBoundedRegular(filepath.Join(gitDir, "config"), 64*1024); cErr == nil {
		if strings.Contains(strings.ToLower(string(cfgRaw)), "objectformat = sha256") {
			hashLen = 32
		}
	}
	return parseGitIndex(raw, hashLen)
}

func parseGitIndex(b []byte, hashLen int) ([]string, error) {
	bad := errors.New("its git index isn't one Mixtape can read")
	if hashLen <= 0 || len(b) < 12 || !bytes.Equal(b[:4], []byte("DIRC")) {
		return nil, bad
	}
	ver := binary.BigEndian.Uint32(b[4:8])
	if ver < 2 || ver > 4 {
		return nil, bad
	}
	count := uint64(binary.BigEndian.Uint32(b[8:12]))
	// Every entry has at least 40 + hashLen + 2 fixed header bytes plus a NUL terminator.
	//nolint:gosec // G115: hashLen > 0 and len(b) >= 12 are checked above.
	minEntrySize := uint64(40 + hashLen + 3)
	//nolint:gosec // G115: len(b) >= 12 is checked above.
	if count > uint64(len(b)-12)/minEntrySize {
		return nil, bad
	}
	at := 12
	var prev []byte
	capHint := 1024
	if count < uint64(capHint) {
		//nolint:gosec // G115: count < 1024.
		capHint = int(count)
	}
	out := make([]string, 0, capHint)
	for range count {
		start := at
		if at+40+hashLen+2 > len(b) {
			return nil, bad
		}
		at += 40 + hashLen
		flags := binary.BigEndian.Uint16(b[at : at+2])
		at += 2
		if ver >= 3 && flags&0x4000 != 0 {
			if at+2 > len(b) {
				return nil, bad
			}
			at += 2
		}
		var name []byte
		if ver == 4 {
			if at >= len(b) {
				return nil, bad
			}
			c := b[at]
			at++
			drop := uint64(c & 0x7f)
			for c&0x80 != 0 {
				if at >= len(b) {
					return nil, bad
				}
				c = b[at]
				at++
				if drop >= math.MaxUint64/128 {
					return nil, bad
				}
				drop = (drop+1)*128 | uint64(c&0x7f)
				if drop > uint64(len(prev)) {
					return nil, bad
				}
			}
			if drop > uint64(len(prev)) {
				return nil, bad
			}
			nul := bytes.IndexByte(b[at:], 0)
			if nul < 0 {
				return nil, bad
			}
			keep := len(prev) - int(drop)
			name = append(append([]byte(nil), prev[:keep]...), b[at:at+nul]...)
			at += nul + 1
		} else {
			nul := bytes.IndexByte(b[at:], 0)
			if nul < 0 {
				return nil, bad
			}
			name = append([]byte(nil), b[at:at+nul]...)
			entryLen := (at - start) + nul + 1
			pad := (8 - (entryLen % 8)) % 8
			at += nul + 1 + pad
		}
		prev = name
		out = append(out, string(name))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
