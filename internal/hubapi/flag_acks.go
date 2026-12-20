package hubapi

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	// FlagAcksFile is the filename under <stateDir> holding owner-only
	// SHA-256-pinned scanner flag dismissals.
	FlagAcksFile = "flag-acks.json"

	flagAcksSchemaVersion = 1
	maxAcksFileBytes      = 1024 * 1024
	maxHookManifestBytes  = 256 * 1024
	maxFlagAcks           = 2000
	maxAckKeyBytes        = 256
	maxItemHashBytes      = 64 * 1024 * 1024
	maxItemHashFiles      = 256
	maxAckWalkDepth       = 4
	flagAckDigestDomain   = "mixtape:flag-ack:v1\x00"
)

// AckTargetKind identifies the catalog item kind of a flag dismissal.
type AckTargetKind int

const (
	// AckKindSkill identifies a skill folder.
	AckKindSkill AckTargetKind = iota + 1
	// AckKindInstruction identifies an AGENTS.md or CLAUDE.md instruction file.
	AckKindInstruction
	// AckKindMemory identifies a memory note.
	AckKindMemory
	// AckKindHook identifies a hook folder.
	AckKindHook
)

// AckTarget canonically identifies a catalog item whose content-scanner alerts
// can be dismissed by the hub owner.
type AckTarget struct {
	Kind        AckTargetKind
	SkillHome   catalog.SkillHome
	Scope       kernel.Scope
	Name        kernel.Slug
	FileName    string
	ClaudeLocal bool
	File        string
}

// Key returns the canonical string key stored in flag-acks.json.
func (t AckTarget) Key() string {
	switch t.Kind {
	case AckKindSkill:
		return fmt.Sprintf("skill:%s/%s", t.SkillHome.Key(), t.Name)
	case AckKindInstruction:
		return fmt.Sprintf("instruction:%s/%s", scopeKey(t.Scope), t.FileName)
	case AckKindMemory:
		if t.ClaudeLocal {
			return fmt.Sprintf("memory:%s:claude/%s", scopeKey(t.Scope), t.File)
		}
		return fmt.Sprintf("memory:%s/%s", scopeKey(t.Scope), t.File)
	case AckKindHook:
		return fmt.Sprintf("hook:%s/%s", scopeKey(t.Scope), t.Name)
	default:
		return ""
	}
}

// DefaultHref returns the fallback Hub path for this target.
func (t AckTarget) DefaultHref() string {
	switch t.Kind {
	case AckKindSkill:
		return fmt.Sprintf("/skills/%s/%s", t.SkillHome.Key(), t.Name)
	case AckKindInstruction:
		return fmt.Sprintf("/instructions/%s/%s", scopeKey(t.Scope), t.FileName)
	case AckKindMemory:
		if t.Scope.IsGlobal() {
			return "/memory"
		}
		return fmt.Sprintf("/memory?scope=%s", t.Scope.Project)
	case AckKindHook:
		sk := scopeKey(t.Scope)
		return fmt.Sprintf("/hooks?open=%s/%s#hook-%s-%s", sk, t.Name, sk, t.Name)
	default:
		return "/"
	}
}

