package client

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// Warm remembers verified copy stamps in memory between passes of `mxtp daemon`.
// Nothing is ever written to disk. Cold instances (one-shot `mxtp run`) remember nothing.
type Warm struct {
	enabled bool
	copies  map[string]warmCopy
}

type warmCopy struct {
	digest string
	commit string
	tree   string
	head   string
	ref    string
	stamp  dirStamp
}

type dirStamp struct {
	dirKey store.StatKey
	gitKey store.StatKey
	count  int
	valid  bool
}

// ColdWarm returns a disabled Warm cache for one-shot `mxtp run`.
func ColdWarm() *Warm {
	return &Warm{enabled: false}
}

// DaemonWarm returns an active in-memory Warm cache for `mxtp daemon`.
func DaemonWarm() *Warm {
	return &Warm{
		enabled: true,
		copies:  make(map[string]warmCopy),
	}
}

// CopyUnchanged reports whether the local copy at dir has not changed since it was
// last verified in full for (digest, tree).
func (w *Warm) CopyUnchanged(key, dir, digest, tree string) bool {
	if w == nil || !w.enabled {
		return false
	}
	prev, ok := w.copies[key]
	if !ok || prev.digest != digest || prev.tree != tree || !prev.stamp.valid {
		return false
	}
	head, ref := readHeadAndAppliedRef(dir)
	if head == "" || head != prev.head || ref != prev.ref {
		return false
	}
	cur := stampDir(dir)
	return cur.valid && cur == prev.stamp
}

// BeforeCheck captures the pre-check stamp of dir.
func (w *Warm) BeforeCheck(dir string) int64 {
	if w == nil || !w.enabled {
		return 0
	}
	_ = dir
	return store.NowNS()
}

// Checked records that copy key at dir was verified in full for (digest, commit, tree).
func (w *Warm) Checked(key, dir string, seenNS int64, digest, commit, tree string) {
	if w == nil || !w.enabled {
		return
	}
	st := stampDir(dir)
	if !st.valid || !st.dirKey.SettledAt(seenNS) {
		delete(w.copies, key)
		return
	}
	head, ref := readHeadAndAppliedRef(dir)
	if head == "" {
		delete(w.copies, key)
		return
	}
	w.copies[key] = warmCopy{
		digest: digest,
		commit: commit,
		tree:   tree,
		head:   head,
		ref:    ref,
		stamp:  st,
	}
}

// ForgetCopy drops any cached stamp for key.
func (w *Warm) ForgetCopy(key string) {
	if w == nil || !w.enabled {
		return
	}
	delete(w.copies, key)
}

func readHeadAndAppliedRef(dir string) (head, applied string) {
	hb, err := safefs.ReadBoundedRegular(filepath.Join(dir, ".git", "HEAD"), 4096)
	if err != nil {
		return "", ""
	}
	rb, err := safefs.ReadBoundedRegular(filepath.Join(dir, ".git", "refs", "mixtape", "applied"), 4096)
	if err != nil {
		return strings.TrimSpace(string(hb)), ""
	}
	return strings.TrimSpace(string(hb)), strings.TrimSpace(string(rb))
}

func stampDir(dir string) dirStamp {
	di, err := os.Lstat(dir)
	if err != nil || !di.IsDir() || di.Mode()&fs.ModeSymlink != 0 {
		return dirStamp{}
	}
	dk, ok := store.StatKeyOf(di)
	if !ok {
		return dirStamp{}
	}
	gi, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil || !gi.IsDir() {
		return dirStamp{}
	}
	gk, ok := store.StatKeyOf(gi)
	if !ok {
		return dirStamp{}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dirStamp{}
	}
	return dirStamp{
		dirKey: dk,
		gitKey: gk,
		count:  len(entries),
		valid:  true,
	}
}
