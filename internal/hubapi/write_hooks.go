package hubapi

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/store"
)

// ResolveHookRepoScope maps a hook scope ("global" or a registered project slug)
// to its repository kind, root directory, and hooks subdirectory.
func ResolveHookRepoScope(s *State, scope string) (catalog.RepoKind, string, string, error) {
	if s == nil {
		return nil, "", "", &WriteError{Status: http.StatusNotFound, Message: "Hook repository is unavailable."}
	}
	if scope == "global" {
		for _, p := range s.Sources.Projects {
			if p.Name.String() == "global" {
				return nil, "", "", &WriteError{
					Status:  http.StatusConflict,
					Message: "A project is named global, so Mixtape can't tell which hook this is; edit it by hand.",
				}
			}
		}
		if s.Sources.Knowledge == "" {
			return nil, "", "", &WriteError{Status: http.StatusNotFound, Message: "Knowledge repository is not configured."}
		}
		return catalog.RepoKnowledge{}, s.Sources.Knowledge, store.HooksDir, nil
	}
	for _, p := range s.Sources.Projects {
		if p.Name.String() == scope {
			return catalog.RepoProject{Slug: p.Name}, p.Root, store.ProjectHooksDir, nil
		}
	}
	return nil, "", "", &WriteError{
		Status:  http.StatusConflict,
		Message: "That isn't a project Mixtape knows.",
	}
}

// SaveHookRequest describes creating or updating a hook manifest and script.
type SaveHookRequest struct {
	Scope       string
	Name        string
	IsNew       bool
	RequireBase bool
	BaseHash    string
	PreviewOnly bool
	Fields      store.HookFields
	Script      string
	RawMatcher  string
	Problems    []string
	Message     string
}

// HookWriteResult summarizes a validated or committed hook save/toggle.
type HookWriteResult struct {
	Scope        string
	Slug         kernel.Slug
	Fields       store.HookFields
	ManifestText string
	Script       string
	Problems     []string
	MatcherError bool
	Conflict     bool
	SHA          string
	Unchanged    bool
}

// ToggleHookRequest describes enabling or pausing an existing hook.
type ToggleHookRequest struct {
	Scope    string
	Name     string
	Enabled  *bool // nil toggles current state
	BaseHash string
}

// DeleteHookRequest describes deleting a global hook folder.
type DeleteHookRequest struct {
	Scope string
	Name  string
}

func capitalizeHookMsg(str string) string {
	if str == "" {
		return str
	}
	return strings.ToUpper(str[:1]) + str[1:]
}

