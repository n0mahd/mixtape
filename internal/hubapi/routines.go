package hubapi

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	// maxRoutineSyncBodyBytes caps POST /api/routines/sync request bodies at 4 MiB.
	maxRoutineSyncBodyBytes int64 = 4 << 20
	// RoutineSettingsFile is the Knowledge-relative path for Hub-managed routine sync settings.
	RoutineSettingsFile = "mixtape/routines.toml"
	// RoutineSettingsSchema is the supported mixtape/routines.toml schema version.
	RoutineSettingsSchema         = 1
	maxRoutineSettingsBytes int64 = 64 * 1024
)

// RoutineSettings models Hub-managed <knowledge>/mixtape/routines.toml.
type RoutineSettings struct {
	Schema   int  `json:"schema"`
	T3Backup bool `json:"t3_backup"`
}

// DefaultRoutineSettings returns the fail-closed default routine settings (t3_backup = false).
func DefaultRoutineSettings() RoutineSettings {
	return RoutineSettings{
		Schema:   RoutineSettingsSchema,
		T3Backup: false,
	}
}

// ParseRoutineSettingsTOML parses <knowledge>/mixtape/routines.toml strictly.
func ParseRoutineSettingsTOML(raw string) (RoutineSettings, error) {
	if int64(len(raw)) > maxRoutineSettingsBytes {
		return RoutineSettings{}, fmt.Errorf("%s exceeds %d byte limit", RoutineSettingsFile, maxRoutineSettingsBytes)
	}
	if !utf8.ValidString(raw) {
		return RoutineSettings{}, fmt.Errorf("%s must be valid UTF-8", RoutineSettingsFile)
	}
	if strings.ContainsRune(raw, 0) {
		return RoutineSettings{}, fmt.Errorf("%s contains a NUL byte", RoutineSettingsFile)
	}
	if line, hasSecret := secret.FirstLine(raw); hasSecret {
		return RoutineSettings{}, fmt.Errorf("%s line %d looks like a secret", RoutineSettingsFile, line)
	}

	cfg := DefaultRoutineSettings()
	seen := make(map[string]struct{})
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for idx, rawLine := range lines {
		lineNum := idx + 1
		line := rawLine
		if hash := strings.IndexByte(line, '#'); hash >= 0 {
			line = line[:hash]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			return RoutineSettings{}, fmt.Errorf("%s line %d: unexpected table header", RoutineSettingsFile, lineNum)
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return RoutineSettings{}, fmt.Errorf("%s line %d: expected key = value", RoutineSettingsFile, lineNum)
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if _, dup := seen[key]; dup {
			return RoutineSettings{}, fmt.Errorf("%s line %d: duplicate key %q", RoutineSettingsFile, lineNum, key)
		}
		seen[key] = struct{}{}
		switch key {
		case "schema":
			if val != "1" {
				return RoutineSettings{}, fmt.Errorf("%s line %d: unsupported schema %q (expected 1)", RoutineSettingsFile, lineNum, val)
			}
			cfg.Schema = RoutineSettingsSchema
		case "t3_backup":
			switch val {
			case "true":
				cfg.T3Backup = true
			case "false":
				cfg.T3Backup = false
			default:
				return RoutineSettings{}, fmt.Errorf("%s line %d: t3_backup must be true or false", RoutineSettingsFile, lineNum)
			}
		default:
			return RoutineSettings{}, fmt.Errorf("%s line %d: unknown key %q", RoutineSettingsFile, lineNum, key)
		}
	}
	return cfg, nil
}

// FormatRoutineSettingsTOML formats canonical <knowledge>/mixtape/routines.toml.
func FormatRoutineSettingsTOML(cfg RoutineSettings) string {
	return fmt.Sprintf("schema = %d\nt3_backup = %t\n", RoutineSettingsSchema, cfg.T3Backup)
}

// ReadRoutineSettings reads <knowledge>/mixtape/routines.toml with symlink refusal,
// falling back to DefaultRoutineSettings() when missing or unreadable.
func ReadRoutineSettings(knowledge string) RoutineSettings {
	if strings.TrimSpace(knowledge) == "" {
		return DefaultRoutineSettings()
	}
	kRoot, err := safefs.OpenRootNoSymlinkAncestors(knowledge)
	if err != nil {
		return DefaultRoutineSettings()
	}
	defer func() { ignoreErr(kRoot.Close()) }()

	data, rErr := kRoot.ReadFileCapped(RoutineSettingsFile, maxRoutineSettingsBytes)
	if rErr != nil {
		return DefaultRoutineSettings()
	}
	cfg, pErr := ParseRoutineSettingsTOML(string(data))
	if pErr != nil {
		return DefaultRoutineSettings()
	}
	return cfg
}

// SaveRoutineSettings atomically writes and commits <knowledge>/mixtape/routines.toml.
func SaveRoutineSettings(s *State, actor Actor, next RoutineSettings) (store.ChangeOutcome, error) {
	next.Schema = RoutineSettingsSchema
	formatted := FormatRoutineSettingsTOML(next)
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{RoutineSettingsFile},
		Message: fmt.Sprintf("Set routines t3_backup=%t", next.T3Backup),
	}}
	return CommitAs(s, actor, repos, func() error {
		kRoot, openErr := safefs.OpenRootNoSymlinkAncestors(s.Sources.Knowledge)
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(kRoot.Close()) }()
		if mkErr := ensureSubdirsNoSymlink(kRoot, path.Dir(RoutineSettingsFile)); mkErr != nil {
			return mkErr
		}
		if info, lErr := kRoot.Lstat(RoutineSettingsFile); lErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", safefs.ErrSymlink, RoutineSettingsFile)
			}
		} else if !errors.Is(lErr, os.ErrNotExist) {
			return lErr
		}
		return safefs.WriteAtomic(kRoot.Raw(), RoutineSettingsFile, []byte(formatted), 0o644)
	})
}

