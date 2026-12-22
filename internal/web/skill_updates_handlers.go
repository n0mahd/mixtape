package web

import (
	"bytes"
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	// maxSkillUpdateFiles caps the number of files in a single fetched skill
	// folder (matching store.MaxTreeFiles / Rust mixtape_fs::library::MAX_FILES).
	maxSkillUpdateFiles = store.MaxTreeFiles
	// maxSkillUpdateTotalBytes caps aggregate fetched blob bytes in a single
	// discover/preview/apply/install request to prevent upstream OOM fan-out.
	maxSkillUpdateTotalBytes int64 = 16 << 20
	// maxDiscoveredSkills caps candidate skill folders inspected during discovery.
	maxDiscoveredSkills = 50
)

type ghTreeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Size int64  `json:"size"`
}

type ghTreeResp struct {
	SHA       string        `json:"sha"`
	Truncated bool          `json:"truncated"`
	Tree      []ghTreeEntry `json:"tree"`
}

type ghBlobResp struct {
	SHA      string `json:"sha"`
	Size     int64  `json:"size"`
	Encoding string `json:"encoding"`
	Content  string `json:"content"`
}

type skillUpdateEntry struct {
	Key               string
	Home              catalog.SkillHome
	HomeKey           string
	Name              kernel.Slug
	Source            string
	GitRef            string
	Folder            string
	Status            string // "up_to_date", "clean", "conflict", "flagged", "error"
	Short             string
	ClassLabel        string
	Detail            string
	LocalPin          string
	BaselinePin       string
	UpstreamPin       string
	Flags             []string
	Blobs             []ghTreeEntry
	PreviewedSession  string
	PreviewedLocal    string
	PreviewedUpstream string
}

type skillUpdatesCache struct {
	mu      sync.Mutex
	checked time.Time
	rows    map[string]skillUpdateEntry
	order   []string
}

func newSkillUpdatesCache() *skillUpdatesCache {
	return &skillUpdatesCache{rows: make(map[string]skillUpdateEntry)}
}

func (s *Server) globalLockCandidates() []string {
	var paths []string
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" {
		paths = append(paths, filepath.Join(xdg, "skills", ".skill-lock.json"))
	}
	if s.state.Sources.Home != "" {
		paths = append(paths,
			filepath.Join(s.state.Sources.Home, ".local", "state", "skills", ".skill-lock.json"),
			store.GlobalLockPath(s.state.Sources.Home),
		)
	}
	return paths
}

func (s *Server) loadGlobalLock() (*store.LockFile, string) {
	candidates := s.globalLockCandidates()
	for _, p := range candidates {
		lf, err := store.ReadLockFile(p, store.LockKindGlobal)
		if err == nil && lf != nil && len(lf.Records) > 0 {
			return lf, p
		}
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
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

func (s *Server) skillLockRecord(sk catalog.Skill, globalLock *store.LockFile) (store.LockRecord, bool) {
	if sk.Home.Kind == catalog.SkillHomePrivate {
		if globalLock != nil {
			if rec, ok := globalLock.Records[sk.Name.String()]; ok && rec.Source != "" {
				return rec, true
			}
		}
		return store.LockRecord{}, false
	}
	if sk.Home.Kind == catalog.SkillHomeProject {
		if root, _, ok := s.skillRepoRoot(sk.Home); ok {
			if lf, err := store.ReadLockFile(store.ProjectLockPath(root), store.LockKindProject); err == nil && lf != nil {
				if rec, ok := lf.Records[sk.Name.String()]; ok && rec.Source != "" {
					return rec, true
				}
			}
		}
	}
	return store.LockRecord{}, false
}

func (s *Server) githubClient() (*http.Client, string) {
	base := strings.TrimRight(strings.TrimSpace(s.state.GitHubAPIBase), "/")
	if base == "" {
		base = "https://api.github.com"
	}
	return s.state.GitHubFetchClient(), base
}

func parseGitHubInput(raw string) (owner, repo, ref, subpath string, err error) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimSuffix(trimmed, ".git")
	trimmed = strings.TrimSuffix(trimmed, "/")
	if strings.Contains(trimmed, "://") {
		if !strings.HasPrefix(trimmed, "https://github.com/") {
			return "", "", "", "", errors.New("only https://github.com/owner/repo URLs (or owner/repo) are supported")
		}
		trimmed = strings.TrimPrefix(trimmed, "https://github.com/")
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 || !validGHSegment(parts[0]) || !validGHSegment(parts[1]) {
		return "", "", "", "", errors.New("only https://github.com/owner/repo URLs (or owner/repo) are supported")
	}
	owner, repo = parts[0], parts[1]
	if len(parts) >= 4 && (parts[2] == "tree" || parts[2] == "blob") {
		ref = parts[3]
		if len(parts) > 4 {
			subpath = strings.Join(parts[4:], "/")
			if strings.HasSuffix(subpath, "/SKILL.md") {
				subpath = strings.TrimSuffix(subpath, "/SKILL.md")
			} else if subpath == "SKILL.md" {
				subpath = ""
			}
		}
	}
	return owner, repo, ref, subpath, nil
}

func validGHSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." || len(seg) > 100 {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func (s *Server) fetchGitHubTree(ctx context.Context, owner, repo, gitRef string) (*ghTreeResp, error) {
	if gitRef == "" {
		gitRef = "HEAD"
	}
	cl, base := s.githubClient()
	endpoint := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s?recursive=1", base, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(gitRef))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil) // #nosec G704 -- GitHub API base validated by State.HTTPClient
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mixtape-hub")
	resp, err := cl.Do(req) // #nosec G704 -- GitHub API base validated by State.HTTPClient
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
	var out ghTreeResp
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("invalid GitHub tree response")
	}
	return &out, nil
}

func validateSkillBlobsCapWithUsed(blobs []ghTreeEntry, used int64) error {
	if len(blobs) > maxSkillUpdateFiles {
		return fmt.Errorf("skill exceeds maximum file count (%d)", maxSkillUpdateFiles)
	}
	declared := used
	for _, b := range blobs {
		if b.Size > 0 {
			declared += b.Size
			if declared > maxSkillUpdateTotalBytes {
				return fmt.Errorf("upstream download exceeded %d MB aggregate cap", maxSkillUpdateTotalBytes>>20)
			}
		}
	}
	return nil
}

func validateSkillBlobsCap(blobs []ghTreeEntry) error {
	return validateSkillBlobsCapWithUsed(blobs, 0)
}

func (s *Server) fetchGitHubBlobCapped(ctx context.Context, owner, repo, sha string, totalBytes *int64) ([]byte, error) {
	if totalBytes != nil && *totalBytes >= maxSkillUpdateTotalBytes {
		return nil, fmt.Errorf("upstream download exceeded %d MB aggregate cap", maxSkillUpdateTotalBytes>>20)
	}
	raw, err := s.fetchGitHubBlob(ctx, owner, repo, sha)
	if err != nil {
		return nil, err
	}
	if totalBytes != nil {
		*totalBytes += int64(len(raw))
		if *totalBytes > maxSkillUpdateTotalBytes {
			return nil, fmt.Errorf("upstream download exceeded %d MB aggregate cap", maxSkillUpdateTotalBytes>>20)
		}
	}
	return raw, nil
}

func (s *Server) currentSkillLocalPin(home catalog.SkillHome, name kernel.Slug) string {
	root, _, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		return ""
	}
	if fh, ok := store.HashSkillFolder(filepath.Join(root, filepath.FromSlash(skillFolderRel(home, name)))); ok {
		return fh.TreeSHA
	}
	return ""
}

func (s *Server) fetchGitHubBlob(ctx context.Context, owner, repo, sha string) ([]byte, error) {
	if !kernel.IsHex(sha, 40) {
		return nil, errors.New("invalid blob SHA from GitHub")
	}
	cl, base := s.githubClient()
	endpoint := fmt.Sprintf("%s/repos/%s/%s/git/blobs/%s", base, url.PathEscape(owner), url.PathEscape(repo), sha)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil) // #nosec G704 -- GitHub API base validated by State.HTTPClient
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mixtape-hub")
	resp, err := cl.Do(req) // #nosec G704 -- GitHub API base validated by State.HTTPClient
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
	var blob ghBlobResp
	if err := json.Unmarshal(body, &blob); err != nil {
		return nil, errors.New("invalid GitHub blob response")
	}
	if blob.Encoding == "base64" {
		raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(blob.Content, "\n", ""))
		if err != nil {
			return nil, errors.New("invalid base64 blob from GitHub")
		}
		return raw, nil
	}
	return []byte(blob.Content), nil
}

