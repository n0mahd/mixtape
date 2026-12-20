package store

import (
	"bytes"
	"crypto/sha1" // #nosec G505 -- Git blob/tree SHA-1 object format parity
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/n0mahd/mixtape/internal/safefs"
)

// MaxLockBytes caps lock file reads to 2 MiB, matching crates/mixtape-fs/src/lock.rs.
const MaxLockBytes = 2 << 20

// LockKind identifies whether a skills CLI lock file is global (~/.agents/.skill-lock.json)
// or project-scoped (skills-lock.json).
type LockKind int

const (
	// LockKindGlobal is the global ~/.agents/.skill-lock.json (version 3).
	LockKindGlobal LockKind = iota
	// LockKindProject is a project's skills-lock.json (version 1).
	LockKindProject
)

// Version returns the expected lock schema version for k.
func (k LockKind) Version() uint64 {
	if k == LockKindGlobal {
		return 3
	}
	return 1
}

// GlobalLockPath returns ~/.agents/.skill-lock.json for home.
func GlobalLockPath(home string) string {
	return filepath.Join(home, ".agents", ".skill-lock.json")
}

// ProjectLockPath returns <repo>/skills-lock.json.
func ProjectLockPath(repo string) string {
	return filepath.Join(repo, "skills-lock.json")
}

// LockErrorKind classifies lock file parsing/IO errors.
type LockErrorKind int

const (
	// LockErrIO indicates an OS error.
	LockErrIO LockErrorKind = iota + 1
	// LockErrLink indicates a refused symlink.
	LockErrLink
	// LockErrTooBig indicates a file larger than MaxLockBytes.
	LockErrTooBig
	// LockErrInvalid indicates malformed JSON or shape.
	LockErrInvalid
	// LockErrOldVersion indicates an unsupported older lock schema version.
	LockErrOldVersion
)

// LockError reports a lock file read/write failure.
type LockError struct {
	Kind    LockErrorKind
	Message string
	Version uint64
}

func (e *LockError) Error() string {
	switch e.Kind {
	case LockErrLink:
		return "lock file is a symlink"
	case LockErrTooBig:
		return "lock file exceeds 2 MiB limit"
	case LockErrOldVersion:
		return fmt.Sprintf("lock file uses unsupported older version %d", e.Version)
	case LockErrIO, LockErrInvalid:
		if e.Message != "" {
			return e.Message
		}
		return "lock file error"
	}
	return "lock file error"
}

// GitHubSource identifies a skill hosted on GitHub.
type GitHubSource struct {
	Owner  string
	Repo   string
	GitRef string
	Folder string
}

// Slug returns "owner/repo".
func (g GitHubSource) Slug() string {
	return g.Owner + "/" + g.Repo
}

// BaselineKind identifies whether a skill baseline is a git tree SHA or computedHash.
type BaselineKind int

const (
	// BaselineTree is a Git tree SHA (global lock skillFolderHash).
	BaselineTree BaselineKind = iota + 1
	// BaselineContent is a SHA-256 computedHash (project lock computedHash).
	BaselineContent
)

// LockBaseline holds either a Git tree SHA or a content computedHash.
type LockBaseline struct {
	Kind  BaselineKind
	Value string
}

// LockRecord is one parsed entry under "skills" in a lock file.
type LockRecord struct {
	Source          string
	SourceType      string
	SourceURL       string
	GitRef          string
	SkillPath       string
	SkillFolderHash string
	ComputedHash    string
}

// LockFile holds a parsed skills CLI lock file and preserves unknown fields and formatting.
type LockFile struct {
	Path            string
	Kind            LockKind
	Version         uint64
	Records         map[string]LockRecord
	data            map[string]any
	indent          string
	trailingNewline bool
}

// FreshLockFile creates a new empty lock file of kind at path.
func FreshLockFile(path string, kind LockKind) *LockFile {
	data := map[string]any{
		"version": float64(kind.Version()),
		"skills":  map[string]any{},
	}
	if kind == LockKindGlobal {
		data["dismissed"] = map[string]any{}
	}
	return &LockFile{
		Path:            path,
		Kind:            kind,
		Version:         kind.Version(),
		Records:         make(map[string]LockRecord),
		data:            data,
		indent:          "  ",
		trailingNewline: kind == LockKindProject,
	}
}

// Writable reports whether this lock file matches the CLI version Mixtape writes.
func (lf *LockFile) Writable() bool {
	return lf.Version == lf.Kind.Version()
}