// RoutineSyncRequest is the JSON payload accepted by `POST /api/routines/sync`.
type RoutineSyncRequest struct {
	Snapshot coreroutines.RemoteSnapshot `json:"snapshot"`
}

// RoutineSyncResponse is the JSON payload returned by `POST /api/routines/sync`.
type RoutineSyncResponse struct {
	OK            bool                    `json:"ok"`
	SourceKey     string                  `json:"source_key"`
	Source        string                  `json:"source"`
	Machine       string                  `json:"machine"`
	Committed     bool                    `json:"committed"`
	CommitSHA     string                  `json:"commit_sha,omitempty"`
	Written       int                     `json:"written"`
	Skipped       int                     `json:"skipped"`
	Conflicted    int                     `json:"conflicted"`
	Removed       int                     `json:"removed"`
	SecretBlocked int                     `json:"secret_blocked"`
	LocalDrift    int                     `json:"local_drift"`
	Warnings      []string                `json:"warnings,omitempty"`
	Conflicts     []coreroutines.Conflict `json:"conflicts,omitempty"`
}

// RoutineSettingsPatch is the JSON payload accepted by `PATCH /api/admin/routines/settings`.
type RoutineSettingsPatch struct {
	T3Backup *bool `json:"t3_backup"`
}

// RoutineSourceKey derives the canonical state-file slug (<source>-<machine-slug>)
// for a synced routine source on a paired machine.
func RoutineSourceKey(source coreroutines.SourceKind, machine string) kernel.Slug {
	src := source.ID()
	if src == "" {
		src = "routines"
	}
	var b strings.Builder
	lastHyphen := true
	for _, r := range strings.ToLower(strings.TrimSpace(machine)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastHyphen = false
		} else if !lastHyphen {
			b.WriteByte('-')
			lastHyphen = true
		}
	}
	mSlug := strings.Trim(b.String(), "-")
	if mSlug == "" {
		if s, err := kernel.NewSlug(src); err == nil {
			return s
		}
		return kernel.Slug("routines")
	}
	maxMachine := kernel.MaxSlugLen - len(src) - 1
	if len(mSlug) > maxMachine {
		mSlug = strings.TrimRight(mSlug[:maxMachine], "-")
	}
	if mSlug == "" {
		if s, err := kernel.NewSlug(src); err == nil {
			return s
		}
		return kernel.Slug("routines")
	}
	candidate := src + "-" + mSlug
	if s, err := kernel.NewSlug(candidate); err == nil {
		return s
	}
	return kernel.Slug(src)
}

// LockRoutineSource acquires a per-source mutex on State so concurrent sync and
// delete operations targeting the same source serialize cleanly across git and
// <stateDir>/routines/<source-key>.json.
func (s *State) LockRoutineSource(sourceKey kernel.Slug) func() {
	return s.lockRoutineSource(sourceKey)
}