func folderTreeEntries(tree *ghTreeResp, folder string) (string, []ghTreeEntry) {
	prefix := ""
	if folder != "" {
		prefix = strings.TrimSuffix(folder, "/") + "/"
	}
	var treeSHA string
	var blobs []ghTreeEntry
	for _, e := range tree.Tree {
		if folder != "" && e.Type == "tree" && e.Path == strings.TrimSuffix(folder, "/") {
			treeSHA = e.SHA
		}
		if e.Type != "blob" {
			continue
		}
		if prefix == "" {
			if !strings.Contains(e.Path, "/") {
				blobs = append(blobs, e)
			}
		} else if strings.HasPrefix(e.Path, prefix) {
			blobs = append(blobs, e)
		}
	}
	if treeSHA == "" && len(blobs) > 0 {
		items := make([]store.TreeItem, 0, len(blobs))
		for _, b := range blobs {
			rel := strings.TrimPrefix(b.Path, prefix)
			items = append(items, store.TreeItem{
				Path: rel,
				Mode: b.Mode,
				SHA:  b.SHA,
			})
		}
		treeSHA = store.GitTreeSHA(items)
	}
	return treeSHA, blobs
}

func skillFolderFromLockRecord(rec store.LockRecord, name string) string {
	sp := strings.TrimSpace(rec.SkillPath)
	sp = strings.TrimSuffix(sp, "/SKILL.md")
	sp = strings.TrimSuffix(sp, "SKILL.md")
	sp = strings.Trim(sp, "/")
	if sp != "" {
		return sp
	}
	return "skills/" + name
}

func normalizeGitHubSourceDisplay(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if owner, repo, _, _, err := parseGitHubInput(trimmed); err == nil {
		return owner + "/" + repo
	}
	trimmed = strings.TrimPrefix(trimmed, "https://github.com/")
	trimmed = strings.TrimPrefix(trimmed, "http://github.com/")
	trimmed = strings.TrimSuffix(trimmed, ".git")
	trimmed = strings.TrimSuffix(trimmed, "/")
	return trimmed
}

func (s *Server) handleSkillUpdatesList(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	globalLock, _ := s.loadGlobalLock()
	page := s.buildPage(r.Header, "/skills", "Skill updates", snap, "global", false)
	page.BackHref = "/skills"
	if r.URL.Query().Get("checked") == "1" {
		page.Flash = "Checked for updates."
	} else if u := r.URL.Query().Get("updated"); u != "" {
		if n, convErr := strconv.Atoi(u); convErr == nil && n > 0 {
			if n == 1 {
				page.Flash = "Updated 1 skill."
			} else {
				page.Flash = fmt.Sprintf("Updated %d skills.", n)
			}
		}
	}

	s.skillUpdates.mu.Lock()
	checkedAt := s.skillUpdates.checked
	cached := make(map[string]skillUpdateEntry, len(s.skillUpdates.rows))
	for k, v := range s.skillUpdates.rows {
		cached[k] = v
	}
	s.skillUpdates.mu.Unlock()

	persistedItems, persistedMod := s.readPersistedAutoReview()
	persistedByKey := make(map[string]persistedAutoReviewItem, len(persistedItems))
	for _, it := range persistedItems {
		k := it.HomeKey + "/" + it.Name
		if _, dup := persistedByKey[k]; !dup {
			persistedByKey[k] = it
		}
	}

	var rows []webviews.UpdateRow
	updatable := 0
	usedPersisted := false
	for _, sk := range snap.Catalog.Skills {
		homeStr := skillHomeKey(sk.Home)
		key := homeStr + "/" + sk.Name.String()
		persisted, hasPersisted := persistedByKey[key]
		src := ""
		if sk.Source != nil {
			src = *sk.Source
		}
		if src == "" {
			if rec, ok := s.skillLockRecord(sk, globalLock); ok {
				src = rec.Source
			}
		}
		if src == "" && hasPersisted {
			src = persisted.Source
		}
		if src == "" {
			continue
		}
		sc := kernel.GlobalScope()
		var explicit *bool
		if sk.Home.Kind == catalog.SkillHomeProject {
			sc = kernel.ProjectScope(sk.Home.Project)
			if pMap, ok := snap.Catalog.Placements.Project[sk.Home.Project]; ok {
				if p, has := pMap[sk.Name]; has {
					explicit = p.AutoUpdate
				}
			}
		} else if p, has := snap.Catalog.Placements.Global[sk.Name]; has {
			explicit = p.AutoUpdate
		}
		override := "default"
		if explicit != nil {
			override = "custom"
		}
		stateLbl := "Not checked yet"
		problem := false
		href := ""
		if entry, ok := cached[key]; ok {
			switch entry.Status {
			case "up_to_date":
				stateLbl = "Up to date"
			case "up_to_date_edited":
				stateLbl = "Current, with your edits"
			case "clean":
				stateLbl = "Update available"
				href = fmt.Sprintf("/skills/%s/%s/update", homeStr, sk.Name.String())
				updatable++
			case "merged", "conflict":
				stateLbl = "Update available · you edited it"
				problem = entry.Status == "conflict"
				href = fmt.Sprintf("/skills/%s/%s/update", homeStr, sk.Name.String())
				updatable++
			case "flagged":
				stateLbl = "Update available"
				problem = true
				href = fmt.Sprintf("/skills/%s/%s/update", homeStr, sk.Name.String())
				updatable++
			default:
				stateLbl = entry.Detail
				problem = true
			}
		} else if hasPersisted {
			usedPersisted = true
			stateLbl = "Held for review"
			if reason := strings.TrimSpace(persisted.Reason); reason != "" {
				stateLbl = "Held for review · " + reason
			}
			problem = true
			href = fmt.Sprintf("/skills/%s/%s/update", homeStr, sk.Name.String())
			updatable++
		}
		rows = append(rows, webviews.UpdateRow{
			Name:         sk.Name.String(),
			HomeKey:      homeStr,
			State:        stateLbl,
			Source:       normalizeGitHubSourceDisplay(src),
			Problem:      problem,
			Href:         href,
			AutoUpdates:  snap.Catalog.Placements.AutoUpdatesSkill(sc, sk.Name),
			AutoOverride: override,
		})
	}
	checkedStr := ""
	if !checkedAt.IsZero() {
		checkedStr = checkedAt.UTC().Format("15:04")
	} else if usedPersisted && !persistedMod.IsZero() {
		checkedStr = persistedMod.UTC().Format("15:04")
	}
	s.renderPage(w, "updates.html", webviews.UpdatesPage{
		Page:          page,
		Updatable:     updatable,
		AutoUpdateAll: snap.Catalog.Placements.Updates.AutoUpdateAll,
		SendOnSave:    page.Sync != nil && page.Sync.On(),
		Checked:       checkedStr,
		Rows:          rows,
	})
}