// ParseAckTarget validates and parses a canonical dismissal key.
func ParseAckTarget(raw string) (AckTarget, bool) {
	if raw == "" || len(raw) > maxAckKeyBytes {
		return AckTarget{}, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return AckTarget{}, false
		}
	}
	kind, rest, ok := strings.Cut(raw, ":")
	if !ok {
		return AckTarget{}, false
	}
	switch kind {
	case "skill":
		homeStr, nameStr, has := strings.Cut(rest, "/")
		if !has || strings.Contains(nameStr, "/") {
			return AckTarget{}, false
		}
		home, hOK := parseSkillHomeKey(homeStr)
		if !hOK {
			return AckTarget{}, false
		}
		name, err := kernel.NewSlug(nameStr)
		if err != nil {
			return AckTarget{}, false
		}
		return AckTarget{Kind: AckKindSkill, SkillHome: home, Name: name}, true
	case "instruction":
		scopeStr, fileName, has := strings.Cut(rest, "/")
		if !has || (fileName != "AGENTS.md" && fileName != "CLAUDE.md") {
			return AckTarget{}, false
		}
		sc, scOK := parseScopeKey(scopeStr)
		if !scOK || (sc.IsGlobal() && fileName != "AGENTS.md") {
			return AckTarget{}, false
		}
		return AckTarget{Kind: AckKindInstruction, Scope: sc, FileName: fileName}, true
	case "memory":
		scopePart, file, has := strings.Cut(rest, "/")
		if !has {
			return AckTarget{}, false
		}
		var sc kernel.Scope
		claudeLocal := false
		if proj, stripped := strings.CutSuffix(scopePart, ":claude"); stripped {
			slug, err := kernel.NewSlug(proj)
			if err != nil {
				return AckTarget{}, false
			}
			sc = kernel.ProjectScope(slug)
			claudeLocal = true
		} else {
			var scOK bool
			sc, scOK = parseScopeKey(scopePart)
			if !scOK {
				return AckTarget{}, false
			}
		}
		if !validMemoryAckRel(sc, claudeLocal, file) {
			return AckTarget{}, false
		}
		return AckTarget{Kind: AckKindMemory, Scope: sc, ClaudeLocal: claudeLocal, File: file}, true
	case "hook":
		scopeStr, nameStr, has := strings.Cut(rest, "/")
		if !has || strings.Contains(nameStr, "/") {
			return AckTarget{}, false
		}
		sc, scOK := parseScopeKey(scopeStr)
		if !scOK {
			return AckTarget{}, false
		}
		name, err := kernel.NewSlug(nameStr)
		if err != nil {
			return AckTarget{}, false
		}
		return AckTarget{Kind: AckKindHook, Scope: sc, Name: name}, true
	default:
		return AckTarget{}, false
	}
}

func scopeKey(sc kernel.Scope) string {
	if sc.IsGlobal() {
		return "global"
	}
	return string(sc.Project)
}

func parseScopeKey(raw string) (kernel.Scope, bool) {
	if raw == "global" {
		return kernel.GlobalScope(), true
	}
	slug, err := kernel.NewSlug(raw)
	if err != nil {
		return kernel.Scope{}, false
	}
	return kernel.ProjectScope(slug), true
}

func parseSkillHomeKey(raw string) (catalog.SkillHome, bool) {
	switch raw {
	case "private":
		return catalog.PrivateHome(), true
	case "public":
		return catalog.PublicHome(), true
	default:
		slug, err := kernel.NewSlug(raw)
		if err != nil {
			return catalog.SkillHome{}, false
		}
		return catalog.ProjectHome(slug), true
	}
}

func validAckRelPath(rel string) bool {
	if rel == "" || len(rel) > 200 || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") ||
		strings.Contains(rel, "\\") || strings.Contains(rel, "//") {
		return false
	}
	for i := 0; i < len(rel); i++ {
		if rel[i] < 0x20 || rel[i] == 0x7f {
			return false
		}
	}
	parts := strings.Split(rel, "/")
	for _, seg := range parts {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return len(parts) > 0
}

func validMemoryAckRel(sc kernel.Scope, claudeLocal bool, file string) bool {
	if !validAckRelPath(file) || !strings.HasSuffix(file, ".md") {
		return false
	}
	if claudeLocal {
		return !sc.IsGlobal()
	}
	if sc.IsGlobal() {
		return strings.HasPrefix(file, "memory/")
	}
	return strings.HasPrefix(file, fmt.Sprintf("memory/projects/%s/", sc.Project))
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if !isHex {
			return false
		}
	}
	return true
}

// AckEntry is one SHA-256-pinned scanner dismissal persisted in flag-acks.json.
type AckEntry struct {
	SHA256 string `json:"sha256"`
	At     uint64 `json:"at"`
}

type ackFilePayload struct {
	Version uint32              `json:"version"`
	Entries map[string]AckEntry `json:"entries"`
}

// FlagAcks is the owner-only persistent store for SHA-256-pinned scanner flag
// dismissals (`<stateDir>/flag-acks.json`, mode 0600, symlink-refused).
type FlagAcks struct {
	path    string
	mu      sync.Mutex
	entries map[string]AckEntry
}

// OpenFlagAcks opens `<stateDir>/flag-acks.json`. Missing, symlinked,
// oversized, or corrupt files fail closed to an empty dismissal set.
func OpenFlagAcks(stateDir string) *FlagAcks {
	path := filepath.Join(stateDir, FlagAcksFile)
	entries := loadFlagAckEntries(path)
	return &FlagAcks{
		path:    path,
		entries: entries,
	}
}