func (s *State) lockRoutineSource(sourceKey kernel.Slug) func() {
	s.routineLocksMu.Lock()
	if s.routineLocks == nil {
		s.routineLocks = make(map[kernel.Slug]*agentSlugLock)
	}
	entry, ok := s.routineLocks[sourceKey]
	if !ok {
		entry = &agentSlugLock{}
		s.routineLocks[sourceKey] = entry
	}
	entry.refs++
	s.routineLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.routineLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.routineLocks, sourceKey)
		}
		s.routineLocksMu.Unlock()
	}
}

// ---------------------------------------------------------------- Paired Machine Routine Sync API

// HandleAPIRoutinesSync handles `POST /api/routines/sync` from paired machines.
// Enforces paired client authentication, a 4 MiB body limit, strict machine
// identity binding (snapshot.Machine == client.Machine), per-source locking,
// backup-only three-way reconciliation with independent Hub-side secret refusal
// (SkipSecretRefused), atomic git commits with Mixtape-Change: routine-sync
// trailers, strictly non-executable (0644) gate.sh backups, out-of-git state
// updates under <stateDir>/routines/<source-key>.json, and UI/sync notifications.
func (s *State) HandleAPIRoutinesSync(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.RoutineStates == nil {
		writeJSONError(w, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "Unknown client token.")
		return
	}

	var req RoutineSyncRequest
	if err := decodeBoundedJSON(r, maxRoutineSyncBodyBytes, &req); err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Routine sync snapshot exceeds 4 MiB limit.")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "Invalid routine sync request JSON.")
		return
	}

	snap := req.Snapshot
	if !snap.Source.Valid() {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Invalid routine source %q.", snap.Source))
		return
	}
	reqMachine := strings.TrimSpace(snap.Machine)
	if reqMachine == "" || !strings.EqualFold(reqMachine, client.Machine) {
		writeJSONError(w, http.StatusForbidden, "Snapshot machine does not match the authenticated paired machine.")
		return
	}
	snap.Machine = client.Machine
	for i := range snap.Routines {
		rtMachine := strings.TrimSpace(snap.Routines[i].Config.Machine)
		if rtMachine != "" && !strings.EqualFold(rtMachine, client.Machine) {
			writeJSONError(w, http.StatusForbidden, "Routine machine does not match the authenticated paired machine.")
			return
		}
		snap.Routines[i].Config.Machine = client.Machine
	}

	now := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64
	if snap.FetchedAt <= 0 {
		snap.FetchedAt = now
	}

	_, recErr := s.Writer.Clients.Record(client.ID, nil, ClientBuildOf(r.Header))
	ignoreErr(recErr)

	sourceKey := RoutineSourceKey(snap.Source, client.Machine)
	unlock := s.lockRoutineSource(sourceKey)
	defer unlock()

	base, hasBase, loadErr := s.RoutineStates.Load(sourceKey)
	if loadErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to load routine sync state.")
		return
	}
	if !hasBase {
		base = coreroutines.SyncState{
			SourceKey: sourceKey,
			Source:    snap.Source,
			Machine:   client.Machine,
			Routines:  make(map[kernel.Slug]coreroutines.RoutineSyncEntry),
		}
	}

	localRoutines := loadLocalRoutinesForReconcile(s.Sources.Knowledge, snap.Source, client.Machine, base, snap)

	// Backup-only reconciliation with independent Hub-side SkipSecretRefused enforcement.
	plan := coreroutines.Reconcile(base, localRoutines, snap)

	var (
		writes        []coreroutines.ReconcileAction
		skippedCount  int
		conflictCount int
		removedCount  int
		conflicts     []coreroutines.Conflict
	)
	for _, act := range plan.Actions {
		switch act.Kind {
		case coreroutines.ActionWriteLocal:
			writes = append(writes, act)
		case coreroutines.ActionRecordConflict:
			conflictCount++
			if act.Conflict != nil {
				conflicts = append(conflicts, *act.Conflict)
			}
		case coreroutines.ActionMarkRemoteRemoved:
			removedCount++
		case coreroutines.ActionSkipNoop:
			skippedCount++
		}
	}

	var outcome store.ChangeOutcome
	if len(writes) > 0 {
		relRepoPaths := make([]string, 0, len(writes)*3)
		for _, act := range writes {
			rtRelDir := path.Join(coreroutines.RoutinesDir, string(act.Slug))
			relRepoPaths = append(relRepoPaths,
				path.Join(rtRelDir, coreroutines.ConfigFile),
				path.Join(rtRelDir, coreroutines.PromptFile),
			)
			if act.HasGateScript || act.RemoveGateScript {
				relRepoPaths = append(relRepoPaths, path.Join(rtRelDir, coreroutines.GateScriptFile))
			}
		}
		commitMsg := git.WithRoutineSyncTrailer(
			fmt.Sprintf("Sync %s routines from %s (%d updated)", snap.Source.ID(), client.Machine, len(writes)),
			snap.Source.ID(),
			client.Machine,
		)
		repos := []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   relRepoPaths,
			Message: commitMsg,
		}}

		var changeErr error
		outcome, changeErr = store.RunChangeWith(&s.Writer.GitLock, false, repos, func() error {
			kRoot, rootErr := safefs.OpenRootNoSymlinkAncestors(s.Sources.Knowledge)
			if rootErr != nil {
				return rootErr
			}
			defer func() { ignoreErr(kRoot.Close()) }()

			for _, act := range writes {
				rtRelDir := path.Join(coreroutines.RoutinesDir, string(act.Slug))
				if mkErr := ensureSubdirsNoSymlink(kRoot, rtRelDir); mkErr != nil {
					return mkErr
				}
				cfgRel := path.Join(rtRelDir, coreroutines.ConfigFile)
				if wErr := safefs.WriteAtomic(kRoot.Raw(), cfgRel, []byte(act.ConfigTOML), 0o644); wErr != nil {
					return wErr
				}
				promptRel := path.Join(rtRelDir, coreroutines.PromptFile)
				if wErr := safefs.WriteAtomic(kRoot.Raw(), promptRel, []byte(act.Prompt), 0o644); wErr != nil {
					return wErr
				}
				gateRel := path.Join(rtRelDir, coreroutines.GateScriptFile)
				switch {
				case act.HasGateScript:
					if gInfo, gErr := kRoot.Lstat(gateRel); gErr == nil {
						if gInfo.Mode()&os.ModeSymlink != 0 {
							return fmt.Errorf("%w: %s", safefs.ErrSymlink, gateRel)
						}
					} else if !errors.Is(gErr, os.ErrNotExist) {
						return gErr
					}
					// Strictly non-executable 0644 backup for gate.sh.
					if wErr := safefs.WriteAtomic(kRoot.Raw(), gateRel, []byte(act.GateScript), 0o644); wErr != nil {
						return wErr
					}
				case act.RemoveGateScript:
					if gInfo, gErr := kRoot.Lstat(gateRel); gErr == nil {
						if gInfo.Mode()&os.ModeSymlink != 0 {
							return fmt.Errorf("%w: %s", safefs.ErrSymlink, gateRel)
						}
						if rmErr := kRoot.Remove(gateRel); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
							return rmErr
						}
					} else if !errors.Is(gErr, os.ErrNotExist) {
						return gErr
					}
				}
			}
			return nil
		}, s.Writer.Repo)
		if changeErr != nil {
			base.LastError = "Failed to commit synced routine backups."
			ignoreErr(s.RoutineStates.Save(base))
			writeJSONError(w, http.StatusConflict, "Failed to commit synced routine backups.")
			return
		}
	}

	nextState := buildNextRoutineSyncState(base, sourceKey, snap, plan, now)
	if saveErr := s.RoutineStates.Save(nextState); saveErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to save routine sync state.")
		return
	}

	if outcome.Committed {
		s.Invalidate()
		if s.Writer.Delegation != nil && s.Writer.Delegation.IsActive(nowUnix()) {
			NudgeSync(s)
		}
	} else {
		s.UIEvents.Bump()
	}

	writeJSON(w, http.StatusOK, RoutineSyncResponse{
		OK:            true,
		SourceKey:     string(sourceKey),
		Source:        snap.Source.ID(),
		Machine:       client.Machine,
		Committed:     outcome.Committed,
		CommitSHA:     outcome.SHA,
		Written:       len(writes),
		Skipped:       skippedCount,
		Conflicted:    conflictCount,
		Removed:       removedCount,
		SecretBlocked: len(plan.SecretBlocks),
		LocalDrift:    len(plan.LocalDrift),
		Warnings:      plan.Warnings,
		Conflicts:     conflicts,
	})
}