func (s *Server) handleSkillUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	globalLock, _ := s.loadGlobalLock()

	type repoKey struct {
		owner string
		repo  string
		ref   string
	}
	trees := make(map[repoKey]*ghTreeResp)
	treeErrs := make(map[repoKey]error)
	results := make(map[string]skillUpdateEntry)
	var order []string

	for _, sk := range snap.Catalog.Skills {
		rec, hasRec := s.skillLockRecord(sk, globalLock)
		src := rec.Source
		if src == "" && sk.Source != nil {
			src = *sk.Source
		}
		if src == "" {
			continue
		}
		owner, repo, ref, _, pErr := parseGitHubInput(src)
		if pErr != nil {
			continue
		}
		if rec.GitRef != "" {
			ref = rec.GitRef
		}
		homeStr := skillHomeKey(sk.Home)
		key := homeStr + "/" + sk.Name.String()
		order = append(order, key)

		rk := repoKey{owner: owner, repo: repo, ref: ref}
		tree, seen := trees[rk]
		tErr := treeErrs[rk]
		if !seen && tErr == nil {
			tree, tErr = s.fetchGitHubTree(r.Context(), owner, repo, ref)
			trees[rk] = tree
			treeErrs[rk] = tErr
		}
		if tErr != nil || tree == nil {
			detail := "Check failed."
			if tErr != nil {
				detail = tErr.Error()
			}
			results[key] = skillUpdateEntry{
				Key: key, Home: sk.Home, HomeKey: homeStr, Name: sk.Name, Source: owner + "/" + repo,
				Status: "error", Short: "Error", ClassLabel: "Error", Detail: detail,
			}
			continue
		}
		folder := skillFolderFromLockRecord(rec, sk.Name.String())
		upSHA, blobs := folderTreeEntries(tree, folder)
		if upSHA == "" || len(blobs) == 0 {
			results[key] = skillUpdateEntry{
				Key: key, Home: sk.Home, HomeKey: homeStr, Name: sk.Name, Source: owner + "/" + repo,
				Status: "error", Short: "Error", ClassLabel: "Error", Detail: "Skill folder not found upstream.",
			}
			continue
		}
		root, _, hasRoot := s.skillRepoRoot(sk.Home)
		localSHA := ""
		if hasRoot {
			if fh, okH := store.HashSkillFolder(filepath.Join(root, filepath.FromSlash(skillFolderRel(sk.Home, sk.Name)))); okH {
				localSHA = fh.TreeSHA
			}
		}
		baseline := rec.SkillFolderHash
		if !hasRec {
			baseline = localSHA
		}
		if upSHA == localSHA || (baseline != "" && upSHA == baseline && localSHA == baseline) {
			results[key] = skillUpdateEntry{
				Key: key, Home: sk.Home, HomeKey: homeStr, Name: sk.Name, Source: owner + "/" + repo,
				GitRef: ref, Folder: folder, Status: "up_to_date", Short: "Up to date",
				LocalPin: localSHA, BaselinePin: baseline, UpstreamPin: upSHA, Blobs: blobs,
			}
			continue
		}
		if baseline != "" && upSHA == baseline && localSHA != baseline {
			results[key] = skillUpdateEntry{
				Key: key, Home: sk.Home, HomeKey: homeStr, Name: sk.Name, Source: owner + "/" + repo,
				GitRef: ref, Folder: folder, Status: "up_to_date_edited", Short: "Current, with your edits",
				LocalPin: localSHA, BaselinePin: baseline, UpstreamPin: upSHA, Blobs: blobs,
			}
			continue
		}
		// Check for executable scripts or content-scanner flags upstream.
		var flags []string
		for _, b := range blobs {
			if b.Mode == "100755" {
				flags = append(flags, "Executable script (0755): "+strings.TrimPrefix(b.Path, folder+"/"))
			}
		}
		candidate := skillUpdateEntry{
			Key: key, Home: sk.Home, HomeKey: homeStr, Name: sk.Name, Source: owner + "/" + repo,
			GitRef: ref, Folder: folder, LocalPin: localSHA, BaselinePin: baseline, UpstreamPin: upSHA, Blobs: blobs,
		}
		status := "clean"
		shortLbl := "Clean"
		classLbl := "Clean update"
		detail := fmt.Sprintf("%d file(s)", len(blobs))
		if len(flags) > 0 {
			status = "flagged"
			shortLbl = "Flagged"
			classLbl = "Flagged"
			detail = "adds or changes an executable script"
		} else if prep, pErr := s.prepareSkillUpdateFiles(r.Context(), sk.Home, sk.Name, candidate, nil); pErr == nil {
			var scanFlags []string
			clashCount := 0
			mergedCount := 0
			for _, pf := range prep {
				if pf.change == "" {
					continue
				}
				if pf.mode&0o111 != 0 {
					scanFlags = append(scanFlags, "Executable script (0755): "+pf.rel)
				}
				for _, fl := range scan.Scan(string(pf.result), scan.FormatOf(pf.rel)) {
					scanFlags = append(scanFlags, pf.rel+": "+fl.Label)
				}
				if pf.clash {
					clashCount++
				} else if pf.fate == "Merged with your edits" {
					mergedCount++
				}
			}
			switch {
			case len(scanFlags) > 0:
				flags = append(flags, scanFlags...)
				status = "flagged"
				shortLbl = "Flagged"
				classLbl = "Flagged"
				detail = scanFlags[0]
			case clashCount > 0:
				status = "conflict"
				shortLbl = "Conflict"
				classLbl = "Conflict"
				detail = fmt.Sprintf("Overwrites %d clashing file(s) with upstream", clashCount)
			case mergedCount > 0:
				status = "merged"
				shortLbl = "Merged"
				classLbl = "Merged"
				detail = fmt.Sprintf("%d file(s)", len(blobs))
			case baseline != "" && localSHA != "" && localSHA != baseline:
				status = "conflict"
				shortLbl = "Conflict"
				classLbl = "Conflict"
				detail = "Overwrites 1 clashing file(s) with upstream"
			}
		} else if baseline != "" && localSHA != "" && localSHA != baseline {
			status = "conflict"
			shortLbl = "Conflict"
			classLbl = "Conflict"
			detail = "Overwrites 1 clashing file(s) with upstream"
		}
		candidate.Status = status
		candidate.Short = shortLbl
		candidate.ClassLabel = classLbl
		candidate.Detail = detail
		candidate.Flags = flags
		results[key] = candidate
	}
	sort.Strings(order)

	s.skillUpdates.mu.Lock()
	s.skillUpdates.checked = time.Unix(int64(nowUnix()), 0).UTC() // #nosec G115 -- unix timestamp in range
	s.skillUpdates.rows = results
	s.skillUpdates.order = order
	s.skillUpdates.mu.Unlock()

	target := "/skills/updates?checked=1"
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, hubapi.NewDone(target, false, nil))
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- internal relative route
}

func (s *Server) handleSkillUpdatesAllPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Update all skills", frame)
	page.BackHref = "/skills/updates"

	s.skillUpdates.mu.Lock()
	checked := !s.skillUpdates.checked.IsZero()
	order := append([]string(nil), s.skillUpdates.order...)
	cached := make(map[string]skillUpdateEntry, len(s.skillUpdates.rows))
	for k, v := range s.skillUpdates.rows {
		cached[k] = v
	}
	s.skillUpdates.mu.Unlock()

	var rows []webviews.UpdatesAllRow
	applicable, conflicts, flagged, errs := 0, 0, 0, 0
	idxCounter := 0
	seenKeys := make(map[string]struct{}, len(cached))
	for _, k := range order {
		entry := cached[k]
		seenKeys[k] = struct{}{}
		if entry.Status == "up_to_date" || entry.Status == "up_to_date_edited" {
			continue
		}
		row := webviews.UpdatesAllRow{
			LocalPin:    entry.LocalPin,
			UpstreamPin: entry.UpstreamPin,
			Key:         entry.Key,
			Name:        entry.Name.String(),
			ClassLabel:  entry.ClassLabel,
			Detail:      entry.Detail,
			Source:      normalizeGitHubSourceDisplay(entry.Source),
			Short:       entry.Short,
			Href:        fmt.Sprintf("/skills/%s/%s/update", entry.HomeKey, entry.Name.String()),
			Flags:       entry.Flags,
		}
		switch entry.Status {
		case "clean", "merged":
			idxCounter++
			i := idxCounter
			row.Index = &i
			applicable++
		case "conflict":
			idxCounter++
			i := idxCounter
			row.Index = &i
			row.IsConflict = true
			conflicts++
		case "flagged":
			flagged++
		default:
			errs++
		}
		rows = append(rows, row)
	}

	if persistedItems, _ := s.readPersistedAutoReview(); len(persistedItems) > 0 {
		if snap, sErr := s.state.Snapshot(); sErr == nil && snap != nil && snap.Catalog != nil {
			liveSkills := make(map[string]catalog.Skill, len(snap.Catalog.Skills))
			for _, sk := range snap.Catalog.Skills {
				liveSkills[skillHomeKey(sk.Home)+"/"+sk.Name.String()] = sk
			}
			var globalLock *store.LockFile
			var persistedRows []webviews.UpdatesAllRow
			for _, it := range persistedItems {
				k := it.HomeKey + "/" + it.Name
				if _, exists := seenKeys[k]; exists {
					continue
				}
				sk, live := liveSkills[k]
				if !live {
					continue
				}
				seenKeys[k] = struct{}{}
				src := strings.TrimSpace(it.Source)
				if src == "" && sk.Source != nil {
					src = *sk.Source
				}
				if src == "" {
					if globalLock == nil {
						globalLock, _ = s.loadGlobalLock()
					}
					if rec, okL := s.skillLockRecord(sk, globalLock); okL {
						src = rec.Source
					}
				}
				detail := strings.TrimSpace(it.Reason)
				if detail == "" {
					detail = "Held for review"
				}
				homeStr := skillHomeKey(sk.Home)
				persistedRows = append(persistedRows, webviews.UpdatesAllRow{
					Key:        k,
					Name:       sk.Name.String(),
					ClassLabel: "Flagged",
					Detail:     detail,
					Source:     normalizeGitHubSourceDisplay(src),
					Short:      "Flagged",
					Href:       fmt.Sprintf("/skills/%s/%s/update", homeStr, sk.Name.String()),
					Flags:      it.Flags,
				})
				flagged++
			}
			if len(persistedRows) > 0 {
				sort.Slice(persistedRows, func(i, j int) bool {
					return persistedRows[i].Key < persistedRows[j].Key
				})
				rows = append(rows, persistedRows...)
				checked = true
			}
		}
	}

	syncOn := page.Sync != nil && page.Sync.On()
	s.renderPage(w, "updates_all.html", webviews.UpdatesAllPage{
		Page:       page,
		Checked:    checked,
		Applicable: applicable,
		Conflicts:  conflicts,
		Flagged:    flagged,
		Errors:     errs,
		SendOnSave: syncOn,
		SyncActive: syncOn,
		Rows:       rows,
	})
}