func loadFlagAckEntries(path string) map[string]AckEntry {
	data, err := safefs.ReadBoundedRegular(path, maxAcksFileBytes)
	if err != nil {
		return map[string]AckEntry{}
	}
	var payload ackFilePayload
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return map[string]AckEntry{}
	}
	if payload.Version != flagAcksSchemaVersion || len(payload.Entries) > maxFlagAcks {
		return map[string]AckEntry{}
	}
	for k, v := range payload.Entries {
		if _, ok := ParseAckTarget(k); !ok || !isLowerHex64(v.SHA256) {
			return map[string]AckEntry{}
		}
	}
	if payload.Entries == nil {
		return map[string]AckEntry{}
	}
	return payload.Entries
}

// Snapshot returns a copy of stored `(key -> sha256)` dismissals.
func (f *FlagAcks) Snapshot() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(f.entries))
	for k, v := range f.entries {
		out[k] = v.SHA256
	}
	return out
}

// Dismiss records a SHA-256-pinned dismissal, persisting atomically (`0600`,
// symlink-refused) before updating memory.
func (f *FlagAcks) Dismiss(key, digest string, at uint64) error {
	if _, ok := ParseAckTarget(key); !ok {
		return errors.New("invalid item key")
	}
	if !isLowerHex64(digest) {
		return errors.New("invalid content digest")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.entries[key]; !exists && len(f.entries) >= maxFlagAcks {
		return fmt.Errorf("dismissal store is full (%d items)", maxFlagAcks)
	}
	candidate := make(map[string]AckEntry, len(f.entries)+1)
	for k, v := range f.entries {
		candidate[k] = v
	}
	candidate[key] = AckEntry{SHA256: digest, At: at}
	if err := saveFlagAckEntries(f.path, candidate); err != nil {
		return err
	}
	f.entries = candidate
	return nil
}

// Restore removes a stored dismissal if present.
func (f *FlagAcks) Restore(key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.entries[key]; !exists {
		return false, nil
	}
	candidate := make(map[string]AckEntry, len(f.entries))
	for k, v := range f.entries {
		if k != key {
			candidate[k] = v
		}
	}
	if err := saveFlagAckEntries(f.path, candidate); err != nil {
		return false, err
	}
	f.entries = candidate
	return true, nil
}

func saveFlagAckEntries(path string, entries map[string]AckEntry) error {
	payload := ackFilePayload{
		Version: flagAcksSchemaVersion,
		Entries: entries,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	if int64(len(data)) > maxAcksFileBytes {
		return errors.New("flag-acks.json exceeds size cap")
	}
	return safefs.WriteAtomicPath(path, data, 0o600)
}

type hashedFile struct {
	rel  string
	path string
}

func projectRootFor(sources store.Sources, slug kernel.Slug) (string, bool) {
	for _, p := range sources.Projects {
		if p.Name == slug {
			return p.Root, true
		}
	}
	return "", false
}

func resolveReadableAckFile(root, path string, allowSymlink bool) (string, bool) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return "", false
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		if !allowSymlink {
			return "", false
		}
		canonRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			return "", false
		}
		canonFile, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", false
		}
		rel, err := filepath.Rel(canonRoot, canonFile)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return "", false
		}
		for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
			if seg == "" || strings.HasPrefix(seg, ".") {
				return "", false
			}
		}
		info, err := os.Stat(canonFile)
		if err != nil || !info.Mode().IsRegular() {
			return "", false
		}
		return canonFile, true
	}
	if linfo.Mode().IsRegular() {
		return path, true
	}
	return "", false
}

func walkRegularAckFiles(dir, prefix string, depth int, out *[]hashedFile) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		info, err := os.Lstat(full)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		if info.Mode().IsRegular() {
			if len(*out) >= maxItemHashFiles {
				return false
			}
			*out = append(*out, hashedFile{rel: rel, path: full})
		} else if info.IsDir() && depth+1 < maxAckWalkDepth {
			if !walkRegularAckFiles(full, rel, depth+1, out) {
				return false
			}
		}
	}
	return true
}

