package hubapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	adminSkillUpdateMaxFiles      = store.MaxTreeFiles
	adminSkillUpdateMaxTotalBytes = int64(32 << 20)
)

type adminGHTreeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Size int64  `json:"size"`
}

type adminGHTreeResp struct {
	SHA       string             `json:"sha"`
	Truncated bool               `json:"truncated"`
	Tree      []adminGHTreeEntry `json:"tree"`
}

type adminGHBlobResp struct {
	SHA      string `json:"sha"`
	Size     int64  `json:"size"`
	Encoding string `json:"encoding"`
	Content  string `json:"content"`
}

type adminSkillUpdateItem struct {
	Home        catalog.SkillHome
	HomeKey     string
	Name        kernel.Slug
	Source      string
	GitRef      string
	Folder      string
	Status      string // "up_to_date", "clean", "conflict", "flagged", "error"
	StateLabel  string
	ClassShort  string
	Detail      string
	Flags       []string
	LocalPin    string
	BaselinePin string
	UpstreamPin string
	Blobs       []adminGHTreeEntry
}

func (i adminSkillUpdateItem) canApply() bool {
	return i.Status == "clean"
}

func (i adminSkillUpdateItem) canOverwrite() bool {
	return i.Status == "conflict"
}

type adminSkillUpdatesCache struct {
	mu      sync.Mutex
	checked bool
	items   []adminSkillUpdateItem
}

func (s *State) getSkillUpdatesCache() *adminSkillUpdatesCache {
	return &s.skillUpdates
}

func (s *State) adminGlobalLock() (*store.LockFile, string) {
	var candidates []string
	if s.Sources.Home != "" {
		candidates = append(candidates,
			store.GlobalLockPath(s.Sources.Home),
			filepath.Join(s.Sources.Home, ".local", "state", "skills", ".skill-lock.json"),
		)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" {
		if s.Sources.Home == "" || strings.HasPrefix(filepath.Clean(xdg), filepath.Clean(s.Sources.Home)+string(filepath.Separator)) {
			candidates = append(candidates, filepath.Join(xdg, "skills", ".skill-lock.json"))
		}
	}
	for _, p := range candidates {
		if lf, err := store.ReadLockFile(p, store.LockKindGlobal); err == nil && lf != nil && len(lf.Records) > 0 {
			return lf, p
		}
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil { // #nosec G703 -- p is derived from hub Sources.Home or verified child of Sources.Home
			if lf, rErr := store.ReadLockFile(p, store.LockKindGlobal); rErr == nil && lf != nil {
				return lf, p
			}
		}
	}
	if len(candidates) > 0 {
		return store.FreshLockFile(candidates[0], store.LockKindGlobal), candidates[0]
	}
	return nil, ""
}

func (s *State) adminSkillRepoRoot(home catalog.SkillHome) (string, catalog.RepoKind, bool) {
	switch home.Kind {
	case catalog.SkillHomePrivate:
		return s.Sources.Knowledge, catalog.RepoKnowledge{}, s.Sources.Knowledge != ""
	case catalog.SkillHomePublic:
		return s.Sources.PublicSkills, catalog.RepoPublicSkills{}, s.Sources.PublicSkills != ""
	case catalog.SkillHomeProject:
		root, ok := projectRootFor(s.Sources, home.Project)
		return root, catalog.RepoProject{Slug: home.Project}, ok
	default:
		return "", nil, false
	}
}

func adminSkillFolderRel(home catalog.SkillHome, name kernel.Slug) string {
	switch home.Kind {
	case catalog.SkillHomePrivate:
		return "skills/" + name.String()
	case catalog.SkillHomePublic:
		return name.String()
	case catalog.SkillHomeProject:
		return ".agents/skills/" + name.String()
	default:
		return "skills/" + name.String()
	}
}