func loadLocalRoutinesForReconcile(
	knowledge string,
	source coreroutines.SourceKind,
	machine string,
	base coreroutines.SyncState,
	snap coreroutines.RemoteSnapshot,
) map[kernel.Slug]coreroutines.LocalRoutineState {
	relevant := make(map[kernel.Slug]struct{}, len(base.Routines)+len(snap.Routines))
	for slug := range base.Routines {
		relevant[slug] = struct{}{}
	}
	for _, rt := range snap.Routines {
		if valid, err := kernel.NewSlug(string(rt.Slug)); err == nil {
			relevant[valid] = struct{}{}
		}
	}

	views, _ := store.LoadRoutines(knowledge)
	out := make(map[kernel.Slug]coreroutines.LocalRoutineState, len(views))
	for i := range views {
		v := &views[i]
		_, isRelevant := relevant[v.Config.Slug]
		sameOwner := v.Config.Source == source && strings.EqualFold(strings.TrimSpace(v.Config.Machine), machine)
		if !isRelevant && !sameOwner {
			continue
		}
		rawCfg, ok := readRawRoutineConfig(knowledge, v.Config.Slug)
		if !ok {
			if formatted, err := coreroutines.FormatRoutineConfig(v.Config); err == nil {
				rawCfg = formatted
			}
		}
		promptText := ""
		if v.Prompt != nil {
			promptText = string(v.Prompt.Body.Raw())
		}
		gateText := ""
		hasGate := false
		if v.GateScript != nil {
			gateText = string(v.GateScript.Body.Raw())
			hasGate = true
		}
		out[v.Config.Slug] = coreroutines.LocalRoutineState{
			Slug:          v.Config.Slug,
			ConfigTOML:    rawCfg,
			Prompt:        promptText,
			GateScript:    gateText,
			HasGateScript: hasGate,
		}
	}

	// Guard against silently clobbering an existing on-disk routine folder that
	// failed store.LoadRoutines (e.g. hand-edited or malformed routine.toml).
	rtParent := filepath.Join(knowledge, coreroutines.RoutinesDir)
	if rtRoot, err := safefs.OpenRootNoSymlinkAncestors(rtParent); err == nil {
		defer func() { ignoreErr(rtRoot.Close()) }()
		for slug := range relevant {
			if _, already := out[slug]; already {
				continue
			}
			if info, statErr := rtRoot.Lstat(string(slug)); statErr == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
				out[slug] = coreroutines.LocalRoutineState{
					Slug:       slug,
					ConfigTOML: "# unreadable-existing-routine-folder:" + string(slug),
				}
			}
		}
	}
	return out
}

