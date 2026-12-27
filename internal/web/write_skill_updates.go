package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// checkSkillUpdates runs a full GitHub update check across all tracked skills,
// preserving rec.GitRef, running prepareSkillUpdateFiles for 3-way merge,
// conflict detection, executable checks, and content-scanner flags, and storing
// the results in s.skillUpdates.
func (s *Server) checkSkillUpdates(ctx context.Context) (checked int, updatable int, err error) {
	snap, snapErr := s.state.Snapshot()
	if snapErr != nil {
		return 0, 0, &hubapi.WriteError{Status: http.StatusInternalServerError, Message: "Something went wrong.", Wrapped: snapErr}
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
		owner, repo, ref, sub, pErr := parseGitHubInput(src)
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
			tree, tErr = s.fetchGitHubTree(ctx, owner, repo, ref)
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
				GitRef: ref, Status: "error", Short: "Error", ClassLabel: "Error", Detail: detail,
			}
			continue
		}
		folder := skillFolderFromLockRecord(rec, sk.Name.String())
		if !hasRec && sub != "" {
			folder = sub
		}
		upSHA, blobs := folderTreeEntries(tree, folder)
		if upSHA == "" || len(blobs) == 0 {
			results[key] = skillUpdateEntry{
				Key: key, Home: sk.Home, HomeKey: homeStr, Name: sk.Name, Source: owner + "/" + repo,
				GitRef: ref, Folder: folder, Status: "error", Short: "Error", ClassLabel: "Error", Detail: "Skill folder not found upstream.",
			}
			continue
		}
		localSHA := s.currentSkillLocalPin(sk.Home, sk.Name)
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
		var flags []string
		for _, b := range blobs {
			if b.Mode == "100755" {
				flags = append(flags, "Executable script (0755): "+strings.TrimPrefix(b.Path, folder+"/"))
			} else if b.Mode != "100644" {
				flags = append(flags, fmt.Sprintf("Unsupported file mode (%s): %s", b.Mode, strings.TrimPrefix(b.Path, folder+"/")))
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
		} else if prep, pErr := s.prepareSkillUpdateFiles(ctx, sk.Home, sk.Name, candidate, nil); pErr == nil {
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
		if status == "clean" || status == "merged" {
			updatable++
		}
		candidate.Status = status
		candidate.Short = shortLbl
		candidate.ClassLabel = classLbl
		candidate.Detail = detail
		candidate.Flags = flags
		results[key] = candidate
	}
	sort.Strings(order)

	if s.skillUpdates != nil {
		s.skillUpdates.mu.Lock()
		s.skillUpdates.checked = time.Unix(int64(nowUnix()), 0).UTC() // #nosec G115 -- unix timestamp in range
		s.skillUpdates.rows = results
		s.skillUpdates.order = order
		s.skillUpdates.mu.Unlock()
	}
	return len(results), updatable, nil
}

type skillUpdateBatchPick struct {
	Key               string
	LocalPin          string
	UpstreamPin       string
	OverwriteConflict bool
	RequirePins       bool
}