func (s *State) adminSkillLockRecord(sk catalog.Skill, globalLock *store.LockFile) (store.LockRecord, bool) {
	switch sk.Home.Kind {
	case catalog.SkillHomePrivate:
		if globalLock != nil {
			if rec, ok := globalLock.Records[sk.Name.String()]; ok && rec.Source != "" {
				return rec, true
			}
		}
	case catalog.SkillHomeProject:
		if root, _, ok := s.adminSkillRepoRoot(sk.Home); ok {
			if lf, err := store.ReadLockFile(store.ProjectLockPath(root), store.LockKindProject); err == nil && lf != nil {
				if rec, okR := lf.Records[sk.Name.String()]; okR && rec.Source != "" {
					return rec, true
				}
			}
		}
	case catalog.SkillHomePublic:
	}
	return store.LockRecord{}, false
}

func parseAdminGitHubSource(raw string) (owner, repo, ref string, err error) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimSuffix(trimmed, ".git")
	trimmed = strings.TrimSuffix(trimmed, "/")
	if strings.Contains(trimmed, "://") {
		if !strings.HasPrefix(trimmed, "https://github.com/") {
			return "", "", "", errors.New("only https://github.com/owner/repo URLs (or owner/repo) are supported")
		}
		trimmed = strings.TrimPrefix(trimmed, "https://github.com/")
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 || !validAdminGHSeg(parts[0]) || !validAdminGHSeg(parts[1]) {
		return "", "", "", errors.New("only https://github.com/owner/repo URLs (or owner/repo) are supported")
	}
	owner, repo = parts[0], parts[1]
	if len(parts) >= 4 && (parts[2] == "tree" || parts[2] == "blob") {
		ref = parts[3]
	}
	return owner, repo, ref, nil
}