func readRawRoutineConfig(knowledge string, slug kernel.Slug) (string, bool) {
	rtDir := filepath.Join(knowledge, coreroutines.RoutinesDir, string(slug))
	root, err := safefs.OpenRootNoSymlinkAncestors(rtDir)
	if err != nil {
		return "", false
	}
	defer func() { ignoreErr(root.Close()) }()
	raw, rErr := root.ReadFileCapped(coreroutines.ConfigFile, int64(coreroutines.MaxConfigBytes))
	if rErr != nil {
		return "", false
	}
	return string(raw), true
}

func buildNextRoutineSyncState(
	base coreroutines.SyncState,
	sourceKey kernel.Slug,
	snap coreroutines.RemoteSnapshot,
	plan coreroutines.ReconcilePlan,
	now int64,
) coreroutines.SyncState {
	nextRoutines := make(map[kernel.Slug]coreroutines.RoutineSyncEntry, len(base.Routines)+len(plan.Actions))
	for k, v := range base.Routines {
		nextRoutines[k] = v
	}

	var conflicts []coreroutines.Conflict
	for _, act := range plan.Actions {
		switch act.Kind {
		case coreroutines.ActionWriteLocal:
			nextRoutines[act.Slug] = coreroutines.RoutineSyncEntry{
				Slug:             act.Slug,
				ExternalID:       act.ExternalID,
				BaseConfigSHA256: act.ConfigSHA256,
				BasePromptSHA256: act.PromptSHA256,
				BaseGateSHA256:   act.GateSHA256,
				BaseCombinedSHA:  act.CombinedSHA256,
				RemoteRev:        act.RemoteRev,
				LastSyncedAt:     now,
				RemoteRemoved:    false,
			}
		case coreroutines.ActionMarkRemoteRemoved:
			entry := nextRoutines[act.Slug]
			entry.Slug = act.Slug
			if act.ExternalID != "" {
				entry.ExternalID = act.ExternalID
			}
			entry.RemoteRemoved = true
			entry.LastSyncedAt = now
			nextRoutines[act.Slug] = entry
		case coreroutines.ActionRecordConflict:
			if act.Conflict != nil {
				conflicts = append(conflicts, *act.Conflict)
			}
		case coreroutines.ActionSkipNoop:
			if act.SkipReason == coreroutines.SkipUnchanged && act.Slug != "" && act.CombinedSHA256 != "" {
				entry := nextRoutines[act.Slug]
				entry.Slug = act.Slug
				if act.ExternalID != "" {
					entry.ExternalID = act.ExternalID
				}
				if entry.BaseCombinedSHA == "" {
					entry.BaseConfigSHA256 = act.ConfigSHA256
					entry.BasePromptSHA256 = act.PromptSHA256
					entry.BaseGateSHA256 = act.GateSHA256
					entry.BaseCombinedSHA = act.CombinedSHA256
				}
				if act.RemoteRev != "" {
					entry.RemoteRev = act.RemoteRev
				}
				entry.LastSyncedAt = now
				nextRoutines[act.Slug] = entry
			}
		}
	}

	slices.SortFunc(conflicts, func(a, b coreroutines.Conflict) int {
		return cmp.Compare(string(a.Slug), string(b.Slug))
	})

	return coreroutines.SyncState{
		SourceKey:  sourceKey,
		Source:     snap.Source,
		Machine:    snap.Machine,
		LastSyncAt: now,
		LastError:  "",
		Routines:   nextRoutines,
		Conflicts:  conflicts,
	}
}