// WithBaseline returns the rendered lock text with name's baseline updated.
func (lf *LockFile) WithBaseline(name, source string, baseline LockBaseline, now string) (string, bool) {
	if !lf.Writable() {
		return "", false
	}
	rec, ok := lf.Records[name]
	if !ok || rec.Source != source {
		return "", false
	}
	cloned := cloneJSONMap(lf.data)
	skills, ok := cloned["skills"].(map[string]any)
	if !ok {
		return "", false
	}
	entry, ok := skills[name].(map[string]any)
	if !ok {
		return "", false
	}
	switch {
	case lf.Kind == LockKindGlobal && baseline.Kind == BaselineTree:
		entry["skillFolderHash"] = baseline.Value
		entry["updatedAt"] = now
	case lf.Kind == LockKindProject && baseline.Kind == BaselineContent:
		entry["computedHash"] = baseline.Value
	default:
		return "", false
	}
	return lf.render(cloned), true
}

// Text renders the current lock file state.
func (lf *LockFile) Text() string {
	return lf.render(lf.data)
}

func (lf *LockFile) render(data map[string]any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", lf.indent)
	if err := enc.Encode(data); err != nil {
		return ""
	}
	s := buf.String()
	if !lf.trailingNewline {
		s = strings.TrimSuffix(s, "\n")
	}
	return s
}

func cloneJSONMap(m map[string]any) map[string]any {
	raw, err := json.Marshal(m)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

// IsSafeLockRel reports whether path is a clean relative slash-separated path.
func IsSafeLockRel(path string) bool {
	if path == "" || len(path) > 1024 {
		return false
	}
	for i := range len(path) {
		b := path[i]
		if b == '\\' || b < 0x20 || b == 0x7f {
			return false
		}
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// ReadLockFile reads and parses a lock file; returns (nil, nil) if missing.
// Project locks refuse symlinks.
func ReadLockFile(path string, kind LockKind) (*LockFile, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil //nolint:nilnil // missing lock file returns (nil, nil)
		}
		return nil, &LockError{Kind: LockErrIO, Message: err.Error()}
	}
	if fi.Mode()&os.ModeSymlink != 0 && kind == LockKindProject {
		return nil, &LockError{Kind: LockErrLink}
	}
	if fi.Size() > MaxLockBytes {
		return nil, &LockError{Kind: LockErrTooBig}
	}
	data, err := readBoundedFile(path, MaxLockBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil //nolint:nilnil // missing lock file returns (nil, nil)
		}
		return nil, &LockError{Kind: LockErrIO, Message: err.Error()}
	}
	return ParseLockFile(string(data), path, kind)
}

// ReadLockFileStrict reads a lock file anchored inside anchor, refusing symlinks at
// every ancestor and target component.
func ReadLockFileStrict(anchor, path string, kind LockKind) (*LockFile, error) {
	ok, err := checkNoSymlinksUnder(anchor, path, false)
	if err != nil {
		return nil, &LockError{Kind: LockErrLink}
	}
	if !ok {
		return nil, nil //nolint:nilnil // missing lock file returns (nil, nil)
	}
	data, err := safefs.ReadBoundedRegular(path, MaxLockBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil //nolint:nilnil // missing lock file returns (nil, nil)
		}
		return nil, &LockError{Kind: LockErrIO, Message: err.Error()}
	}
	return ParseLockFile(string(data), path, kind)
}

// WriteGlobalLock atomically writes text to path (mode 0600), refusing symlinks on
// every ancestor directory and on path itself.
func WriteGlobalLock(path, text string) error {
	parent := filepath.Dir(path)
	if err := checkAncestorsNoSymlink(parent); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return &LockError{Kind: LockErrLink}
		}
		if !fi.Mode().IsRegular() {
			return &LockError{Kind: LockErrInvalid, Message: "not a file"}
		}
	} else if !os.IsNotExist(err) {
		return &LockError{Kind: LockErrIO, Message: err.Error()}
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return &LockError{Kind: LockErrIO, Message: err.Error()}
	}
	if err := safefs.WriteAtomicPath(path, []byte(text), 0o600); err != nil {
		return &LockError{Kind: LockErrIO, Message: err.Error()}
	}
	return nil
}

func checkAncestorsNoSymlink(dir string) error {
	clean := filepath.Clean(dir)
	parts := strings.Split(filepath.ToSlash(clean), "/")
	cur := ""
	if strings.HasPrefix(clean, "/") {
		cur = "/"
	}
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if cur == "" || cur == "/" {
			cur += seg
		} else {
			cur = cur + "/" + seg
		}
		// macOS top-level OS links (/var, /tmp, /etc) are allowed.
		if isSystemRootSymlink(cur) {
			continue
		}
		fi, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return &LockError{Kind: LockErrIO, Message: err.Error()}
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return &LockError{Kind: LockErrLink}
		}
		if !fi.IsDir() {
			return &LockError{Kind: LockErrInvalid, Message: "lock parent is not a directory"}
		}
	}
	return nil
}