func validAdminGHSeg(seg string) bool {
	if seg == "" || seg == "." || seg == ".." || len(seg) > 100 {
		return false
	}
	for i := range len(seg) {
		c := seg[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func (s *State) adminFetchGHTree(ctx context.Context, owner, repo, gitRef string) (*adminGHTreeResp, error) {
	if gitRef == "" {
		gitRef = "HEAD"
	}
	if verr := validateGitHubRef(gitRef); verr != nil {
		return nil, errors.New("git_ref contains invalid characters or path segments")
	}
	base := strings.TrimRight(strings.TrimSpace(s.GitHubAPIBase), "/")
	if base == "" {
		base = "https://api.github.com"
	}
	refSegs := strings.Split(gitRef, "/")
	for i, seg := range refSegs {
		refSegs[i] = url.PathEscape(seg)
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s?recursive=1", base, url.PathEscape(owner), url.PathEscape(repo), strings.Join(refSegs, "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil) // #nosec G704 -- GitHubFetchClient enforces allowlisted host/redirects
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mixtape-hub")
	resp, err := s.GitHubFetchClient().Do(req) // #nosec G704 -- GitHubFetchClient enforces allowlisted host/redirects
	if err != nil {
		return nil, fmt.Errorf("could not reach GitHub: %w", err)
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github returned HTTP %d for %s/%s", resp.StatusCode, owner, repo)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var out adminGHTreeResp
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("invalid GitHub tree response")
	}
	if out.Truncated {
		return nil, fmt.Errorf("GitHub truncated the file tree for %s/%s; refusing incomplete skill update", owner, repo)
	}
	return &out, nil
}

func (s *State) adminFetchGHBlob(ctx context.Context, owner, repo, sha string, totalBytes *int64) ([]byte, error) {
	if !kernel.IsHex(sha, 40) {
		return nil, errors.New("invalid blob SHA from GitHub")
	}
	if totalBytes != nil && *totalBytes >= adminSkillUpdateMaxTotalBytes {
		return nil, fmt.Errorf("upstream download exceeded %d MB aggregate cap", adminSkillUpdateMaxTotalBytes>>20)
	}
	base := strings.TrimRight(strings.TrimSpace(s.GitHubAPIBase), "/")
	if base == "" {
		base = "https://api.github.com"
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/git/blobs/%s", base, url.PathEscape(owner), url.PathEscape(repo), sha)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil) // #nosec G704 -- GitHubFetchClient enforces allowlisted host/redirects
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mixtape-hub")
	resp, err := s.GitHubFetchClient().Do(req) // #nosec G704 -- GitHubFetchClient enforces allowlisted host/redirects
	if err != nil {
		return nil, fmt.Errorf("could not reach GitHub: %w", err)
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github returned HTTP %d fetching blob", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var blob adminGHBlobResp
	if uErr := json.Unmarshal(body, &blob); uErr != nil {
		return nil, errors.New("invalid GitHub blob response")
	}
	var raw []byte
	switch strings.ToLower(strings.TrimSpace(blob.Encoding)) {
	case "base64":
		raw, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(blob.Content, "\n", ""))
		if err != nil {
			return nil, errors.New("invalid base64 blob from GitHub")
		}
	case "utf-8", "utf8":
		raw = []byte(blob.Content)
	default:
		return nil, fmt.Errorf("unsupported GitHub blob encoding %q", blob.Encoding)
	}
	if !strings.EqualFold(store.GitBlobSHA(raw), sha) {
		return nil, errors.New("blob integrity check failed: GitHub blob SHA mismatch")
	}
	if totalBytes != nil {
		*totalBytes += int64(len(raw))
		if *totalBytes > adminSkillUpdateMaxTotalBytes {
			return nil, fmt.Errorf("upstream download exceeded %d MB aggregate cap", adminSkillUpdateMaxTotalBytes>>20)
		}
	}
	return raw, nil
}

func adminValidateTreeEntry(rel string, e adminGHTreeEntry) error {
	if e.Type != "blob" || (e.Mode != "100644" && e.Mode != "100755") {
		switch {
		case e.Mode == "120000":
			return fmt.Errorf("refusing symlink %s; only regular files are allowed", rel)
		case e.Mode == "160000" || e.Type == "commit":
			return fmt.Errorf("refusing submodule %s; only regular files are allowed", rel)
		default:
			return fmt.Errorf("refusing unsupported git entry %s (type %q, mode %q)", rel, e.Type, e.Mode)
		}
	}
	return nil
}

func adminFolderTreeEntries(tree *adminGHTreeResp, folder string) (string, []adminGHTreeEntry, error) {
	cleanFolder := strings.TrimSuffix(folder, "/")
	prefix := ""
	if cleanFolder != "" {
		prefix = cleanFolder + "/"
	}
	var treeSHA string
	var blobs []adminGHTreeEntry
	for _, e := range tree.Tree {
		if cleanFolder != "" && e.Path == cleanFolder {
			if e.Type == "tree" && e.Mode == "040000" {
				treeSHA = e.SHA
				continue
			}
			return "", nil, adminValidateTreeEntry(cleanFolder, e)
		}
		if prefix == "" {
			if strings.Contains(e.Path, "/") {
				continue
			}
			if e.Type == "tree" && e.Mode == "040000" {
				continue
			}
			if err := adminValidateTreeEntry(e.Path, e); err != nil {
				return "", nil, err
			}
			blobs = append(blobs, e)
		} else if strings.HasPrefix(e.Path, prefix) {
			rel := strings.TrimPrefix(e.Path, prefix)
			if rel == "" {
				continue
			}
			if e.Type == "tree" && e.Mode == "040000" {
				continue
			}
			if err := adminValidateTreeEntry(rel, e); err != nil {
				return "", nil, err
			}
			blobs = append(blobs, e)
		}
	}
	if treeSHA == "" && len(blobs) > 0 {
		items := make([]store.TreeItem, 0, len(blobs))
		for _, b := range blobs {
			items = append(items, store.TreeItem{
				Path: strings.TrimPrefix(b.Path, prefix),
				Mode: b.Mode,
				SHA:  b.SHA,
			})
		}
		treeSHA = store.GitTreeSHA(items)
	}
	return treeSHA, blobs, nil
}

func adminSkillFolderFromLock(rec store.LockRecord, name string) string {
	sp := strings.TrimSpace(rec.SkillPath)
	sp = strings.TrimSuffix(sp, "/SKILL.md")
	sp = strings.TrimSuffix(sp, "SKILL.md")
	sp = strings.Trim(sp, "/")
	if sp != "" {
		return sp
	}
	return "skills/" + name
}

func adminBatchUpdatesJSON(checked bool, items []adminSkillUpdateItem) map[string]any {
	applicable := 0
	conflicts := 0
	rendered := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if it.Status == "up_to_date" {
			continue
		}
		if it.canApply() {
			applicable++
		}
		if it.canOverwrite() {
			conflicts++
		}
		flags := it.Flags
		if flags == nil {
			flags = []string{}
		}
		rendered = append(rendered, map[string]any{
			"home":          it.HomeKey,
			"name":          it.Name.String(),
			"source":        it.Source,
			"state":         it.StateLabel,
			"class":         it.ClassShort,
			"detail":        it.Detail,
			"flags":         flags,
			"can_apply":     it.canApply(),
			"can_overwrite": it.canOverwrite(),
		})
	}
	return map[string]any{
		"checked":    checked,
		"applicable": applicable,
		"conflicts":  conflicts,
		"updates":    rendered,
	}
}

func (s *State) runAdminSkillUpdatesCheck(ctx context.Context) (bool, []adminSkillUpdateItem, error) {
	cat, err := s.Catalog()
	if err != nil {
		return false, nil, err
	}
	globalLock, _ := s.adminGlobalLock()
	type repoKey struct {
		owner, repo, ref string
	}
	trees := map[repoKey]*adminGHTreeResp{}
	treeErrs := map[repoKey]error{}
	var items []adminSkillUpdateItem
	var totalBytes int64

	for _, sk := range cat.Skills {
		rec, hasRec := s.adminSkillLockRecord(sk, globalLock)
		src := rec.Source
		if src == "" && sk.Source != nil {
			src = *sk.Source
		}
		if src == "" {
			continue
		}
		owner, repo, ref, pErr := parseAdminGitHubSource(src)
		if pErr != nil {
			continue
		}
		if rec.GitRef != "" {
			ref = rec.GitRef
		}
		homeKey := sk.Home.Key()
		if ref != "" {
			if verr := validateGitHubRef(ref); verr != nil {
				items = append(items, adminSkillUpdateItem{
					Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
					Status: "error", StateLabel: "Error", ClassShort: "error", Detail: "Invalid git ref in lockfile.",
				})
				continue
			}
		}
		rk := repoKey{owner, repo, ref}
		tree, seen := trees[rk]
		tErr := treeErrs[rk]
		if !seen && tErr == nil {
			tree, tErr = s.adminFetchGHTree(ctx, owner, repo, ref)
			trees[rk] = tree
			treeErrs[rk] = tErr
		}
		if tErr != nil || tree == nil {
			detail := "Check failed."
			if tErr != nil {
				detail = tErr.Error()
			}
			items = append(items, adminSkillUpdateItem{
				Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
				Status: "error", StateLabel: "Error", ClassShort: "error", Detail: detail,
			})
			continue
		}
		folder := adminSkillFolderFromLock(rec, sk.Name.String())
		upSHA, blobs, folderErr := adminFolderTreeEntries(tree, folder)
		if folderErr != nil {
			items = append(items, adminSkillUpdateItem{
				Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
				Status: "flagged", StateLabel: "Flagged", ClassShort: "flagged",
				Detail: folderErr.Error(), Flags: []string{folderErr.Error()},
			})
			continue
		}
		if upSHA == "" || len(blobs) == 0 {
			items = append(items, adminSkillUpdateItem{
				Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
				Status: "error", StateLabel: "Error", ClassShort: "error", Detail: "Skill folder not found upstream.",
			})
			continue
		}
		if len(blobs) > adminSkillUpdateMaxFiles {
			items = append(items, adminSkillUpdateItem{
				Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
				Status: "error", StateLabel: "Error", ClassShort: "error", Detail: fmt.Sprintf("Skill exceeds maximum file count (%d).", adminSkillUpdateMaxFiles),
			})
			continue
		}
		root, _, hasRoot := s.adminSkillRepoRoot(sk.Home)
		localSHA := ""
		if hasRoot {
			if fh, okH := store.HashSkillFolder(filepath.Join(root, filepath.FromSlash(adminSkillFolderRel(sk.Home, sk.Name)))); okH {
				localSHA = fh.TreeSHA
			}
		}
		baseline := rec.SkillFolderHash
		if !hasRec {
			baseline = localSHA
		}
		if upSHA == localSHA || (baseline != "" && upSHA == baseline) {
			items = append(items, adminSkillUpdateItem{
				Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
				GitRef: ref, Folder: folder, Status: "up_to_date", StateLabel: "Up to date", ClassShort: "up_to_date",
				LocalPin: localSHA, BaselinePin: baseline, UpstreamPin: upSHA, Blobs: blobs,
			})
			continue
		}

		// Inspect upstream files for non-regular modes, executable scripts, auto-starting files, secrets, and scanner flags.
		prefix := strings.TrimSuffix(folder, "/") + "/"
		var flags []string
		hasSecret := false
		hasSkillMD := false
		var skillBytes int64
		var fetchErr error
		for _, b := range blobs {
			rel := strings.TrimPrefix(b.Path, prefix)
			if err := adminValidateTreeEntry(rel, b); err != nil {
				flags = append(flags, err.Error())
				continue
			}
			if err := store.CheckSkillFilePath(rel); err != nil || !store.IsSafeLockRel(rel) {
				flags = append(flags, "unsafe path: "+rel)
				continue
			}
			if b.Mode == "100755" {
				flags = append(flags, "executable script: "+rel)
			}
			if harness.StartsByItself(strings.Split(rel, "/")) {
				flags = append(flags, "auto-starting file: "+rel)
			}
			raw, bErr := s.adminFetchGHBlob(ctx, owner, repo, b.SHA, &totalBytes)
			if bErr != nil {
				fetchErr = bErr
				break
			}
			skillBytes += int64(len(raw))
			if skillBytes > store.MaxTreeBytes {
				fetchErr = fmt.Errorf("skill exceeds maximum size (%d bytes)", store.MaxTreeBytes)
				break
			}
			if rel == "SKILL.md" {
				hasSkillMD = true
				if !utf8.Valid(raw) {
					flags = append(flags, "SKILL.md is not valid UTF-8")
				} else if tErr := store.CheckSkillFileText(rel, string(raw)); tErr != nil {
					flags = append(flags, tErr.Error())
				}
			}
			if utf8.Valid(raw) {
				txt := string(raw)
				if NoSecret(rel, txt) != nil {
					hasSecret = true
					flags = append(flags, rel+": looks like a secret")
				}
				for _, fl := range scan.Scan(txt, scan.FormatOf(rel)) {
					flags = append(flags, rel+": "+fl.Label)
				}
			}
		}
		if fetchErr != nil {
			items = append(items, adminSkillUpdateItem{
				Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
				Status: "error", StateLabel: "Error", ClassShort: "error", Detail: fetchErr.Error(),
			})
			continue
		}
		if !hasSkillMD {
			flags = append(flags, "missing SKILL.md")
		}
		if len(flags) > 0 || hasSecret {
			items = append(items, adminSkillUpdateItem{
				Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
				GitRef: ref, Folder: folder, Status: "flagged", StateLabel: "Flagged", ClassShort: "flagged",
				Detail: flags[0], Flags: flags,
				LocalPin: localSHA, BaselinePin: baseline, UpstreamPin: upSHA, Blobs: blobs,
			})
			continue
		}
		if baseline != "" && localSHA != "" && localSHA != baseline {
			items = append(items, adminSkillUpdateItem{
				Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
				GitRef: ref, Folder: folder, Status: "conflict", StateLabel: "Conflict", ClassShort: "conflict",
				Detail:   "Local edits conflict with upstream update.",
				LocalPin: localSHA, BaselinePin: baseline, UpstreamPin: upSHA, Blobs: blobs,
			})
			continue
		}
		items = append(items, adminSkillUpdateItem{
			Home: sk.Home, HomeKey: homeKey, Name: sk.Name, Source: owner + "/" + repo,
			GitRef: ref, Folder: folder, Status: "clean", StateLabel: "Clean update", ClassShort: "clean",
			Detail:   fmt.Sprintf("%d file(s)", len(blobs)),
			LocalPin: localSHA, BaselinePin: baseline, UpstreamPin: upSHA, Blobs: blobs,
		})
	}

	cache := s.getSkillUpdatesCache()
	cache.mu.Lock()
	cache.checked = true
	cache.items = append([]adminSkillUpdateItem(nil), items...)
	cache.mu.Unlock()
	return true, items, nil
}

// HandleAdminSkillsUpdatesGet serves `GET /api/admin/skills/updates`.
func (s *State) HandleAdminSkillsUpdatesGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	cache := s.getSkillUpdatesCache()
	cache.mu.Lock()
	checked := cache.checked
	items := append([]adminSkillUpdateItem(nil), cache.items...)
	cache.mu.Unlock()
	writeJSON(w, http.StatusOK, adminBatchUpdatesJSON(checked, items))
}

// HandleAdminSkillsUpdatesCheck serves `POST /api/admin/skills/updates/check`.
func (s *State) HandleAdminSkillsUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	checked, items, err := s.runAdminSkillUpdatesCheck(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "Checking GitHub for updates failed.")
		return
	}
	writeJSON(w, http.StatusOK, adminBatchUpdatesJSON(checked, items))
}