func (s *Server) handleSkillUpdatesAllApply(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	type batchPick struct {
		idx               int
		key               string
		localPin          string
		upstreamPin       string
		overwriteConflict bool
	}
	overwriteAllConflicts := strings.TrimSpace(form.Get("action")) == "overwrite_conflicts"
	var picks []batchPick
	for k, vals := range form {
		var prefix string
		if overwriteAllConflicts {
			prefix = "o"
		} else {
			prefix = "s"
		}
		if strings.HasPrefix(k, prefix) && len(k) > 1 {
			if idx, nErr := strconv.Atoi(k[1:]); nErr == nil && len(vals) > 0 && vals[0] != "" {
				optIn := strings.TrimSpace(form.Get(fmt.Sprintf("o%d", idx)))
				picks = append(picks, batchPick{
					idx:               idx,
					key:               vals[0],
					localPin:          strings.TrimSpace(form.Get(fmt.Sprintf("l%d", idx))),
					upstreamPin:       strings.TrimSpace(form.Get(fmt.Sprintf("u%d", idx))),
					overwriteConflict: overwriteAllConflicts || (optIn != "" && optIn == vals[0]),
				})
			}
		}
	}
	sort.Slice(picks, func(i, j int) bool {
		if picks[i].idx != picks[j].idx {
			return picks[i].idx < picks[j].idx
		}
		return picks[i].key < picks[j].key
	})
	if len(picks) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Select at least one skill to update.")
		return
	}

	type selectedSkill struct {
		entry             skillUpdateEntry
		overwriteConflict bool
	}
	s.skillUpdates.mu.Lock()
	selected := make([]selectedSkill, 0, len(picks))
	for _, p := range picks {
		e, exists := s.skillUpdates.rows[p.key]
		if !exists {
			s.skillUpdates.mu.Unlock()
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Run Check for updates first.")
			return
		}
		if p.localPin == "" || p.upstreamPin == "" || p.localPin != e.LocalPin || p.upstreamPin != e.UpstreamPin {
			s.skillUpdates.mu.Unlock()
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("Skill '%s' or its source changed since the preview. Open Update all again; nothing was updated.", e.Name.String()))
			return
		}
		if e.Status == "flagged" {
			s.skillUpdates.mu.Unlock()
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("Skill '%s' is flagged and cannot be updated in batch; review it on its own.", e.Name.String()))
			return
		}
		if e.Status == "conflict" && !p.overwriteConflict {
			continue
		}
		if e.Status != "clean" && e.Status != "merged" && e.Status != "conflict" {
			continue
		}
		selected = append(selected, selectedSkill{entry: e, overwriteConflict: p.overwriteConflict})
	}
	s.skillUpdates.mu.Unlock()

	if len(selected) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "No skills selected; review flagged skills on their own.")
		return
	}

	// Verify live on-disk pins and fetch + merge + scan every selected skill before committing anything.
	type fetchedFile struct {
		rel  string
		data []byte
		mode os.FileMode
	}
	type stagedSkill struct {
		entry    skillUpdateEntry
		root     string
		repoKind catalog.RepoKind
		files    []fetchedFile
	}
	var staged []stagedSkill
	var batchTotalBytes int64
	for _, sel := range selected {
		entry := sel.entry
		if livePin := s.currentSkillLocalPin(entry.Home, entry.Name); livePin != "" && livePin != entry.LocalPin {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("Skill '%s' changed since the preview. Open Update all again; nothing was updated.", entry.Name.String()))
			return
		}
		root, repoKind, hasRoot := s.skillRepoRoot(entry.Home)
		if !hasRoot {
			continue
		}
		prep, pErr := s.prepareSkillUpdateFiles(r.Context(), entry.Home, entry.Name, entry, &batchTotalBytes)
		if pErr != nil {
			status := http.StatusBadGateway
			if strings.Contains(pErr.Error(), "aggregate cap") || strings.Contains(pErr.Error(), "maximum") {
				status = http.StatusRequestEntityTooLarge
			}
			s.writeForbiddenOrJSON(w, r, status, pErr.Error())
			return
		}
		var files []fetchedFile
		skipSkill := false
		for _, pf := range prep {
			if pf.mode&0o111 != 0 {
				s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("Skill '%s' adds or changes an executable script and cannot be updated in batch; review it on its own.", entry.Name.String()))
				return
			}
			data := pf.result
			if pf.clash {
				if !sel.overwriteConflict {
					skipSkill = true
					break
				}
				// Opted-in conflict overwrite replaces local edits with upstream bytes.
				data = pf.upstream
			}
			if sErr := hubapi.NoSecret(pf.rel, string(data)); sErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
				return
			}
			if flags := scan.Scan(string(data), scan.FormatOf(pf.rel)); len(flags) > 0 {
				s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("Skill '%s' is flagged (%s) and cannot be updated in batch; review it on its own.", entry.Name.String(), flags[0].Label))
				return
			}
			if pf.change != "" {
				files = append(files, fetchedFile{rel: pf.rel, data: data, mode: 0o644})
			}
		}
		if skipSkill || len(files) == 0 {
			continue
		}
		staged = append(staged, stagedSkill{
			entry:    entry,
			root:     root,
			repoKind: repoKind,
			files:    files,
		})
	}

	if len(staged) == 0 {
		s.finishSave(w, r, "/skills/updates?updated=0")
		return
	}

	// Group staged skills by repository root so all skills in one repo land in a single atomic commit.
	type repoBatch struct {
		kind  catalog.RepoKind
		root  string
		paths []string
		names []string
		items []stagedSkill
	}
	batchesByRoot := make(map[string]*repoBatch)
	var batchOrder []string
	for _, item := range staged {
		rb, okB := batchesByRoot[item.root]
		if !okB {
			rb = &repoBatch{kind: item.repoKind, root: item.root}
			batchesByRoot[item.root] = rb
			batchOrder = append(batchOrder, item.root)
		}
		folderRel := skillFolderRel(item.entry.Home, item.entry.Name)
		for _, f := range item.files {
			rb.paths = append(rb.paths, folderRel+"/"+f.rel)
		}
		rb.names = append(rb.names, item.entry.Name.String())
		rb.items = append(rb.items, item)
	}
	repoChanges := make([]store.RepoChange, 0, len(batchOrder))
	for _, rootKey := range batchOrder {
		rb, okB := batchesByRoot[rootKey]
		if !okB || rb == nil {
			continue
		}
		msg := fmt.Sprintf("Update %d skills from GitHub", len(rb.names))
		if len(rb.names) == 1 {
			msg = fmt.Sprintf("Update %s from %s", rb.names[0], rb.items[0].entry.Source)
		}
		repoChanges = append(repoChanges, store.RepoChange{
			Kind:    rb.kind,
			Root:    rb.root,
			Paths:   rb.paths,
			Message: msg,
		})
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), repoChanges, func() error {
		for _, item := range staged {
			folderRel := skillFolderRel(item.entry.Home, item.entry.Name)
			for _, f := range item.files {
				dst := filepath.Join(item.root, filepath.FromSlash(folderRel), filepath.FromSlash(f.rel))
				if mkErr := os.MkdirAll(filepath.Dir(dst), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder
					return mkErr
				}
				if wErr := safefs.WriteAtomicPath(dst, f.data, f.mode); wErr != nil {
					return wErr
				}
			}
		}
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}

	nowRFC := time.Unix(int64(nowUnix()), 0).UTC().Format(time.RFC3339) // #nosec G115 -- unix timestamp in range
	updatedCount := 0
	for _, item := range staged {
		entry := item.entry
		if entry.Home.Kind == catalog.SkillHomePrivate {
			globalLock, globalLockPath := s.loadGlobalLock()
			if globalLock != nil && globalLockPath != "" {
				if txt, okW := globalLock.WithBaseline(entry.Name.String(), entry.Source, store.LockBaseline{
					Kind:  store.BaselineTree,
					Value: entry.UpstreamPin,
				}, nowRFC); okW {
					ignoreErr(store.WriteGlobalLock(globalLockPath, txt))
				}
			}
		}
		updatedCount++
		s.skillUpdates.mu.Lock()
		entry.Status = "up_to_date"
		entry.Short = "Up to date"
		entry.LocalPin = entry.UpstreamPin
		s.skillUpdates.rows[entry.Key] = entry
		s.skillUpdates.mu.Unlock()
	}

	s.finishSave(w, r, fmt.Sprintf("/skills/updates?updated=%d", updatedCount))
}