func isSystemRootSymlink(p string) bool {
	return p == "/var" || p == "/tmp" || p == "/etc"
}

// ParseLockFile parses JSON lock text into a LockFile.
func ParseLockFile(text, path string, kind LockKind) (*LockFile, error) {
	var data map[string]any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		return nil, &LockError{Kind: LockErrInvalid, Message: err.Error()}
	}
	verFloat, ok := data["version"].(float64)
	if !ok || verFloat < 0 {
		return nil, &LockError{Kind: LockErrInvalid, Message: "no version"}
	}
	version := uint64(verFloat)
	if version < kind.Version() {
		return nil, &LockError{Kind: LockErrOldVersion, Version: version}
	}
	skills, ok := data["skills"].(map[string]any)
	if !ok {
		return nil, &LockError{Kind: LockErrInvalid, Message: "no skills"}
	}
	records := make(map[string]LockRecord)
	for name, raw := range skills {
		obj, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		src, ok1 := obj["source"].(string)
		srcType, ok2 := obj["sourceType"].(string)
		if !ok1 || !ok2 {
			continue
		}
		rec := LockRecord{
			Source:     src,
			SourceType: srcType,
		}
		if s, ok := obj["sourceUrl"].(string); ok {
			rec.SourceURL = s
		}
		if s, ok := obj["ref"].(string); ok {
			rec.GitRef = s
		}
		if s, ok := obj["skillPath"].(string); ok {
			rec.SkillPath = s
		}
		if s, ok := obj["skillFolderHash"].(string); ok {
			rec.SkillFolderHash = s
		}
		if s, ok := obj["computedHash"].(string); ok {
			rec.ComputedHash = s
		}
		records[name] = rec
	}
	indent := "  "
	lines := strings.Split(text, "\n")
	if len(lines) > 1 {
		var ws strings.Builder
		for _, r := range lines[1] {
			if r == ' ' || r == '\t' {
				ws.WriteRune(r)
			} else {
				break
			}
		}
		if ws.Len() > 0 {
			indent = ws.String()
		}
	}
	return &LockFile{
		Path:            path,
		Kind:            kind,
		Version:         version,
		Records:         records,
		data:            data,
		indent:          indent,
		trailingNewline: strings.HasSuffix(text, "\n"),
	}, nil
}

// GitBlobSHA computes Git's SHA-1 blob object hash for bytes.
func GitBlobSHA(data []byte) string {
	return hex.EncodeToString(gitObjectSHA1("blob", data))
}

func gitObjectSHA1(kind string, body []byte) []byte {
	h := sha1.New() // #nosec G401 -- Git SHA-1 object format parity
	hashWrite(h, []byte(fmt.Sprintf("%s %d\x00", kind, len(body))))
	hashWrite(h, body)
	return h.Sum(nil)
}

// TreeItem is one file entry for computing a Git tree SHA.
type TreeItem struct {
	Path string
	Mode string
	SHA  string
}

type gitTreeNode struct {
	children map[string]*gitTreeNode
	item     *TreeItem
}

// GitTreeSHA computes Git's SHA-1 tree hash for items (matching `git write-tree`).
func GitTreeSHA(items []TreeItem) string {
	root := &gitTreeNode{children: make(map[string]*gitTreeNode)}
	for i := range items {
		it := &items[i]
		parts := strings.Split(it.Path, "/")
		name := parts[len(parts)-1]
		node := root
		for _, part := range parts[:len(parts)-1] {
			child, ok := node.children[part]
			if !ok || child.children == nil {
				child = &gitTreeNode{children: make(map[string]*gitTreeNode)}
				node.children[part] = child
			}
			node = child
		}
		node.children[name] = &gitTreeNode{item: it}
	}
	return hex.EncodeToString(gitObjectSHA1("tree", encodeGitTree(root)))
}