type adminSkillsUpdatesApplyReq struct {
	Names              []string `json:"names,omitempty"`
	Name               string   `json:"name,omitempty"`
	All                bool     `json:"all,omitempty"`
	OverwriteConflicts bool     `json:"overwrite_conflicts,omitempty"`
}

// HandleAdminSkillsUpdatesApply serves `POST /api/admin/skills/updates/apply`.
func (s *State) HandleAdminSkillsUpdatesApply(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminSkillsUpdatesApplyReq
	if err := decodeOptionalBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid apply request.")
		return
	}
	wanted := make([]string, 0, len(req.Names)+1)
	for _, n := range req.Names {
		if t := strings.TrimSpace(n); t != "" {
			wanted = append(wanted, t)
		}
	}
	if t := strings.TrimSpace(req.Name); t != "" && !slices.Contains(wanted, t) {
		wanted = append(wanted, t)
	}

	cache := s.getSkillUpdatesCache()
	cache.mu.Lock()
	checked := cache.checked
	cached := append([]adminSkillUpdateItem(nil), cache.items...)
	cache.mu.Unlock()

	if !checked {
		writeJSONError(w, http.StatusConflict, "Check for updates first (`mxtp skills updates check`).")
		return
	}

	type selectedSkillKey struct {
		home string
		name string
	}
	var selected []adminSkillUpdateItem
	selectedKeys := map[selectedSkillKey]struct{}{}
	selectedNames := map[string]struct{}{}
	for _, it := range cached {
		allowed := it.canApply() || (req.OverwriteConflicts && it.canOverwrite())
		if !allowed {
			continue
		}
		if len(wanted) > 0 && !slices.Contains(wanted, it.Name.String()) {
			continue
		}
		selected = append(selected, it)
		selectedKeys[selectedSkillKey{home: it.HomeKey, name: it.Name.String()}] = struct{}{}
		selectedNames[it.Name.String()] = struct{}{}
	}
	for _, wName := range wanted {
		if _, found := selectedNames[wName]; !found {
			isConflict := false
			for _, it := range cached {
				if it.Name.String() == wName && it.canOverwrite() {
					isConflict = true
					break
				}
			}
			if isConflict {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s has local conflicts; pass --overwrite-conflicts to replace local edits with upstream, or review it on the hub's updates page.", wName))
			} else {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s has no update that applies cleanly; review it on the hub's updates page.", wName))
			}
			return
		}
	}
	if len(selected) == 0 {
		s.writeSavedResponse(r.Context(), w, store.ChangeOutcome{}, nil)
		return
	}

	// Fetch blobs and re-verify pin & safety before committing.
	type readySkill struct {
		item     adminSkillUpdateItem
		root     string
		repoKind catalog.RepoKind
		rel      string
		tree     store.Tree
		computed string
	}
	var ready []readySkill
	var totalBytes int64
	for _, it := range selected {
		root, repoKind, hasRoot := s.adminSkillRepoRoot(it.Home)
		if !hasRoot {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("Cannot locate repository for %s.", it.Name))
			return
		}
		rel := adminSkillFolderRel(it.Home, it.Name)
		if fh, okH := store.HashSkillFolder(filepath.Join(root, filepath.FromSlash(rel))); okH {
			if it.LocalPin != "" && fh.TreeSHA != it.LocalPin {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s changed on disk since the last check; run `mxtp skills updates check` again.", it.Name))
				return
			}
		}
		owner, repo, _, pErr := parseAdminGitHubSource(it.Source)
		if pErr != nil {
			writeJSONError(w, http.StatusConflict, pErr.Error())
			return
		}
		prefix := strings.TrimSuffix(it.Folder, "/") + "/"
		if len(it.Blobs) > adminSkillUpdateMaxFiles {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s exceeds maximum file count (%d).", it.Name, adminSkillUpdateMaxFiles))
			return
		}
		tree := store.Tree{}
		var lockInputs []store.LockFileInput
		var skillBytes int64
		hasSkillMD := false
		for _, b := range it.Blobs {
			fileRel := strings.TrimPrefix(b.Path, prefix)
			if err := adminValidateTreeEntry(fileRel, b); err != nil {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s: %v", it.Name, err))
				return
			}
			if err := store.CheckSkillFilePath(fileRel); err != nil || !store.IsSafeLockRel(fileRel) {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s contains unsafe path %q.", it.Name, fileRel))
				return
			}
			if b.Mode == "100755" || harness.StartsByItself(strings.Split(fileRel, "/")) {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s contains a script or auto-starting file and requires hub review.", it.Name))
				return
			}
			raw, bErr := s.adminFetchGHBlob(r.Context(), owner, repo, b.SHA, &totalBytes)
			if bErr != nil {
				writeJSONError(w, http.StatusBadGateway, bErr.Error())
				return
			}
			skillBytes += int64(len(raw))
			if skillBytes > store.MaxTreeBytes {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s exceeds the %d-byte skill size limit.", it.Name, store.MaxTreeBytes))
				return
			}
			if fileRel == "SKILL.md" {
				hasSkillMD = true
				if !utf8.Valid(raw) {
					writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s/SKILL.md is not valid UTF-8.", it.Name))
					return
				}
				if tErr := store.CheckSkillFileText("SKILL.md", string(raw)); tErr != nil {
					writeJSONError(w, http.StatusConflict, tErr.Error())
					return
				}
			}
			if utf8.Valid(raw) {
				txt := string(raw)
				if nerr := NoSecret(fileRel, txt); nerr != nil {
					writeJSONError(w, http.StatusConflict, nerr.Error())
					return
				}
				if len(scan.Scan(txt, scan.FormatOf(fileRel))) > 0 {
					writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s has scanner flags and requires hub review.", it.Name))
					return
				}
			}
			tree.Files = append(tree.Files, store.TreeFile{
				Rel:        fileRel,
				Bytes:      raw,
				Executable: false,
			})
			lockInputs = append(lockInputs, store.LockFileInput{Path: fileRel, Bytes: raw})
		}
		if !hasSkillMD {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s is missing SKILL.md.", it.Name))
			return
		}
		ready = append(ready, readySkill{
			item:     it,
			root:     root,
			repoKind: repoKind,
			rel:      rel,
			tree:     tree,
			computed: store.ComputedHash(lockInputs),
		})
	}

	var repos []store.RepoChange
	var updatedNames []string
	for _, rs := range ready {
		updatedNames = append(updatedNames, rs.item.Name.String())
		repos = append(repos, store.RepoChange{
			Kind:    rs.repoKind,
			Root:    rs.root,
			Paths:   []string{rs.rel},
			Message: fmt.Sprintf("Update skill %s from %s", rs.item.Name, rs.item.Source),
		})
	}

	outcome, cerr := CommitAs(s, CLIActor(auth), repos, func() error {
		for _, rs := range ready {
			if rmErr := store.RemoveTree(rs.root, rs.rel); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return rmErr
			}
			if wErr := store.WriteTree(rs.root, rs.rel, rs.tree); wErr != nil {
				return wErr
			}
			if iErr := store.InstallableFolder(filepath.Join(rs.root, filepath.FromSlash(rs.rel)), "SKILL.md", rs.root); iErr != nil {
				return iErr
			}
		}
		return nil
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}

	// Refresh global/project lockfile baselines best-effort.
	nowISO := time.Now().UTC().Format(time.RFC3339)
	globalLock, globalLockPath := s.adminGlobalLock()
	globalDirty := false
	for _, rs := range ready {
		switch rs.item.Home.Kind {
		case catalog.SkillHomePrivate:
			if globalLock != nil && globalLock.Writable() {
				if _, changed := globalLock.WithBaseline(rs.item.Name.String(), rs.item.Source, store.LockBaseline{
					Kind:  store.BaselineTree,
					Value: rs.item.UpstreamPin,
				}, nowISO); changed {
					globalDirty = true
				}
			}
		case catalog.SkillHomeProject:
			projLockPath := store.ProjectLockPath(rs.root)
			if lf, lErr := store.ReadLockFile(projLockPath, store.LockKindProject); lErr == nil && lf != nil && lf.Writable() {
				if text, changed := lf.WithBaseline(rs.item.Name.String(), rs.item.Source, store.LockBaseline{
					Kind:  store.BaselineContent,
					Value: rs.computed,
				}, nowISO); changed {
					ignoreErr(store.WriteFileMode(rs.root, "skills-lock.json", []byte(text), false))
				}
			}
		case catalog.SkillHomePublic:
		}
	}
	if globalDirty && globalLock != nil && globalLockPath != "" {
		ignoreErr(store.WriteGlobalLock(globalLockPath, globalLock.Text()))
	}

	// Mark updated entries as up_to_date in the cache.
	cache.mu.Lock()
	for idx := range cache.items {
		key := selectedSkillKey{home: cache.items[idx].HomeKey, name: cache.items[idx].Name.String()}
		if _, wasUpdated := selectedKeys[key]; wasUpdated {
			cache.items[idx].Status = "up_to_date"
			cache.items[idx].StateLabel = "Up to date"
			cache.items[idx].ClassShort = "up_to_date"
			cache.items[idx].LocalPin = cache.items[idx].UpstreamPin
			cache.items[idx].BaselinePin = cache.items[idx].UpstreamPin
		}
	}
	cache.mu.Unlock()

	s.writeSavedResponse(r.Context(), w, outcome, updatedNames)
}