// applySkillUpdatesBatch applies one or more clean/merged (or explicitly opted-in
// conflict) skill updates atomically per repository root, writing via store.WriteFile
// and updating project skills-lock.json and global lock records.
func (s *Server) applySkillUpdatesBatch(ctx context.Context, h http.Header, csrf string, picks []skillUpdateBatchPick) (int, error) {
	if len(picks) == 0 {
		return 0, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Select at least one skill to update."}
	}
	type selectedSkill struct {
		entry             skillUpdateEntry
		overwriteConflict bool
	}
	var selected []selectedSkill
	if s.skillUpdates != nil {
		s.skillUpdates.mu.Lock()
		for _, p := range picks {
			e, exists := s.skillUpdates.rows[p.Key]
			if !exists {
				s.skillUpdates.mu.Unlock()
				return 0, &hubapi.WriteError{Status: http.StatusConflict, Message: "Run Check for updates first."}
			}
			checkPins := p.RequirePins || p.LocalPin != "" || p.UpstreamPin != ""
			if checkPins && (p.LocalPin == "" || p.UpstreamPin == "" || p.LocalPin != e.LocalPin || p.UpstreamPin != e.UpstreamPin) {
				s.skillUpdates.mu.Unlock()
				return 0, &hubapi.WriteError{
					Status:  http.StatusConflict,
					Message: fmt.Sprintf("Skill '%s' or its source changed since the preview. Open Update all again; nothing was updated.", e.Name.String()),
				}
			}
			if e.Status == "flagged" {
				s.skillUpdates.mu.Unlock()
				return 0, &hubapi.WriteError{
					Status:  http.StatusConflict,
					Message: fmt.Sprintf("Skill '%s' is flagged and cannot be updated in batch; review it on its own.", e.Name.String()),
				}
			}
			if e.Status == "conflict" && !p.OverwriteConflict {
				continue
			}
			if e.Status != "clean" && e.Status != "merged" && e.Status != "conflict" {
				continue
			}
			selected = append(selected, selectedSkill{entry: e, overwriteConflict: p.OverwriteConflict})
		}
		s.skillUpdates.mu.Unlock()
	}
	if len(selected) == 0 {
		return 0, &hubapi.WriteError{Status: http.StatusConflict, Message: "No skills selected; review flagged skills on their own."}
	}

	type fetchedFile struct {
		rel  string
		data []byte
	}
	type stagedSkill struct {
		entry      skillUpdateEntry
		root       string
		repoKind   catalog.RepoKind
		files      []fetchedFile
		hashInputs []store.LockFileInput
	}
	var staged []stagedSkill
	var batchTotalBytes int64
	for _, sel := range selected {
		entry := sel.entry
		if livePin := s.currentSkillLocalPin(entry.Home, entry.Name); livePin != "" && entry.LocalPin != "" && livePin != entry.LocalPin {
			return 0, &hubapi.WriteError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("Skill '%s' changed since the preview. Open Update all again; nothing was updated.", entry.Name.String()),
			}
		}
		root, repoKind, hasRoot := s.skillRepoRoot(entry.Home)
		if !hasRoot {
			continue
		}
		prep, pErr := s.prepareSkillUpdateFiles(ctx, entry.Home, entry.Name, entry, &batchTotalBytes)
		if pErr != nil {
			status := http.StatusBadGateway
			if strings.Contains(pErr.Error(), "aggregate cap") || strings.Contains(pErr.Error(), "maximum") {
				status = http.StatusRequestEntityTooLarge
			}
			return 0, &hubapi.WriteError{Status: status, Message: pErr.Error(), Wrapped: pErr}
		}
		var files []fetchedFile
		var hashInputs []store.LockFileInput
		skipSkill := false
		for _, pf := range prep {
			if pf.mode&0o111 != 0 {
				return 0, &hubapi.WriteError{
					Status:  http.StatusConflict,
					Message: fmt.Sprintf("Skill '%s' adds or changes an executable script and cannot be updated in batch; review it on its own.", entry.Name.String()),
				}
			}
			data := pf.result
			if pf.clash {
				if !sel.overwriteConflict {
					skipSkill = true
					break
				}
				data = pf.upstream
			}
			if sErr := hubapi.NoSecret(pf.rel, string(data)); sErr != nil {
				return 0, &hubapi.WriteError{Status: http.StatusConflict, Message: sErr.Error(), Secret: true, Wrapped: sErr}
			}
			if flags := scan.Scan(string(data), scan.FormatOf(pf.rel)); len(flags) > 0 {
				return 0, &hubapi.WriteError{
					Status:  http.StatusConflict,
					Message: fmt.Sprintf("Skill '%s' is flagged (%s) and cannot be updated in batch; review it on its own.", entry.Name.String(), flags[0].Label),
				}
			}
			hashInputs = append(hashInputs, store.LockFileInput{Path: pf.rel, Bytes: data})
			if pf.change != "" {
				files = append(files, fetchedFile{rel: pf.rel, data: data})
			}
		}
		if skipSkill || len(files) == 0 {
			continue
		}
		staged = append(staged, stagedSkill{
			entry:      entry,
			root:       root,
			repoKind:   repoKind,
			files:      files,
			hashInputs: hashInputs,
		})
	}
	if len(staged) == 0 {
		return 0, nil
	}

	nowRFC := time.Unix(int64(nowUnix()), 0).UTC().Format(time.RFC3339) // #nosec G115 -- unix timestamp in range
	type repoBatch struct {
		kind         catalog.RepoKind
		root         string
		paths        []string
		names        []string
		items        []stagedSkill
		projLockText string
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
		rb := batchesByRoot[rootKey]
		if rb == nil {
			continue
		}
		// Compute project skills-lock.json update once per project repo.
		var projLF *store.LockFile
		for _, item := range rb.items {
			if item.entry.Home.Kind != catalog.SkillHomeProject {
				continue
			}
			if projLF == nil {
				pPath := store.ProjectLockPath(rb.root)
				lf, lfErr := store.ReadLockFile(pPath, store.LockKindProject)
				ignoreErr(lfErr)
				if lf == nil {
					lf = store.FreshLockFile(pPath, store.LockKindProject)
				}
				projLF = lf
			}
			ch := store.ComputedHash(item.hashInputs)
			if txt, okW := projLF.WithBaseline(item.entry.Name.String(), item.entry.Source, store.LockBaseline{
				Kind:  store.BaselineContent,
				Value: ch,
			}, nowRFC); okW {
				rb.projLockText = txt
				// Refresh in-memory parsed lockfile for any additional skills in the same project repo.
				if parsed, pErr := store.ParseLockFile(txt, store.ProjectLockPath(rb.root), store.LockKindProject); pErr == nil && parsed != nil {
					projLF = parsed
				}
			}
		}
		if rb.projLockText != "" {
			rb.paths = append(rb.paths, "skills-lock.json")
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
	if _, cErr := hubapi.CommitChange(s.state, h, csrf, repoChanges, func() error {
		for _, rootKey := range batchOrder {
			rb := batchesByRoot[rootKey]
			if rb == nil {
				continue
			}
			for _, item := range rb.items {
				folderRel := skillFolderRel(item.entry.Home, item.entry.Name)
				for _, f := range item.files {
					if wErr := store.WriteFile(item.root, folderRel+"/"+f.rel, f.data); wErr != nil {
						return wErr
					}
				}
			}
			if rb.projLockText != "" {
				if wErr := store.WriteFile(rb.root, "skills-lock.json", []byte(rb.projLockText)); wErr != nil {
					return wErr
				}
			}
		}
		return nil
	}); cErr != nil {
		return 0, cErr
	}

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
		if s.skillUpdates != nil {
			s.skillUpdates.mu.Lock()
			entry.Status = "up_to_date"
			entry.Short = "Up to date"
			entry.LocalPin = entry.UpstreamPin
			s.skillUpdates.rows[entry.Key] = entry
			s.skillUpdates.mu.Unlock()
		}
	}
	return updatedCount, nil
}