func (s *Server) addGitHubTargetOptions(frame hubapi.Frame) []webviews.TargetOption {
	targets := []webviews.TargetOption{{Value: "global", Label: "Global (private)"}}
	if s.state.Sources.PublicSkills != "" {
		targets = append(targets, webviews.TargetOption{Value: "public", Label: "Public skills"})
	}
	for _, p := range frame.Projects {
		targets = append(targets, webviews.TargetOption{Value: "project:" + p.Project.String(), Label: p.Project.String()})
	}
	return targets
}

func (s *Server) handleAddGitHubForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Add from GitHub", frame)
	page.BackHref = "/skills"
	target := "global"
	if sc := strings.TrimSpace(r.URL.Query().Get("scope")); sc != "" && sc != "global" && sc != "all" {
		if sc == "public" {
			target = "public"
		} else {
			target = "project:" + strings.TrimPrefix(sc, "project:")
		}
	}
	s.renderPage(w, "add_github.html", webviews.AddGitHubPage{
		Page:       page,
		Target:     target,
		Targets:    s.addGitHubTargetOptions(frame),
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleAddGitHubDiscover(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Add from GitHub", frame)
	page.BackHref = "/skills"
	rawRepo := strings.TrimSpace(form.Get("repo"))
	gitRef := strings.TrimSpace(form.Get("git_ref"))
	target := strings.TrimSpace(form.Get("target"))
	if target == "" {
		target = "global"
	}
	targets := s.addGitHubTargetOptions(frame)

	owner, repo, urlRef, subpath, pErr := parseGitHubInput(rawRepo)
	if pErr != nil {
		s.renderPageStatus(w, http.StatusBadRequest, "add_github.html", webviews.AddGitHubPage{
			Page:       page,
			Error:      "Only https://github.com/owner/repo URLs (or owner/repo) are supported.",
			RepoInput:  rawRepo,
			GitRef:     gitRef,
			Target:     target,
			Targets:    targets,
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
		return
	}
	if gitRef == "" {
		gitRef = urlRef
	}
	tree, tErr := s.fetchGitHubTree(r.Context(), owner, repo, gitRef)
	if tErr != nil {
		s.renderPageStatus(w, http.StatusBadGateway, "add_github.html", webviews.AddGitHubPage{
			Page:       page,
			Error:      tErr.Error(),
			RepoInput:  rawRepo,
			GitRef:     gitRef,
			Target:     target,
			Targets:    targets,
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
		return
	}

	targetHome, okH := parseAddGitHubTarget(target)
	if !okH {
		targetHome = catalog.SkillHome{Kind: catalog.SkillHomePrivate}
	}
	existingNames := make(map[string]bool)
	for _, sk := range snap.Catalog.Skills {
		if sk.Home == targetHome {
			existingNames[sk.Name.String()] = true
		}
	}

	// Find every folder containing SKILL.md under subpath (if given).
	subPrefix := ""
	if subpath != "" {
		subPrefix = strings.Trim(subpath, "/") + "/"
	}
	var folders []string
	skillMDBlobs := map[string]ghTreeEntry{}
	for _, e := range tree.Tree {
		if e.Type != "blob" {
			continue
		}
		if e.Path == "SKILL.md" || strings.HasSuffix(e.Path, "/SKILL.md") {
			folder := ""
			if strings.HasSuffix(e.Path, "/SKILL.md") {
				folder = strings.TrimSuffix(e.Path, "/SKILL.md")
			}
			if subPrefix != "" && folder != strings.TrimSuffix(subPrefix, "/") && !strings.HasPrefix(folder+"/", subPrefix) {
				continue
			}
			folders = append(folders, folder)
			skillMDBlobs[folder] = e
		}
	}
	sort.Strings(folders)

	var discovered []webviews.DiscoveredSkillRow
	var rejected []webviews.RejectedFolderRow
	repoSlug := owner + "/" + repo
	var totalBytes int64

	for i, folder := range folders {
		if i >= maxDiscoveredSkills {
			rejected = append(rejected, webviews.RejectedFolderRow{Folder: folder, Reason: fmt.Sprintf("Skipped: repository has more than %d skill folders.", maxDiscoveredSkills)})
			continue
		}
		slugRaw := filepath.Base(folder)
		if folder == "" {
			slugRaw = repo
		}
		slug, sErr := kernel.NewSlug(strings.ToLower(slugRaw))
		if sErr != nil {
			rejected = append(rejected, webviews.RejectedFolderRow{Folder: folder, Reason: "Folder name isn't a valid skill slug."})
			continue
		}
		treeSHA, blobs := folderTreeEntries(tree, folder)
		if capErr := validateSkillBlobsCap(blobs); capErr != nil {
			rejected = append(rejected, webviews.RejectedFolderRow{Folder: folder, Reason: capErr.Error()})
			continue
		}
		mdEntry := skillMDBlobs[folder]
		mdBytes, bErr := s.fetchGitHubBlobCapped(r.Context(), owner, repo, mdEntry.SHA, &totalBytes)
		if bErr != nil {
			rejected = append(rejected, webviews.RejectedFolderRow{Folder: folder, Reason: bErr.Error()})
			continue
		}
		desc := extractFrontmatterDesc(string(mdBytes))
		var flags []string
		for _, b := range blobs {
			if b.Mode == "100755" {
				flags = append(flags, "Executable script (0755)")
			}
			if b.SHA == mdEntry.SHA {
				continue
			}
			if raw, rErr := s.fetchGitHubBlobCapped(r.Context(), owner, repo, b.SHA, &totalBytes); rErr == nil {
				for _, fl := range scan.Scan(string(raw), scan.FormatOf(filepath.Base(b.Path))) {
					flags = append(flags, fl.Label)
				}
			}
		}
		for _, fl := range scan.Scan(string(mdBytes), scan.FormatOf("SKILL.md")) {
			flags = append(flags, fl.Label)
		}
		ghURL := fmt.Sprintf("https://github.com/%s/tree/%s/%s", repoSlug, firstNonEmpty(gitRef, "HEAD"), folder)
		discovered = append(discovered, webviews.DiscoveredSkillRow{
			Slug:          slug.String(),
			Folder:        folder,
			Description:   desc,
			TreeSHA:       treeSHA,
			FileCount:     len(blobs),
			AlreadyExists: existingNames[slug.String()],
			Flags:         flags,
			GitHubURL:     ghURL,
		})
	}

	s.renderPage(w, "add_github.html", webviews.AddGitHubPage{
		Page:              page,
		RepoInput:         rawRepo,
		GitRef:            gitRef,
		Target:            target,
		Targets:           targets,
		DiscoveredRepo:    repoSlug,
		DiscoveredRef:     gitRef,
		DiscoveredSubpath: subpath,
		Truncated:         tree.Truncated,
		SendOnSave:        page.Sync != nil && page.Sync.On(),
		Skills:            discovered,
		Rejected:          rejected,
	})
}

func extractFrontmatterDesc(text string) string {
	if !strings.HasPrefix(text, "---\n") {
		return ""
	}
	end := strings.Index(text[4:], "\n---")
	if end < 0 {
		return ""
	}
	for _, line := range strings.Split(text[4:4+end], "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "description" {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func parseAddGitHubTarget(target string) (catalog.SkillHome, bool) {
	switch target {
	case "", "global", "private":
		return catalog.SkillHome{Kind: catalog.SkillHomePrivate}, true
	case "public":
		return catalog.SkillHome{Kind: catalog.SkillHomePublic}, true
	default:
		p := strings.TrimPrefix(target, "project:")
		slug, err := kernel.NewSlug(p)
		if err != nil {
			return catalog.SkillHome{}, false
		}
		return catalog.SkillHome{Kind: catalog.SkillHomeProject, Project: slug}, true
	}
}

func (s *Server) handleAddGitHubInstall(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	repoSlug := strings.TrimSpace(form.Get("repo"))
	gitRef := strings.TrimSpace(form.Get("git_ref"))
	target := strings.TrimSpace(form.Get("target"))
	chosenFolders := form["skill"]
	if len(chosenFolders) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Select at least one skill to add.")
		return
	}
	owner, repo, _, _, pErr := parseGitHubInput(repoSlug)
	if pErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, pErr.Error())
		return
	}
	targetHome, okH := parseAddGitHubTarget(target)
	if !okH {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Unknown target scope.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(targetHome)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Target repository not configured.")
		return
	}
	tree, tErr := s.fetchGitHubTree(r.Context(), owner, repo, gitRef)
	if tErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadGateway, tErr.Error())
		return
	}

	pins := make(map[string]string)
	for _, p := range form["pin"] {
		if sha, fld, has := strings.Cut(p, ":"); has {
			pins[fld] = sha
		}
	}
	for _, folder := range chosenFolders {
		wantPin, hasPin := pins[folder]
		if !hasPin || !kernel.IsHex(wantPin, 40) {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Missing discovery pin for one or more selected skills; discover again.")
			return
		}
	}

	type pendingWrite struct {
		rel  string
		data []byte
		mode os.FileMode
	}
	var allWrites []pendingWrite
	var allPaths []string
	var addedNames []string
	addedPins := make(map[string]string)
	addedFolders := make(map[string]string)
	var totalBytes int64

	for _, folder := range chosenFolders {
		slugRaw := filepath.Base(folder)
		if folder == "" {
			slugRaw = repo
		}
		slug, sErr := kernel.NewSlug(strings.ToLower(slugRaw))
		if sErr != nil {
			continue
		}
		treeSHA, blobs := folderTreeEntries(tree, folder)
		wantPin := pins[folder]
		if treeSHA == "" || treeSHA != wantPin {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("'%s' changed on GitHub since you looked; discover again to review the new version.", slug.String()))
			return
		}
		if capErr := validateSkillBlobsCap(blobs); capErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusRequestEntityTooLarge, capErr.Error())
			return
		}
		prefix := ""
		if folder != "" {
			prefix = strings.TrimSuffix(folder, "/") + "/"
		}
		dstFolder := skillFolderRel(targetHome, slug)
		for _, b := range blobs {
			rel := strings.TrimPrefix(b.Path, prefix)
			if rel == "" || strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
				continue
			}
			raw, fErr := s.fetchGitHubBlobCapped(r.Context(), owner, repo, b.SHA, &totalBytes)
			if fErr != nil {
				status := http.StatusBadGateway
				if strings.Contains(fErr.Error(), "aggregate cap") {
					status = http.StatusRequestEntityTooLarge
				}
				s.writeForbiddenOrJSON(w, r, status, fErr.Error())
				return
			}
			if sErr := hubapi.NoSecret(rel, string(raw)); sErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
				return
			}
			mode := os.FileMode(0o644)
			if b.Mode == "100755" {
				mode = 0o755
			}
			fullRel := dstFolder + "/" + rel
			allWrites = append(allWrites, pendingWrite{rel: fullRel, data: raw, mode: mode})
			allPaths = append(allPaths, fullRel)
		}
		addedNames = append(addedNames, slug.String())
		addedPins[slug.String()] = treeSHA
		addedFolders[slug.String()] = folder
	}
	if len(allWrites) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "No skill files found to install.")
		return
	}
	msg := fmt.Sprintf("Add %d skills from %s/%s", len(addedNames), owner, repo)
	if len(addedNames) == 1 {
		msg = fmt.Sprintf("Add skill %s from %s/%s", addedNames[0], owner, repo)
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   allPaths,
		Message: msg,
	}}, func() error {
		for _, pw := range allWrites {
			dst := filepath.Join(root, filepath.FromSlash(pw.rel))
			if mkErr := os.MkdirAll(filepath.Dir(dst), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder
				return mkErr
			}
			if wErr := safefs.WriteAtomicPath(dst, pw.data, pw.mode); wErr != nil {
				return wErr
			}
		}
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}

	if targetHome.Kind == catalog.SkillHomePrivate {
		_, lfPath := s.loadGlobalLock()
		if lfPath == "" {
			lfPath = store.GlobalLockPath(s.state.Sources.Home)
		}
		if lfPath != "" {
			nowRFC := time.Unix(int64(nowUnix()), 0).UTC().Format(time.RFC3339) // #nosec G115 -- unix timestamp in range
			upsertGlobalLockRecords(lfPath, owner+"/"+repo, gitRef, addedNames, addedPins, addedFolders, nowRFC)
		}
	}

	next := "/skills"
	if targetHome.Kind == catalog.SkillHomeProject {
		next = "/skills?scope=" + url.QueryEscape(targetHome.Project.String())
	} else if len(addedNames) == 1 {
		next = fmt.Sprintf("/skills/%s/%s", skillHomeKey(targetHome), addedNames[0])
	}
	s.finishSave(w, r, next)
}