// SaveHook validates and commits a hook's hook.toml and executable script using
// store.WriteFile/WriteFileMode (os.Root, symlink-refused), enforcing custom-mode
// matcher rules, isNew duplicate refusal, BaseHash checks under GitLock, and
// mandatory NoSecret checks across all fields.
func SaveHook(s *State, actor Actor, req SaveHookRequest) (HookWriteResult, error) {
	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		scope = "global"
	}
	repoKind, repoRoot, hooksDir, scopeErr := ResolveHookRepoScope(s, scope)
	if scopeErr != nil {
		return HookWriteResult{}, scopeErr
	}

	problems := slices.Clone(req.Problems)
	slug, slugErr := kernel.NewSlug(strings.TrimSpace(req.Name))
	if slugErr != nil {
		if req.PreviewOnly {
			problems = append(problems, "Name the hook with lowercase letters, digits and hyphens.")
		} else {
			return HookWriteResult{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Hook name must be a lowercase slug.",
			}
		}
	}

	var existing *store.LoadedHook
	if !req.IsNew && slugErr == nil {
		loaded, rErr := store.ReadHookIn(repoRoot, hooksDir, slug)
		if rErr != nil {
			return HookWriteResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: rErr.Error(),
				Wrapped: rErr,
			}
		}
		existing = &loaded
	}

	fields := req.Fields
	if fields.Mode == "" {
		fields.Mode = catalog.HookModeStandard
	}
	if !req.IsNew && existing != nil {
		fields.Run = existing.Manifest.Run
	}
	if fields.Run == "" {
		fields.Run = store.HookScriptName
	}

	matcherErr := false
	matcherRaw := strings.TrimSpace(req.RawMatcher)
	if matcherRaw == "" && fields.Matcher != nil {
		matcherRaw = strings.TrimSpace(*fields.Matcher)
	}
	if fields.Mode == catalog.HookModeCustom {
		hasToolEvent := false
		for _, ce := range fields.Events {
			if ce.TakesMatcher() {
				hasToolEvent = true
				break
			}
		}
		if matcherRaw != "" {
			if !hasToolEvent {
				matcherErr = true
				fields.Matcher = nil
				problems = append(problems, "A matcher only applies when a custom hook includes a tool event (before or after a tool runs).")
			} else {
				m := matcherRaw
				fields.Matcher = &m
			}
		} else {
			fields.Matcher = nil
		}
		fields.Replaces = nil
	} else {
		if matcherRaw != "" && fields.Event.TakesMatcher() {
			m := matcherRaw
			fields.Matcher = &m
		} else {
			fields.Matcher = nil
		}
	}

	manifestText, mErr := store.HookManifestText(fields)
	script := strings.ReplaceAll(req.Script, "\r\n", "\n")
	if mErr != nil {
		problems = append(problems, capitalizeHookMsg(mErr.Error()))
	}
	if sErr := store.CheckHookScript(script); sErr != nil {
		problems = append(problems, capitalizeHookMsg(sErr.Error()))
	}

	// Mandatory NoSecret checks on all fields before writing or previewing.
	if sErr := NoSecret("hook.toml", manifestText); sErr != nil {
		return HookWriteResult{}, &WriteError{Status: http.StatusConflict, Message: capitalizeHookMsg(sErr.Error()), Secret: true, Wrapped: sErr}
	}
	if sErr := NoSecret("the script", script); sErr != nil {
		return HookWriteResult{}, &WriteError{Status: http.StatusConflict, Message: capitalizeHookMsg(sErr.Error()), Secret: true, Wrapped: sErr}
	}
	if sErr := NoSecret("the description", fields.Description); sErr != nil {
		return HookWriteResult{}, &WriteError{Status: http.StatusConflict, Message: capitalizeHookMsg(sErr.Error()), Secret: true, Wrapped: sErr}
	}
	if matcherRaw != "" {
		if sErr := NoSecret("the matcher", matcherRaw); sErr != nil {
			return HookWriteResult{}, &WriteError{Status: http.StatusConflict, Message: capitalizeHookMsg(sErr.Error()), Secret: true, Wrapped: sErr}
		}
	}
	if req.IsNew {
		if sErr := NoSecret("the hook name", strings.TrimSpace(req.Name)); sErr != nil {
			return HookWriteResult{}, &WriteError{Status: http.StatusConflict, Message: capitalizeHookMsg(sErr.Error()), Secret: true, Wrapped: sErr}
		}
	}

	var folderRel, folderFull, hookExistsMsg string
	if slug.String() != "" {
		folderRel = store.HookFolderRelIn(hooksDir, slug)
		folderFull = filepath.Join(repoRoot, filepath.FromSlash(folderRel))
		hookExistsMsg = fmt.Sprintf("A hook named %s already exists in Mixtape.", slug.String())
		if req.IsNew {
			if _, stErr := os.Lstat(folderFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under hooksDir
				problems = append(problems, hookExistsMsg)
			}
		}
	}

	reqBase := strings.TrimSpace(req.BaseHash)
	checkBase := !req.IsNew && (req.RequireBase || reqBase != "")
	if checkBase && existing != nil && !req.PreviewOnly && len(problems) == 0 {
		if reqBase != existing.Base {
			problems = append(problems, fmt.Sprintf("hooks/%s changed since you opened it. Copy what you need and reload.", slug.String()))
		}
	}

	res := HookWriteResult{
		Scope:        scope,
		Slug:         slug,
		Fields:       fields,
		ManifestText: manifestText,
		Script:       script,
		Problems:     problems,
		MatcherError: matcherErr,
	}
	if req.PreviewOnly {
		return res, nil
	}
	if len(problems) > 0 {
		return res, &WriteError{
			Status:   http.StatusConflict,
			Message:  problems[0],
			Conflict: true,
		}
	}

	manifestRel := folderRel + "/hook.toml"
	scriptRel := folderRel + "/" + fields.Run
	commitMsg := strings.TrimSpace(req.Message)
	if commitMsg == "" {
		actionWord := "Edit"
		if req.IsNew {
			actionWord = "Create"
		}
		commitMsg = fmt.Sprintf("%s hook %s in Mixtape", actionWord, slug.String())
	}

	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    repoKind,
		Root:    repoRoot,
		Paths:   []string{manifestRel, scriptRel},
		Message: commitMsg,
	}}, func() error {
		if req.IsNew {
			if _, stErr := os.Lstat(folderFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under hooksDir
				applyErr = &WriteError{
					Status:   http.StatusConflict,
					Message:  hookExistsMsg,
					Conflict: true,
				}
				return applyErr
			}
		} else if checkBase {
			nowLoaded, rErr := store.ReadHookIn(repoRoot, hooksDir, slug)
			if rErr != nil {
				applyErr = &WriteError{
					Status:   http.StatusConflict,
					Message:  rErr.Error(),
					Conflict: true,
					Wrapped:  rErr,
				}
				return applyErr
			}
			if nowLoaded.Base != reqBase || (req.RequireBase && nowLoaded.Manifest.Run != fields.Run) {
				applyErr = &WriteError{
					Status:   http.StatusConflict,
					Message:  fmt.Sprintf("hooks/%s changed since you opened it. Copy what you need and reload.", slug.String()),
					Conflict: true,
				}
				return applyErr
			}
		}
		if wErr := store.WriteFile(repoRoot, manifestRel, []byte(manifestText)); wErr != nil {
			return wErr
		}
		return store.WriteFileMode(repoRoot, scriptRel, []byte(script), true)
	})
	if applyErr != nil {
		res.Conflict = applyErr.Conflict
		return res, applyErr
	}
	if cErr != nil {
		return res, cErr
	}
	res.SHA = outcome.SHA
	return res, nil
}