type singleSkillUpdateReq struct {
	Home        catalog.SkillHome
	Name        kernel.Slug
	LocalPin    string
	UpstreamPin string
	RequirePins bool
	Choices     map[string]string
}

// applySingleSkillUpdate applies an update to one skill, enforcing pin TOCTOU
// checks, clash choices, NoSecret, PreviewedSession gating for flagged or
// executable updates, store.WriteFileMode, and lockfile updates.
func (s *Server) applySingleSkillUpdate(ctx context.Context, h http.Header, csrf, sessKey string, req singleSkillUpdateReq) (bool, error) {
	homeStr := skillHomeKey(req.Home)
	key := homeStr + "/" + req.Name.String()
	var entry skillUpdateEntry
	var hasEntry bool
	if s.skillUpdates != nil {
		s.skillUpdates.mu.Lock()
		entry, hasEntry = s.skillUpdates.rows[key]
		s.skillUpdates.mu.Unlock()
	}
	if !hasEntry {
		return false, &hubapi.WriteError{Status: http.StatusConflict, Message: "Run Check for updates first."}
	}
	checkPins := req.RequirePins || req.LocalPin != "" || req.UpstreamPin != ""
	if checkPins && (req.LocalPin == "" || req.UpstreamPin == "" || req.LocalPin != entry.LocalPin || req.UpstreamPin != entry.UpstreamPin) {
		return false, &hubapi.WriteError{
			Status:  http.StatusConflict,
			Message: "The skill or its source changed since the preview. Open it again; nothing was updated.",
		}
	}
	if livePin := s.currentSkillLocalPin(req.Home, req.Name); livePin != "" && entry.LocalPin != "" && livePin != entry.LocalPin {
		return false, &hubapi.WriteError{
			Status:  http.StatusConflict,
			Message: "The skill or its source changed since the preview. Open it again; nothing was updated.",
		}
	}
	root, repoKind, hasRoot := s.skillRepoRoot(req.Home)
	if !hasRoot {
		return false, &hubapi.WriteError{Status: http.StatusNotFound, Message: "Repository not found."}
	}
	prepared, pErr := s.prepareSkillUpdateFiles(ctx, req.Home, req.Name, entry, nil)
	if pErr != nil {
		status := http.StatusBadGateway
		if strings.Contains(pErr.Error(), "maximum file count") || strings.Contains(pErr.Error(), "maximum size") || strings.Contains(pErr.Error(), "aggregate cap") {
			status = http.StatusRequestEntityTooLarge
		}
		return false, &hubapi.WriteError{Status: status, Message: pErr.Error(), Wrapped: pErr}
	}

	folderRel := skillFolderRel(req.Home, req.Name)
	var touched []string
	var filesToWrite []preparedUpdateFile
	var hashInputs []store.LockFileInput
	needsReviewGate := entry.Status == "flagged"
	for _, pf := range prepared {
		if pf.clash {
			choice := req.Choices[pf.rel]
			if choice != "mine" && choice != "theirs" {
				return false, &hubapi.WriteError{
					Status:  http.StatusBadRequest,
					Message: fmt.Sprintf("Choose whether to keep your edits or use the new version for %s.", pf.rel),
				}
			}
			if choice == "mine" {
				pf.result = pf.local
				pf.change = ""
			} else {
				pf.result = pf.upstream
			}
		}
		if sErr := hubapi.NoSecret(pf.rel, string(pf.result)); sErr != nil {
			return false, &hubapi.WriteError{Status: http.StatusConflict, Message: sErr.Error(), Secret: true, Wrapped: sErr}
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
			return false, &hubapi.WriteError{
				Status:  http.StatusConflict,
				Message: "Review the flagged or executable update on its preview page before applying.",
			}
		}
	}
	nowRFC := time.Unix(int64(nowUnix()), 0).UTC().Format(time.RFC3339) // #nosec G115 -- unix timestamp in range
	var projLockText string
	if req.Home.Kind == catalog.SkillHomeProject {
		projLockPath := store.ProjectLockPath(root)
		lf, lfErr := store.ReadLockFile(projLockPath, store.LockKindProject)
		ignoreErr(lfErr)
		if lf == nil {
			lf = store.FreshLockFile(projLockPath, store.LockKindProject)
		}
		ch := store.ComputedHash(hashInputs)
		if txt, okW := lf.WithBaseline(req.Name.String(), entry.Source, store.LockBaseline{
			Kind:  store.BaselineContent,
			Value: ch,
		}, nowRFC); okW {
			projLockText = txt
			touched = append(touched, "skills-lock.json")
		}
	}
	if len(touched) > 0 {
		if _, cErr := hubapi.CommitChange(s.state, h, csrf, []store.RepoChange{{
			Kind:    repoKind,
			Root:    root,
			Paths:   touched,
			Message: fmt.Sprintf("Update %s from %s", req.Name.String(), entry.Source),
		}}, func() error {
			for _, pf := range filesToWrite {
				if wErr := store.WriteFileMode(root, folderRel+"/"+pf.rel, pf.result, pf.mode&0o111 != 0); wErr != nil {
					return wErr
				}
			}
			if projLockText != "" {
				return store.WriteFile(root, "skills-lock.json", []byte(projLockText))
			}
			return nil
		}); cErr != nil {
			return false, cErr
		}
	}
	if req.Home.Kind == catalog.SkillHomePrivate {
		if globalLock, globalLockPath := s.loadGlobalLock(); globalLock != nil && globalLockPath != "" {
			if txt, okW := globalLock.WithBaseline(req.Name.String(), entry.Source, store.LockBaseline{
				Kind:  store.BaselineTree,
				Value: entry.UpstreamPin,
			}, nowRFC); okW {
				ignoreErr(store.WriteGlobalLock(globalLockPath, txt))
			}
		}
	}
	if s.skillUpdates != nil {
		s.skillUpdates.mu.Lock()
		entry.Status = "up_to_date"
		entry.Short = "Up to date"
		entry.LocalPin = entry.UpstreamPin
		s.skillUpdates.rows[key] = entry
		s.skillUpdates.mu.Unlock()
	}
	return len(touched) > 0, nil
}