func hashAckFiles(key string, files []hashedFile) (string, bool) {
	h := sha256.New()
	_, _ = h.Write([]byte(flagAckDigestDomain))
	writeU64BE(h, uint64(len(key)))
	_, _ = h.Write([]byte(key))
	writeU64BE(h, uint64(len(files)))

	var total uint64
	buf := make([]byte, 8192)
	for _, f := range files {
		info, err := os.Stat(f.path)
		if err != nil || !info.Mode().IsRegular() {
			return "", false
		}
		size := info.Size()
		if size < 0 {
			return "", false
		}
		uSize := uint64(size)
		if total+uSize > maxItemHashBytes {
			return "", false
		}
		total += uSize
		writeU64BE(h, uint64(len(f.rel)))
		_, _ = h.Write([]byte(f.rel))
		writeU64BE(h, uSize)

		fh, err := os.Open(f.path)
		if err != nil {
			return "", false
		}
		var readBytes uint64
		for {
			n, rerr := fh.Read(buf)
			if n > 0 {
				readBytes += uint64(n)
				if readBytes > uSize {
					ignoreErr(fh.Close())
					return "", false
				}
				_, wErr := h.Write(buf[:n])
				ignoreErr(wErr)
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				ignoreErr(fh.Close())
				return "", false
			}
		}
		ignoreErr(fh.Close())
		if readBytes != uSize {
			return "", false
		}
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func writeU64BE(w io.Writer, v uint64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	_, wErr := w.Write(b[:])
	ignoreErr(wErr)
}

// DigestTarget computes the deterministic SHA-256 digest of all scanned files
// belonging to target (matching crates/mixtape-web/src/flag_acks.rs).
func DigestTarget(sources store.Sources, target AckTarget) (string, bool) {
	key := target.Key()
	switch target.Kind {
	case AckKindSkill:
		var repoRoot, dir string
		switch target.SkillHome.Kind {
		case catalog.SkillHomePrivate:
			repoRoot = sources.Knowledge
			dir = filepath.Join(sources.Knowledge, "skills", string(target.Name))
		case catalog.SkillHomePublic:
			if sources.PublicSkills == "" {
				return "", false
			}
			repoRoot = sources.PublicSkills
			dir = filepath.Join(sources.PublicSkills, string(target.Name))
		case catalog.SkillHomeProject:
			proj, ok := projectRootFor(sources, target.SkillHome.Project)
			if !ok {
				return "", false
			}
			repoRoot = proj
			dir = filepath.Join(proj, ".agents", "skills", string(target.Name))
		default:
			return "", false
		}
		dinfo, err := os.Lstat(dir)
		if err != nil || dinfo.Mode()&os.ModeSymlink != 0 || !dinfo.IsDir() {
			return "", false
		}
		skillMD, ok := resolveReadableAckFile(repoRoot, filepath.Join(dir, "SKILL.md"), true)
		if !ok {
			return "", false
		}
		var files []hashedFile
		if !walkRegularAckFiles(dir, "", 0, &files) {
			return "", false
		}
		filtered := files[:0]
		for _, f := range files {
			if f.rel != "SKILL.md" {
				filtered = append(filtered, f)
			}
		}
		filtered = append(filtered, hashedFile{rel: "SKILL.md", path: skillMD})
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].rel < filtered[j].rel })
		return hashAckFiles(key, filtered)

	case AckKindInstruction:
		var root string
		if target.Scope.IsGlobal() {
			root = sources.Knowledge
		} else {
			var ok bool
			root, ok = projectRootFor(sources, target.Scope.Project)
			if !ok {
				return "", false
			}
		}
		resolved, ok := resolveReadableAckFile(root, filepath.Join(root, target.FileName), true)
		if !ok {
			return "", false
		}
		return hashAckFiles(key, []hashedFile{{rel: target.FileName, path: resolved}})

	case AckKindMemory:
		var root string
		if target.ClaudeLocal {
			if target.Scope.IsGlobal() {
				return "", false
			}
			proj, ok := projectRootFor(sources, target.Scope.Project)
			if !ok {
				return "", false
			}
			root = harness.ClaudeProjectMemory(sources.Home, proj)
		} else {
			root = sources.Knowledge
		}
		resolved, ok := resolveReadableAckFile(root, filepath.Join(root, filepath.FromSlash(target.File)), true)
		if !ok {
			return "", false
		}
		return hashAckFiles(key, []hashedFile{{rel: target.File, path: resolved}})

	case AckKindHook:
		return digestHookTarget(sources, target.Scope, target.Name, key)
	default:
		return "", false
	}
}