// ---------------------------------------------------------------- Admin JSON APIs (`/api/admin/routines*`)

// HandleAdminRoutinesList serves `GET /api/admin/routines`.
func (s *State) HandleAdminRoutinesList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	args := map[string]any{}
	if sc := strings.TrimSpace(r.URL.Query().Get("scope")); sc != "" {
		args["scope"] = sc
	}
	if src := strings.TrimSpace(r.URL.Query().Get("source")); src != "" {
		args["source"] = src
	}
	writeToolOutcomeAsAdmin(w, s.toolListRoutines(args))
}

// HandleAdminRoutineGet serves `GET /api/admin/routines/{slug}`.
func (s *State) HandleAdminRoutineGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	args := map[string]any{
		"slug": r.PathValue("slug"),
	}
	if ag := strings.TrimSpace(r.URL.Query().Get("agent")); ag != "" {
		args["agent"] = ag
	}
	writeToolOutcomeAsAdmin(w, s.toolReadRoutine(args))
}

// HandleAdminRoutineDelete serves `DELETE /api/admin/routines/{slug}`, removing
// the backed-up routine folder under a clean git commit while preserving git history.
func (s *State) HandleAdminRoutineDelete(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid routine slug.")
		return
	}

	// Best-effort source lock lookup before removing so concurrent sync serializes cleanly.
	var (
		lockedKey kernel.Slug
		unlock    func()
	)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if rawCfg, okCfg := readRawRoutineConfig(s.Sources.Knowledge, slug); okCfg {
		if cfg, pErr := coreroutines.ParseRoutineConfig(slug, rawCfg); pErr == nil && cfg.Source.Valid() {
			lockedKey = RoutineSourceKey(cfg.Source, cfg.Machine)
			unlock = s.lockRoutineSource(lockedKey)
		}
	}

	rtRelDir := path.Join(coreroutines.RoutinesDir, string(slug))
	rtParent := filepath.Join(s.Sources.Knowledge, coreroutines.RoutinesDir)
	checkRoot, openCheckErr := safefs.OpenRootNoSymlinkAncestors(rtParent)
	if openCheckErr != nil {
		if errors.Is(openCheckErr, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Routine %q was not found.", slug))
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "Couldn't inspect routines directory.")
		return
	}
	_, statErr := checkRoot.Lstat(string(slug))
	ignoreErr(checkRoot.Close())
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Routine %q was not found.", slug))
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "Couldn't inspect routine.")
		return
	}

	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{rtRelDir},
		Message: fmt.Sprintf("Remove %s routine backup", slug),
	}}
	outcome, changeErr := CommitAs(s, CLIActor(auth), repos, func() error {
		rtRoot, openErr := safefs.OpenRootNoSymlinkAncestors(filepath.Join(s.Sources.Knowledge, coreroutines.RoutinesDir))
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(rtRoot.Close()) }()

		linfo, lErr := rtRoot.Lstat(string(slug))
		if lErr != nil {
			return lErr
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", safefs.ErrSymlink, rtRelDir)
		}
		return rtRoot.RemoveAll(string(slug))
	})
	if changeErr != nil {
		WriteChangeError(w, r, changeErr)
		return
	}

	if lockedKey != "" {
		s.pruneRoutineFromStates(slug, lockedKey)
	}
	if unlock != nil {
		unlock()
		unlock = nil
	}
	s.pruneRoutineFromStates(slug, "")
	s.writeSavedResponse(r.Context(), w, outcome, []string{rtRelDir})
}