type githubInstallReq struct {
	RepoInput       string
	GitRef          string
	Target          string
	ExplicitFolders []string
	ExplicitOnly    bool
	FilterSkills    []string
	Pins            map[string]string
	RequirePins     bool
}

type githubInstallResult struct {
	TargetHome catalog.SkillHome
	Owner      string
	Repo       string
	Added      []string
}

// installGitHubSkills installs one or more clean skills from a public GitHub
// repository, enforcing discovery pin verification (when required or provided),
// Lstat duplicate refusal, regular blob mode 100644, NoSecret, unconditional
// scan.Scan, store.WriteFile, and lockfile updates.
func (s *Server) installGitHubSkills(ctx context.Context, h http.Header, csrf string, req githubInstallReq) (githubInstallResult, error) {
	owner, repo, parsedRef, subpath, pErr := parseGitHubInput(req.RepoInput)
	if pErr != nil {
		return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: pErr.Error()}
	}
	gitRef := strings.TrimSpace(req.GitRef)
	if gitRef == "" {
		gitRef = parsedRef
	}
	targetHome, okH := parseAddGitHubTarget(strings.TrimSpace(req.Target))
	if !okH {
		return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Unknown target scope."}
	}
	root, repoKind, hasRoot := s.skillRepoRoot(targetHome)
	if !hasRoot {
		return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "Target repository not configured."}
	}

	explicitMode := req.ExplicitOnly || len(req.ExplicitFolders) > 0
	if req.ExplicitOnly && len(req.ExplicitFolders) == 0 {
		return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Select at least one skill to add."}
	}
	if req.RequirePins && !explicitMode && len(req.FilterSkills) == 0 && len(req.Pins) == 0 {
		return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Select at least one skill to add."}
	}

	tree, tErr := s.fetchGitHubTree(ctx, owner, repo, gitRef)
	if tErr != nil {
		return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusBadGateway, Message: tErr.Error(), Wrapped: tErr}
	}

	var folders []string
	if explicitMode {
		folders = req.ExplicitFolders
	} else {
		subPrefix := ""
		if subpath != "" {
			subPrefix = strings.Trim(subpath, "/") + "/"
		}
		folderSet := map[string]struct{}{}
		for _, e := range tree.Tree {
			if e.Type != "blob" {
				continue
			}
			if e.Path == "SKILL.md" || strings.HasSuffix(e.Path, "/SKILL.md") {
				folder := strings.TrimSuffix(strings.TrimSuffix(e.Path, "SKILL.md"), "/")
				if subpath != "" && folder != strings.Trim(subpath, "/") && !strings.HasPrefix(e.Path, subPrefix) {
					continue
				}
				if _, dup := folderSet[folder]; !dup {
					folderSet[folder] = struct{}{}
					folders = append(folders, folder)
				}
			}
		}
		sort.Strings(folders)
		if len(folders) == 0 {
			return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "No SKILL.md folders found in that repository."}
		}
		if len(req.FilterSkills) > 0 {
			wantSet := make(map[string]bool, len(req.FilterSkills))
			for _, wn := range req.FilterSkills {
				wantSet[strings.Trim(wn, "/")] = true
			}
			filtered := make([]string, 0, len(folders))
			for _, f := range folders {
				if wantSet[f] || wantSet[path.Base(f)] {
					filtered = append(filtered, f)
				}
			}
			folders = filtered
		}
	}

	checkPins := req.RequirePins || len(req.Pins) > 0
	if checkPins {
		for _, folder := range folders {
			wantPin, hasPin := req.Pins[folder]
			if !hasPin || !kernel.IsHex(wantPin, 40) {
				return githubInstallResult{}, &hubapi.WriteError{
					Status:  http.StatusConflict,
					Message: "Missing discovery pin for one or more selected skills; discover again.",
				}
			}
		}
	}

	type pendingWrite struct {
		rel  string
		data []byte
	}
	var allWrites []pendingWrite
	var allPaths []string
	var addedNames []string
	var addedDstFolders []string
	addedSlugs := make(map[string]struct{})
	addedPins := make(map[string]string)
	addedFolders := make(map[string]string)
	addedHashInputs := make(map[string][]store.LockFileInput)
	var totalBytes int64

	strictPerFolder := explicitMode || len(req.FilterSkills) > 0

	for _, folder := range folders {
		slugRaw := path.Base(folder)
		if folder == "" {
			slugRaw = repo
		}
		slug, sErr := kernel.NewSlug(strings.ToLower(slugRaw))
		if sErr != nil {
			continue
		}
		if _, dup := addedSlugs[slug.String()]; dup {
			continue
		}
		dstFolderRel := skillFolderRel(targetHome, slug)
		dstFull := filepath.Join(root, filepath.FromSlash(dstFolderRel))
		if _, stErr := os.Lstat(dstFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under repo root
			if strictPerFolder {
				return githubInstallResult{}, &hubapi.WriteError{
					Status:   http.StatusConflict,
					Message:  fmt.Sprintf("A skill named %s already exists here.", slug.String()),
					Conflict: true,
				}
			}
			continue
		}
		treeSHA, blobs := folderTreeEntries(tree, folder)
		if checkPins {
			wantPin := req.Pins[folder]
			if treeSHA == "" || treeSHA != wantPin {
				return githubInstallResult{}, &hubapi.WriteError{
					Status:  http.StatusConflict,
					Message: fmt.Sprintf("'%s' changed on GitHub since you looked; discover again to review the new version.", slug.String()),
				}
			}
		}
		if len(blobs) == 0 {
			continue
		}
		if capErr := validateSkillBlobsCapWithUsed(blobs, totalBytes); capErr != nil {
			if strictPerFolder {
				return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusRequestEntityTooLarge, Message: capErr.Error(), Wrapped: capErr}
			}
			continue
		}
		prefix := ""
		if folder != "" {
			prefix = strings.TrimSuffix(folder, "/") + "/"
		}
		var skillFiles []pendingWrite
		var hashInputs []store.LockFileInput
		flaggedReason := ""
		for _, b := range blobs {
			if b.Mode != "100644" {
				flaggedReason = fmt.Sprintf("Skill '%s' contains unsupported file mode %s; only regular files (100644) can be installed from GitHub.", slug.String(), b.Mode)
				break
			}
			rel := strings.TrimPrefix(b.Path, prefix)
			if rel == "" || strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
				flaggedReason = fmt.Sprintf("Skill '%s' contains an invalid file path.", slug.String())
				break
			}
			raw, fErr := s.fetchGitHubBlobCapped(ctx, owner, repo, b.SHA, &totalBytes)
			if fErr != nil {
				status := http.StatusBadGateway
				if strings.Contains(fErr.Error(), "aggregate cap") {
					status = http.StatusRequestEntityTooLarge
				}
				return githubInstallResult{}, &hubapi.WriteError{Status: status, Message: fErr.Error(), Wrapped: fErr}
			}
			if secErr := hubapi.NoSecret(rel, string(raw)); secErr != nil {
				return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusConflict, Message: secErr.Error(), Secret: true, Wrapped: secErr}
			}
			if flags := scan.Scan(string(raw), scan.FormatOf(rel)); len(flags) > 0 {
				flaggedReason = fmt.Sprintf("Skill '%s' was refused by the content scanner (%s).", slug.String(), flags[0].Label)
				break
			}
			skillFiles = append(skillFiles, pendingWrite{rel: dstFolderRel + "/" + rel, data: raw})
			hashInputs = append(hashInputs, store.LockFileInput{Path: rel, Bytes: raw})
		}
		if flaggedReason != "" {
			if strictPerFolder {
				return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusConflict, Message: flaggedReason}
			}
			continue
		}
		if len(skillFiles) == 0 {
			continue
		}
		addedSlugs[slug.String()] = struct{}{}
		for _, sf := range skillFiles {
			allWrites = append(allWrites, sf)
			allPaths = append(allPaths, sf.rel)
		}
		addedNames = append(addedNames, slug.String())
		addedDstFolders = append(addedDstFolders, dstFolderRel)
		addedPins[slug.String()] = treeSHA
		addedFolders[slug.String()] = folder
		addedHashInputs[slug.String()] = hashInputs
	}
	if len(addedNames) == 0 {
		return githubInstallResult{}, &hubapi.WriteError{Status: http.StatusConflict, Message: "No clean new skills to add from that repository."}
	}

	nowRFC := time.Unix(int64(nowUnix()), 0).UTC().Format(time.RFC3339) // #nosec G115 -- unix timestamp in range
	var projLockText string
	if targetHome.Kind == catalog.SkillHomeProject {
		projLockPath := store.ProjectLockPath(root)
		lf, lfErr := store.ReadLockFile(projLockPath, store.LockKindProject)
		ignoreErr(lfErr)
		if lf == nil {
			lf = store.FreshLockFile(projLockPath, store.LockKindProject)
		}
		for _, nm := range addedNames {
			ch := store.ComputedHash(addedHashInputs[nm])
			if txt, okW := lf.WithBaseline(nm, owner+"/"+repo, store.LockBaseline{
				Kind:  store.BaselineContent,
				Value: ch,
			}, nowRFC); okW {
				projLockText = txt
				if parsed, pErr := store.ParseLockFile(txt, projLockPath, store.LockKindProject); pErr == nil && parsed != nil {
					lf = parsed
				}
			}
		}
		if projLockText != "" {
			allPaths = append(allPaths, "skills-lock.json")
		}
	}

	msg := fmt.Sprintf("Add %d skills from %s/%s", len(addedNames), owner, repo)
	if len(addedNames) == 1 {
		msg = fmt.Sprintf("Add skill %s from %s/%s", addedNames[0], owner, repo)
	}
	var applyErr *hubapi.WriteError
	if _, cErr := hubapi.CommitChange(s.state, h, csrf, []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   allPaths,
		Message: msg,
	}}, func() error {
		for _, dstFolderRel := range addedDstFolders {
			dstFull := filepath.Join(root, filepath.FromSlash(dstFolderRel))
			if _, stErr := os.Lstat(dstFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under repo root
				applyErr = &hubapi.WriteError{
					Status:   http.StatusConflict,
					Message:  "A skill with that name already exists here.",
					Conflict: true,
				}
				return applyErr
			}
		}
		for _, pw := range allWrites {
			if wErr := store.WriteFile(root, pw.rel, pw.data); wErr != nil {
				return wErr
			}
		}
		if projLockText != "" {
			return store.WriteFile(root, "skills-lock.json", []byte(projLockText))
		}
		return nil
	}); cErr != nil {
		if applyErr != nil {
			return githubInstallResult{}, applyErr
		}
		return githubInstallResult{}, cErr
	}

	if targetHome.Kind == catalog.SkillHomePrivate {
		_, lfPath := s.loadGlobalLock()
		if lfPath == "" {
			lfPath = store.GlobalLockPath(s.state.Sources.Home)
		}
		if lfPath != "" {
			upsertGlobalLockRecords(lfPath, owner+"/"+repo, gitRef, addedNames, addedPins, addedFolders, nowRFC)
		}
	}
	return githubInstallResult{
		TargetHome: targetHome,
		Owner:      owner,
		Repo:       repo,
		Added:      addedNames,
	}, nil
}