func encodeGitTree(node *gitTreeNode) []byte {
	type encodedEntry struct {
		sortKey []byte
		entry   []byte
	}
	entries := make([]encodedEntry, 0, len(node.children))
	for name, child := range node.children {
		if child.children != nil {
			head := []byte("40000 " + name + "\x00")
			head = append(head, gitObjectSHA1("tree", encodeGitTree(child))...)
			entries = append(entries, encodedEntry{
				sortKey: []byte(name + "/"),
				entry:   head,
			})
		} else if child.item != nil {
			head := []byte(child.item.Mode + " " + name + "\x00")
			raw, err := hex.DecodeString(child.item.SHA)
			if err == nil {
				head = append(head, raw...)
			}
			entries = append(entries, encodedEntry{
				sortKey: []byte(name),
				entry:   head,
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		return bytes.Compare(entries[i].sortKey, entries[j].sortKey) < 0
	})
	var out []byte
	for _, e := range entries {
		out = append(out, e.entry...)
	}
	return out
}

// IsUnhashedLockPath reports whether path lies under .git or node_modules.
func IsUnhashedLockPath(path string) bool {
	parts := strings.Split(path, "/")
	if len(parts) <= 1 {
		return false
	}
	for _, d := range parts[:len(parts)-1] {
		if d == ".git" || d == "node_modules" {
			return true
		}
	}
	return false
}

// LockFileInput pairs a relative path and its bytes for ComputedHash.
type LockFileInput struct {
	Path  string
	Bytes []byte
}

// ComputedHash implements the skills CLI's computeSkillFolderHash: SHA-256 over
// each non-.git/node_modules file's path + bytes sorted in ICU root locale order.
func ComputedHash(files []LockFileInput) string {
	kept := make([]LockFileInput, 0, len(files))
	for _, f := range files {
		if !IsUnhashedLockPath(f.Path) {
			kept = append(kept, f)
		}
	}
	sort.Slice(kept, func(i, j int) bool {
		return localeCmp(kept[i].Path, kept[j].Path) < 0
	})
	h := sha256.New()
	for _, f := range kept {
		hashWrite(h, []byte(f.Path))
		hashWrite(h, f.Bytes)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func localeCmp(a, b string) int {
	const punct = "\t\n\r _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$"
	primary := func(r rune) (uint8, uint32) {
		if r >= 0 && r < 128 {
			c := byte(r) // #nosec G115 -- bounds checked [0, 128)
			if idx := strings.IndexByte(punct, c); idx >= 0 {
				return 0, uint32(idx) // #nosec G115 -- idx in [0, len(punct))
			}
			if c >= '0' && c <= '9' {
				return 1, uint32(c)
			}
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				if c >= 'A' && c <= 'Z' {
					c += 'a' - 'A'
				}
				return 2, uint32(c)
			}
			return 0, 100 + uint32(c)
		}
		if r < 0 {
			return 3, 0
		}
		return 3, uint32(r) // #nosec G115 -- non-negative rune fits in uint32
	}
	ra := []rune(a)
	rb := []rune(b)
	n := len(ra)
	if len(rb) < n {
		n = len(rb)
	}
	for i := range n {
		k1, v1 := primary(ra[i])
		k2, v2 := primary(rb[i])
		if k1 != k2 {
			if k1 < k2 {
				return -1
			}
			return 1
		}
		if v1 != v2 {
			if v1 < v2 {
				return -1
			}
			return 1
		}
	}
	if len(ra) != len(rb) {
		if len(ra) < len(rb) {
			return -1
		}
		return 1
	}
	// Tertiary: lower case before upper case.
	for i := range n {
		ua := ra[i] >= 'A' && ra[i] <= 'Z'
		ub := rb[i] >= 'A' && rb[i] <= 'Z'
		if ua != ub {
			if !ua {
				return -1
			}
			return 1
		}
	}
	return 0
}

// FolderHashes holds both Git tree SHA and skills CLI computedHash for a skill folder.
type FolderHashes struct {
	TreeSHA      string
	ComputedHash string
}

// HashSkillFolder computes both FolderHashes for folder on disk, returning false if
// unreadable or if the folder contains symlinks/non-regular entries.
func HashSkillFolder(folder string) (FolderHashes, bool) {
	tree, err := ReadTree(folder)
	if err != nil {
		return FolderHashes{}, false
	}
	if _, ok := tree.ExactDigest(); !ok {
		return FolderHashes{}, false
	}
	items := make([]TreeItem, 0, len(tree.Files))
	inputs := make([]LockFileInput, 0, len(tree.Files))
	for _, f := range tree.Files {
		mode := "100644"
		if f.Executable {
			mode = "100755"
		}
		items = append(items, TreeItem{
			Path: f.Rel,
			Mode: mode,
			SHA:  GitBlobSHA(f.Bytes),
		})
		inputs = append(inputs, LockFileInput{
			Path:  f.Rel,
			Bytes: f.Bytes,
		})
	}
	return FolderHashes{
		TreeSHA:      GitTreeSHA(items),
		ComputedHash: ComputedHash(inputs),
	}, true
}