func simpleLineDiff(oldText, newText string) []webviews.DiffLine {
	oldLines := strings.Split(strings.TrimSuffix(oldText, "\n"), "\n")
	newLines := strings.Split(strings.TrimSuffix(newText, "\n"), "\n")
	if oldText == "" {
		oldLines = nil
	}
	if newText == "" {
		newLines = nil
	}
	oldSet := make(map[string]int, len(oldLines))
	for _, l := range oldLines {
		oldSet[l]++
	}
	newSet := make(map[string]int, len(newLines))
	for _, l := range newLines {
		newSet[l]++
	}
	var out []webviews.DiffLine
	for _, l := range oldLines {
		if newSet[l] > 0 {
			newSet[l]--
			out = append(out, webviews.DiffLine{Class: "ctx", Text: " " + l})
		} else {
			out = append(out, webviews.DiffLine{Class: "del", Text: "-" + l})
		}
	}
	// Reset and show added lines.
	oldSet2 := make(map[string]int, len(oldLines))
	for _, l := range oldLines {
		oldSet2[l]++
	}
	for _, l := range newLines {
		if oldSet2[l] > 0 {
			oldSet2[l]--
		} else {
			out = append(out, webviews.DiffLine{Class: "add", Text: "+" + l})
		}
	}
	return out
}