// PruneRoutineFromStates removes slug from persisted RoutineStates entries
// without ever nesting two routineLocks mutexes. When lockedKey != "", only
// lockedKey's already-locked state is pruned; callers must release lockedKey
// before calling PruneRoutineFromStates(slug, "") to prune any remaining source
// states sequentially one lock at a time.
func (s *State) PruneRoutineFromStates(slug, lockedKey kernel.Slug) {
	s.pruneRoutineFromStates(slug, lockedKey)
}

func (s *State) pruneRoutineFromStates(slug, lockedKey kernel.Slug) {
	if s == nil || s.RoutineStates == nil {
		return
	}
	if lockedKey != "" {
		fresh, ok, loadErr := s.RoutineStates.Load(lockedKey)
		if loadErr != nil || !ok {
			return
		}
		if pruneSlugFromSyncState(&fresh, slug) {
			ignoreErr(s.RoutineStates.Save(fresh))
		}
		return
	}
	states, err := s.RoutineStates.List()
	if err != nil {
		return
	}
	for _, st := range states {
		if !routineStateContainsSlug(st, slug) {
			continue
		}
		func(sourceKey kernel.Slug) {
			unlock := s.lockRoutineSource(sourceKey)
			defer unlock()
			fresh, ok, loadErr := s.RoutineStates.Load(sourceKey)
			if loadErr != nil || !ok {
				return
			}
			if pruneSlugFromSyncState(&fresh, slug) {
				ignoreErr(s.RoutineStates.Save(fresh))
			}
		}(st.SourceKey)
	}
}

func routineStateContainsSlug(st coreroutines.SyncState, slug kernel.Slug) bool {
	if _, exists := st.Routines[slug]; exists {
		return true
	}
	for _, cf := range st.Conflicts {
		if cf.Slug == slug {
			return true
		}
	}
	return false
}

func pruneSlugFromSyncState(st *coreroutines.SyncState, slug kernel.Slug) bool {
	changed := false
	if _, exists := st.Routines[slug]; exists {
		delete(st.Routines, slug)
		changed = true
	}
	if len(st.Conflicts) > 0 {
		filtered := st.Conflicts[:0]
		for _, cf := range st.Conflicts {
			if cf.Slug == slug {
				changed = true
				continue
			}
			filtered = append(filtered, cf)
		}
		st.Conflicts = filtered
	}
	return changed
}

// HandleAdminRoutinesSettingsGet serves `GET /api/admin/routines/settings`.
func (s *State) HandleAdminRoutinesSettingsGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, ReadRoutineSettings(s.Sources.Knowledge))
}

// HandleAdminRoutinesSettingsPatch serves `PATCH /api/admin/routines/settings`.
func (s *State) HandleAdminRoutinesSettingsPatch(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var patch RoutineSettingsPatch
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &patch); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid routines settings patch.")
		return
	}
	if patch.T3Backup == nil {
		writeJSONError(w, http.StatusBadRequest, "Provide boolean `t3_backup` in the patch payload.")
		return
	}
	next := ReadRoutineSettings(s.Sources.Knowledge)
	next.Schema = RoutineSettingsSchema
	next.T3Backup = *patch.T3Backup
	outcome, cerr := SaveRoutineSettings(s, CLIActor(auth), next)
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{RoutineSettingsFile})
}