// ToggleHook enables or pauses a global or project hook under GitLock, enforcing
// mandatory NoSecret validation and symlink-refused store.WriteFile.
func ToggleHook(s *State, actor Actor, req ToggleHookRequest) (HookWriteResult, error) {
	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		scope = "global"
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(req.Name))
	if err != nil {
		return HookWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Hook not found.",
		}
	}
	repoKind, repoRoot, hooksDir, scopeErr := ResolveHookRepoScope(s, scope)
	if scopeErr != nil {
		return HookWriteResult{}, scopeErr
	}
	loaded, rErr := store.ReadHookIn(repoRoot, hooksDir, slug)
	if rErr != nil {
		return HookWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: rErr.Error(),
			Wrapped: rErr,
		}
	}
	wantEnabled := !loaded.Manifest.Enabled
	if req.Enabled != nil {
		wantEnabled = *req.Enabled
	}
	reqBase := strings.TrimSpace(req.BaseHash)
	if reqBase != "" && reqBase != loaded.Base {
		return HookWriteResult{}, &WriteError{
			Status:   http.StatusConflict,
			Message:  fmt.Sprintf("hooks/%s changed since you opened it. Reload and try again.", slug.String()),
			Conflict: true,
		}
	}
	fields := store.HookFieldsOf(loaded.Manifest)
	fields.Enabled = wantEnabled
	manifestText, mErr := store.HookManifestText(fields)
	if mErr != nil {
		return HookWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: mErr.Error(),
			Wrapped: mErr,
		}
	}
	if secErr := NoSecret("hook.toml", manifestText); secErr != nil {
		return HookWriteResult{}, &WriteError{
			Status:  http.StatusConflict,
			Message: secErr.Error(),
			Secret:  true,
			Wrapped: secErr,
		}
	}
	if loaded.Manifest.Enabled == wantEnabled {
		return HookWriteResult{
			Scope:        scope,
			Slug:         slug,
			Fields:       fields,
			ManifestText: manifestText,
			Unchanged:    true,
		}, nil
	}
	manifestRel := store.HookFolderRelIn(hooksDir, slug) + "/hook.toml"
	verb := "Pause"
	if wantEnabled {
		verb = "Enable"
	}
	msg := fmt.Sprintf("%s hook %s in Mixtape", verb, slug.String())
	if scope != "global" {
		msg = fmt.Sprintf("%s hook %s in %s", verb, slug.String(), scope)
	}
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    repoKind,
		Root:    repoRoot,
		Paths:   []string{manifestRel},
		Message: msg,
	}}, func() error {
		nowLoaded, nErr := store.ReadHookIn(repoRoot, hooksDir, slug)
		if nErr != nil {
			applyErr = &WriteError{Status: http.StatusNotFound, Message: nErr.Error(), Wrapped: nErr}
			return applyErr
		}
		if reqBase != "" && nowLoaded.Base != reqBase {
			applyErr = &WriteError{
				Status:   http.StatusConflict,
				Message:  fmt.Sprintf("hooks/%s changed since you opened it. Reload and try again.", slug.String()),
				Conflict: true,
			}
			return applyErr
		}
		nowFields := store.HookFieldsOf(nowLoaded.Manifest)
		nowFields.Enabled = wantEnabled
		nowManifest, nmErr := store.HookManifestText(nowFields)
		if nmErr != nil {
			applyErr = &WriteError{Status: http.StatusBadRequest, Message: nmErr.Error(), Wrapped: nmErr}
			return applyErr
		}
		if secErr := NoSecret("hook.toml", nowManifest); secErr != nil {
			applyErr = &WriteError{Status: http.StatusConflict, Message: secErr.Error(), Secret: true, Wrapped: secErr}
			return applyErr
		}
		return store.WriteFile(repoRoot, manifestRel, []byte(nowManifest))
	})
	if applyErr != nil {
		return HookWriteResult{}, applyErr
	}
	if cErr != nil {
		return HookWriteResult{}, cErr
	}
	return HookWriteResult{
		Scope:        scope,
		Slug:         slug,
		Fields:       fields,
		ManifestText: manifestText,
		SHA:          outcome.SHA,
	}, nil
}

// DeleteHook deletes a global hook folder using store.RemoveTree (os.Root,
// symlink-refused). Non-global scopes are strictly refused to prevent scope confusion.
func DeleteHook(s *State, actor Actor, req DeleteHookRequest) (store.ChangeOutcome, error) {
	scope := strings.TrimSpace(req.Scope)
	if scope != "global" {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Only global hooks can be deleted here.",
		}
	}
	if s == nil || s.Sources.Knowledge == "" {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Knowledge repository is not configured.",
		}
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(req.Name))
	if err != nil {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Hook not found.",
		}
	}
	folderRel := store.HookFolderRel(slug)
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{folderRel},
		Message: "Delete hook " + slug.String() + " in Mixtape",
	}}, func() error {
		return store.RemoveTree(s.Sources.Knowledge, folderRel)
	})
	if cErr != nil {
		var libErr *store.LibraryError
		if errors.As(cErr, &libErr) && libErr.Kind == store.LibraryErrMissing {
			return store.ChangeOutcome{}, &WriteError{Status: http.StatusNotFound, Message: "Hook not found.", Wrapped: cErr}
		}
		return store.ChangeOutcome{}, cErr
	}
	return outcome, nil
}