// merge3Lines performs a simple line-level 3-way merge when mine and theirs both
// changed base. Returns (merged, true) on clean merge or (nil, false) on clash.
func merge3Lines(base, mine, theirs []byte) ([]byte, bool) {
	if string(mine) == string(theirs) {
		return mine, true
	}
	if string(mine) == string(base) {
		return theirs, true
	}
	if string(theirs) == string(base) {
		return mine, true
	}
	bText, mText, tText := string(base), string(mine), string(theirs)
	trailingNL := strings.HasSuffix(mText, "\n") || strings.HasSuffix(tText, "\n")
	bLines := strings.Split(strings.TrimSuffix(bText, "\n"), "\n")
	mLines := strings.Split(strings.TrimSuffix(mText, "\n"), "\n")
	tLines := strings.Split(strings.TrimSuffix(tText, "\n"), "\n")
	if len(bLines) != len(mLines) || len(bLines) != len(tLines) {
		return nil, false
	}
	out := make([]string, len(bLines))
	for i := range bLines {
		b, m, t := bLines[i], mLines[i], tLines[i]
		switch {
		case m == t:
			out[i] = m
		case m == b:
			out[i] = t
		case t == b:
			out[i] = m
		default:
			return nil, false
		}
	}
	joined := strings.Join(out, "\n")
	if trailingNL {
		joined += "\n"
	}
	return []byte(joined), true
}

type preparedUpdateFile struct {
	rel      string
	change   string
	fate     string
	clash    bool
	local    []byte
	upstream []byte
	result   []byte
	mode     os.FileMode
	diff     []webviews.DiffLine
}

func (s *Server) prepareSkillUpdateFiles(ctx context.Context, home catalog.SkillHome, name kernel.Slug, entry skillUpdateEntry, totalBytes *int64) ([]preparedUpdateFile, error) {
	if totalBytes == nil {
		var localTotal int64
		totalBytes = &localTotal
	}
	if capErr := validateSkillBlobsCapWithUsed(entry.Blobs, *totalBytes); capErr != nil {
		return nil, capErr
	}
	root, _, hasRoot := s.skillRepoRoot(home)
	folderRel := skillFolderRel(home, name)
	owner, repo, _, _, pErr := parseGitHubInput(entry.Source)
	if pErr != nil {
		return nil, pErr
	}
	prefix := strings.TrimSuffix(entry.Folder, "/") + "/"
	// Lazily load base tree blobs if we have a tree SHA baseline pin.
	var baseBlobs map[string]string
	loadBaseBlob := func(rel string) ([]byte, bool) {
		pin := entry.BaselinePin
		if len(pin) != 40 {
			pin = entry.LocalPin
		}
		if len(pin) != 40 {
			return nil, false
		}
		if baseBlobs == nil {
			baseBlobs = make(map[string]string)
			if tree, tErr := s.fetchGitHubTree(ctx, owner, repo, pin); tErr == nil {
				for _, te := range tree.Tree {
					if te.Type == "blob" {
						baseBlobs[te.Path] = te.SHA
					}
				}
			}
		}
		sha, ok := baseBlobs[rel]
		if !ok {
			return nil, false
		}
		raw, err := s.fetchGitHubBlobCapped(ctx, owner, repo, sha, totalBytes)
		if err != nil {
			return nil, false
		}
		return raw, true
	}

	var out []preparedUpdateFile
	for _, b := range entry.Blobs {
		rel := strings.TrimPrefix(b.Path, prefix)
		if rel == "" || strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
			continue
		}
		upBytes, bErr := s.fetchGitHubBlobCapped(ctx, owner, repo, b.SHA, totalBytes)
		if bErr != nil {
			return nil, bErr
		}
		var localBytes []byte
		var hasLocal bool
		if hasRoot {
			if lb, lErr := safefs.ReadBoundedRegular(filepath.Join(root, filepath.FromSlash(folderRel), filepath.FromSlash(rel)), 4*1024*1024); lErr == nil {
				localBytes = lb
				hasLocal = true
			}
		}
		mode := os.FileMode(0o644)
		if b.Mode == "100755" {
			mode = 0o755
		}
		if hasLocal && string(localBytes) == string(upBytes) {
			out = append(out, preparedUpdateFile{
				rel:      rel,
				local:    localBytes,
				upstream: upBytes,
				result:   upBytes,
				mode:     mode,
			})
			continue
		}
		change := "Changed"
		fate := "Uses the new version"
		clash := false
		result := upBytes
		if !hasLocal {
			change = "New file"
			fate = "Added"
		} else if baseBytes, hasBase := loadBaseBlob(rel); hasBase && string(localBytes) != string(baseBytes) {
			if merged, okM := merge3Lines(baseBytes, localBytes, upBytes); okM {
				fate = "Merged with your edits"
				result = merged
			} else {
				clash = true
				fate = "Clash: choose"
				result = upBytes
			}
		}
		out = append(out, preparedUpdateFile{
			rel:      rel,
			change:   change,
			fate:     fate,
			clash:    clash,
			local:    localBytes,
			upstream: upBytes,
			result:   result,
			mode:     mode,
			diff:     interleavedLineDiff(string(localBytes), string(result)),
		})
	}
	return out, nil
}

func interleavedLineDiff(oldText, newText string) []webviews.DiffLine {
	oldLines := []string{}
	if oldText != "" {
		oldLines = strings.Split(strings.TrimSuffix(oldText, "\n"), "\n")
	}
	newLines := []string{}
	if newText != "" {
		newLines = strings.Split(strings.TrimSuffix(newText, "\n"), "\n")
	}
	m, n := len(oldLines), len(newLines)
	// Simple LCS DP for bounded skill files.
	if m*n > 200_000 {
		return simpleLineDiff(oldText, newText)
	}
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var out []webviews.DiffLine
	i, j := 0, 0
	for i < m || j < n {
		switch {
		case i < m && j < n && oldLines[i] == newLines[j]:
			out = append(out, webviews.DiffLine{Class: "ctx", Text: " " + oldLines[i]})
			i++
			j++
		case i < m && (j == n || dp[i+1][j] >= dp[i][j+1]):
			out = append(out, webviews.DiffLine{Class: "del", Text: "-" + oldLines[i]})
			i++
		default:
			out = append(out, webviews.DiffLine{Class: "add", Text: "+" + newLines[j]})
			j++
		}
	}
	return out
}

func (s *Server) handleSkillUpdatePreview(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerPage(w, r)
	if !ok {
		return
	}
	home, ok := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !ok || err != nil {
		s.handleNotFound(w, r)
		return
	}
	homeStr := skillHomeKey(home)
	key := homeStr + "/" + name.String()
	href := fmt.Sprintf("/skills/%s/%s", homeStr, name.String())
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Update "+name.String(), frame)
	page.BackHref = href
	page.Flash = editFlashFromQuery(r.URL.Query())

	liveLocal := s.currentSkillLocalPin(home, name)
	s.skillUpdates.mu.Lock()
	checked := !s.skillUpdates.checked.IsZero()
	entry, hasEntry := s.skillUpdates.rows[key]
	if hasEntry {
		if liveLocal != "" {
			entry.LocalPin = liveLocal
		}
		entry.PreviewedSession = sessKey
		entry.PreviewedLocal = entry.LocalPin
		entry.PreviewedUpstream = entry.UpstreamPin
		s.skillUpdates.rows[key] = entry
	}
	s.skillUpdates.mu.Unlock()

	if !checked || !hasEntry {
		s.renderPage(w, "update.html", webviews.UpdatePage{
			Page:       page,
			State:      "Not checked yet",
			Checked:    false,
			SendOnSave: page.Sync != nil && page.Sync.On(),
			Action:     href + "/update",
		})
		return
	}

	prepared, prepErr := s.prepareSkillUpdateFiles(r.Context(), home, name, entry, nil)
	var files []webviews.UpdateFileView
	if prepErr == nil {
		n := 0
		for _, pf := range prepared {
			if pf.change == "" {
				continue
			}
			n++
			files = append(files, webviews.UpdateFileView{
				N:      n,
				Path:   pf.rel,
				Change: pf.change,
				Fate:   pf.fate,
				Clash:  pf.clash,
				Lines:  pf.diff,
			})
		}
	}
	lockNote := "The lock file is updated right after the commit."
	if home.Kind == catalog.SkillHomeProject {
		lockNote = "The project lock file (skills-lock.json) is updated in the same change."
	}
	stateText := "Up to date"
	canApply := prepErr == nil && len(files) > 0 && entry.Status != "up_to_date"
	if prepErr != nil {
		stateText = prepErr.Error()
	} else if canApply {
		stateText = "Update available"
	}
	s.renderPage(w, "update.html", webviews.UpdatePage{
		Page:        page,
		Source:      entry.Source,
		State:       stateText,
		Checked:     true,
		CanApply:    canApply,
		SendOnSave:  page.Sync != nil && page.Sync.On(),
		Action:      href + "/update",
		LocalPin:    entry.LocalPin,
		UpstreamPin: entry.UpstreamPin,
		Files:       files,
		LockNote:    lockNote,
	})
}