func digestHookTarget(sources store.Sources, scope kernel.Scope, name kernel.Slug, key string) (string, bool) {
	var repoRoot, dir string
	if scope.IsGlobal() {
		repoRoot = sources.Knowledge
		dir = filepath.Join(sources.Knowledge, "hooks", string(name))
	} else {
		proj, ok := projectRootFor(sources, scope.Project)
		if !ok {
			return "", false
		}
		repoRoot = proj
		dir = filepath.Join(proj, ".agents", "hooks", string(name))
	}
	dinfo, err := os.Lstat(dir)
	if err != nil || dinfo.Mode()&os.ModeSymlink != 0 || !dinfo.IsDir() {
		return "", false
	}
	hookTOML, ok := resolveReadableAckFile(repoRoot, filepath.Join(dir, "hook.toml"), true)
	if !ok {
		return "", false
	}
	var files []hashedFile
	if !walkRegularAckFiles(dir, "", 0, &files) {
		return "", false
	}
	filtered := files[:0]
	for _, f := range files {
		if f.rel != "hook.toml" {
			filtered = append(filtered, f)
		}
	}
	filtered = append(filtered, hashedFile{rel: "hook.toml", path: hookTOML})

	manifestData, err := safefs.ReadBoundedRegular(hookTOML, maxHookManifestBytes)
	if err != nil {
		return "", false
	}
	if manifest, perr := store.ParseHookManifest(string(manifestData)); perr == nil {
		run := manifest.Run
		plainName := run != "" && !strings.ContainsAny(run, `/\`) && !strings.HasPrefix(run, ".")
		if plainName && run != "hook.toml" {
			runPath := filepath.Join(dir, run)
			if _, lerr := os.Lstat(runPath); lerr == nil {
				resolvedRun, rok := resolveReadableAckFile(dir, runPath, true)
				if !rok {
					return "", false
				}
				next := filtered[:0]
				for _, f := range filtered {
					if f.rel != run {
						next = append(next, f)
					}
				}
				filtered = append(next, hashedFile{rel: run, path: resolvedRun})
			}
		}
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].rel < filtered[j].rel })
	return hashAckFiles(key, filtered)
}

// ActiveDismissals evaluates which currently flagged catalog items have a
// matching SHA-256 dismissal in acks.
func ActiveDismissals(sources store.Sources, cat *catalog.StoreCatalog, acks *FlagAcks) map[string]struct{} {
	dismissed := map[string]struct{}{}
	if cat == nil || acks == nil {
		return dismissed
	}
	stored := acks.Snapshot()
	if len(stored) == 0 {
		return dismissed
	}
	check := func(target AckTarget) {
		key := target.Key()
		expected, exists := stored[key]
		if !exists {
			return
		}
		if got, ok := DigestTarget(sources, target); ok && got == expected {
			dismissed[key] = struct{}{}
		}
	}
	for _, sk := range cat.Skills {
		if len(sk.Flags) > 0 {
			check(AckTarget{Kind: AckKindSkill, SkillHome: sk.Home, Name: sk.Name})
		}
	}
	for _, inst := range cat.Instructions {
		if len(inst.Flags) > 0 {
			check(AckTarget{Kind: AckKindInstruction, Scope: inst.Scope, FileName: inst.FileName})
		}
	}
	for _, mem := range cat.Memory {
		if len(mem.Flags) > 0 {
			claudeLocal := mem.KeptBy != nil && *mem.KeptBy == kernel.HarnessClaudeCode
			check(AckTarget{Kind: AckKindMemory, Scope: mem.Scope, ClaudeLocal: claudeLocal, File: mem.File})
		}
	}
	for _, h := range cat.Hooks {
		if len(h.Flags) > 0 {
			check(AckTarget{Kind: AckKindHook, Scope: h.Scope, Name: h.Name})
		}
	}
	return dismissed
}

// DismissItem computes a fresh SHA-256 digest of rawKey on disk and records it
// in acks. Owner-only; never called from MCP tools.
func DismissItem(sources store.Sources, acks *FlagAcks, rawKey string, now uint64) (AckTarget, error) {
	target, ok := ParseAckTarget(rawKey)
	if !ok {
		return AckTarget{}, errors.New("invalid item key")
	}
	digest, ok := DigestTarget(sources, target)
	if !ok {
		return AckTarget{}, os.ErrNotExist
	}
	if err := acks.Dismiss(target.Key(), digest, now); err != nil {
		return AckTarget{}, err
	}
	return target, nil
}

// RestoreItem removes a dismissal for rawKey from acks.
func RestoreItem(acks *FlagAcks, rawKey string) (AckTarget, error) {
	target, ok := ParseAckTarget(rawKey)
	if !ok {
		return AckTarget{}, errors.New("invalid item key")
	}
	if _, err := acks.Restore(target.Key()); err != nil {
		return AckTarget{}, err
	}
	return target, nil
}