func (s *Server) handleSkillUpdateApply(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	homeStr := skillHomeKey(home)
	key := homeStr + "/" + name.String()
	s.skillUpdates.mu.Lock()
	entry, hasEntry := s.skillUpdates.rows[key]
	s.skillUpdates.mu.Unlock()
	if !hasEntry {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Run Check for updates first.")
		return
	}
	wantLocal := strings.TrimSpace(form.Get("local"))
	if wantLocal == "" {
		wantLocal = strings.TrimSpace(form.Get("local_pin"))
	}
	wantUpstream := strings.TrimSpace(form.Get("upstream"))
	if wantUpstream == "" {
		wantUpstream = strings.TrimSpace(form.Get("upstream_pin"))
	}
	if wantLocal == "" || wantUpstream == "" || wantLocal != entry.LocalPin || wantUpstream != entry.UpstreamPin {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "The skill or its source changed since the preview. Open it again; nothing was updated.")
		return
	}
	if livePin := s.currentSkillLocalPin(home, name); livePin != "" && livePin != entry.LocalPin {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "The skill or its source changed since the preview. Open it again; nothing was updated.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
		return
	}
	prepared, pErr := s.prepareSkillUpdateFiles(r.Context(), home, name, entry, nil)
	if pErr != nil {
		status := http.StatusBadGateway
		if strings.Contains(pErr.Error(), "maximum file count") || strings.Contains(pErr.Error(), "maximum size") || strings.Contains(pErr.Error(), "aggregate cap") {
			status = http.StatusRequestEntityTooLarge
		}
		s.writeForbiddenOrJSON(w, r, status, pErr.Error())
		return
	}
	// Collect explicit per-file clash choices (p<N>=path, c<N>=mine|theirs).
	choices := make(map[string]string)
	for k, vals := range form {
		if strings.HasPrefix(k, "p") && len(k) > 1 && len(vals) > 0 {
			num := k[1:]
			if ch := strings.TrimSpace(form.Get("c" + num)); ch != "" {
				choices[vals[0]] = ch
			}
		}
	}

	folderRel := skillFolderRel(home, name)
	var touched []string
	var filesToWrite []preparedUpdateFile
	var hashInputs []store.LockFileInput
	needsReviewGate := entry.Status == "flagged"
	for _, pf := range prepared {
		if pf.clash {
			choice := choices[pf.rel]
			if choice != "mine" && choice != "theirs" {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, fmt.Sprintf("Choose whether to keep your edits or use the new version for %s.", pf.rel))
				return
			}
			if choice == "mine" {
				pf.result = pf.local
				pf.change = ""
			} else {
				pf.result = pf.upstream
			}
		}
		if sErr := hubapi.NoSecret(pf.rel, string(pf.result)); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		hashInputs = append(hashInputs, store.LockFileInput{Path: pf.rel, Bytes: pf.result})
		if pf.change != "" {
			if pf.mode&0o111 != 0 {
				needsReviewGate = true
			}
			if flags := scan.Scan(string(pf.result), scan.FormatOf(pf.rel)); len(flags) > 0 {
				needsReviewGate = true
			}
			touched = append(touched, folderRel+"/"+pf.rel)
			filesToWrite = append(filesToWrite, pf)
		}
	}
	if needsReviewGate {
		previewed := entry.PreviewedSession != "" &&
			webauth.SameSecret(entry.PreviewedSession, sessKey) &&
			entry.PreviewedLocal == entry.LocalPin &&
			entry.PreviewedUpstream == entry.UpstreamPin
		if !previewed {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Review the flagged or executable update on its preview page before applying.")
			return
		}
	}
	nowRFC := time.Unix(int64(nowUnix()), 0).UTC().Format(time.RFC3339) // #nosec G115 -- unix timestamp in range
	var projLockText string
	if home.Kind == catalog.SkillHomeProject {
		projLockPath := store.ProjectLockPath(root)
		lf, lfErr := store.ReadLockFile(projLockPath, store.LockKindProject)
		ignoreErr(lfErr)
		if lf == nil {
			lf = store.FreshLockFile(projLockPath, store.LockKindProject)
		}
		ch := store.ComputedHash(hashInputs)
		if txt, okW := lf.WithBaseline(name.String(), entry.Source, store.LockBaseline{
			Kind:  store.BaselineContent,
			Value: ch,
		}, nowRFC); okW {
			projLockText = txt
			touched = append(touched, "skills-lock.json")
		}
	}
	if len(touched) > 0 {
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    repoKind,
			Root:    root,
			Paths:   touched,
			Message: fmt.Sprintf("Update %s from %s", name.String(), entry.Source),
		}}, func() error {
			for _, pf := range filesToWrite {
				dst := filepath.Join(root, filepath.FromSlash(folderRel), filepath.FromSlash(pf.rel))
				if mkErr := os.MkdirAll(filepath.Dir(dst), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder
					return mkErr
				}
				if wErr := safefs.WriteAtomicPath(dst, pf.result, pf.mode); wErr != nil {
					return wErr
				}
			}
			if projLockText != "" {
				return safefs.WriteAtomicPath(store.ProjectLockPath(root), []byte(projLockText), 0o644)
			}
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
	}
	if home.Kind == catalog.SkillHomePrivate {
		if globalLock, globalLockPath := s.loadGlobalLock(); globalLock != nil && globalLockPath != "" {
			if txt, okW := globalLock.WithBaseline(name.String(), entry.Source, store.LockBaseline{
				Kind:  store.BaselineTree,
				Value: entry.UpstreamPin,
			}, nowRFC); okW {
				ignoreErr(store.WriteGlobalLock(globalLockPath, txt))
			}
		}
	}
	s.skillUpdates.mu.Lock()
	entry.Status = "up_to_date"
	entry.LocalPin = entry.UpstreamPin
	s.skillUpdates.rows[key] = entry
	s.skillUpdates.mu.Unlock()
	if len(touched) == 0 {
		target := fmt.Sprintf("/skills/%s/%s/update?kept=1", homeStr, name.String())
		if wantsJSON(r.Header) {
			writeJSON(w, http.StatusOK, hubapi.NewDone(target, false, nil))
			return
		}
		http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- internal relative route
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s/update?updated=1", homeStr, name.String()))
}

func upsertGlobalLockRecords(lfPath, source, gitRef string, names []string, pins, folders map[string]string, nowRFC string) {
	if lfPath == "" || len(names) == 0 {
		return
	}
	var root map[string]any
	if raw, err := safefs.ReadBoundedRegular(lfPath, 2*1024*1024); err == nil {
		if jErr := json.Unmarshal(raw, &root); jErr != nil {
			root = nil
		}
	}
	if root == nil {
		root = map[string]any{
			"version": 3,
			"skills":  map[string]any{},
		}
	}
	skills, ok := root["skills"].(map[string]any)
	if !ok || skills == nil {
		skills = map[string]any{}
		root["skills"] = skills
	}
	sourceURL := "https://github.com/" + source + ".git"
	for _, nm := range names {
		var entry map[string]any
		if prev, has := skills[nm].(map[string]any); has && prev != nil {
			if prevSrc, okSrc := prev["source"].(string); okSrc && prevSrc == source {
				entry = prev
			}
		}
		if entry == nil {
			entry = map[string]any{}
		}
		if _, hasInst := entry["installedAt"]; !hasInst {
			entry["installedAt"] = nowRFC
		}
		entry["source"] = source
		entry["sourceType"] = "github"
		entry["sourceUrl"] = sourceURL
		if gitRef != "" {
			entry["ref"] = gitRef
		}
		if folder, hasF := folders[nm]; hasF {
			if folder == "" {
				entry["skillPath"] = "SKILL.md"
			} else {
				entry["skillPath"] = folder + "/SKILL.md"
			}
		}
		entry["skillFolderHash"] = pins[nm]
		entry["updatedAt"] = nowRFC
		skills[nm] = entry
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return
	}
	ignoreErr(store.WriteGlobalLock(lfPath, buf.String()))
}
