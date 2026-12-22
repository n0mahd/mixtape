package agents

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// ActionKind classifies one planned reconciliation action for a workspace file.
type ActionKind string

const (
	// ActionWriteLocal writes validated, secret-free remote content into the local Knowledge workspace.
	ActionWriteLocal ActionKind = "write-local"
	// ActionPushRemote pushes validated, secret-free local Knowledge content to the remote provider.
	ActionPushRemote ActionKind = "push-remote"
	// ActionRecordConflict records a three-way divergence without silently overwriting either side.
	ActionRecordConflict ActionKind = "record-conflict"
	// ActionMarkRemoteRemoved records that a previously synced file disappeared from a complete remote
	// inventory, keeping the local git backup intact (Mixtape Invariant #1).
	ActionMarkRemoteRemoved ActionKind = "mark-remote-removed"
	// ActionSkipNoop leaves both sides unchanged (identical content, backup-mode local drift,
	// incomplete remote inventory, or refused secret/invalid payload).
	ActionSkipNoop ActionKind = "skip-noop"
)

// SkipReason explains why an ActionSkipNoop was emitted.
type SkipReason string

const (
	// SkipUnchanged indicates both sides already agree or the file is already marked removed.
	SkipUnchanged SkipReason = "unchanged"
	// SkipLocalDrift indicates local was hand-edited while remote is unchanged in backup mode.
	SkipLocalDrift SkipReason = "local-drift"
	// SkipSecretRefused indicates secret.FirstLine refused a file before write or push.
	SkipSecretRefused SkipReason = "secret-refused"
	// SkipInvalidFile indicates a file failed path, size, UTF-8, or NUL validation.
	SkipInvalidFile SkipReason = "invalid-file"
	// SkipIncompleteInventory indicates a missing remote file was ignored because the remote snapshot was partial.
	SkipIncompleteInventory SkipReason = "incomplete-inventory"
	// SkipPathCollision indicates a local path was kept untouched because it collides with a remote path
	// on case-folding or file-vs-directory boundaries.
	SkipPathCollision SkipReason = "path-collision"
	// SkipInvalidMode indicates Reconcile was called with an unknown SyncMode.
	SkipInvalidMode SkipReason = "invalid-mode"
)

// ReconcileAction is one deterministic, pure action planned for a single relative path.
type ReconcileAction struct {
	Kind       ActionKind        `json:"kind"`
	RelPath    string            `json:"rel_path"`
	FileKind   WorkspaceFileKind `json:"file_kind,omitempty"`
	Content    string            `json:"content,omitempty"`
	SHA256     string            `json:"sha256,omitempty"`
	RemoteRev  string            `json:"remote_rev,omitempty"`
	Flags      []scan.Flag       `json:"flags,omitempty"`
	Conflict   *Conflict         `json:"conflict,omitempty"`
	SkipReason SkipReason        `json:"skip_reason,omitempty"`
	Warning    string            `json:"warning,omitempty"`
}

// ReconcilePlan is the complete deterministic output of Reconcile.
type ReconcilePlan struct {
	Mode         SyncMode          `json:"mode"`
	Actions      []ReconcileAction `json:"actions"`
	Warnings     []string          `json:"warnings,omitempty"`
	LocalDrift   []string          `json:"local_drift,omitempty"`
	SecretBlocks []string          `json:"secret_blocks,omitempty"`
	RefusedFiles []string          `json:"refused_files,omitempty"`
}

// HasConflicts reports whether the plan contains at least one ActionRecordConflict.
func (p ReconcilePlan) HasConflicts() bool {
	for _, a := range p.Actions {
		if a.Kind == ActionRecordConflict {
			return true
		}
	}
	return false
}

// HasSecretBlocks reports whether any file was refused by the secret detector.
func (p ReconcilePlan) HasSecretBlocks() bool {
	return len(p.SecretBlocks) > 0
}

// HasWrites reports whether the plan writes any local file or pushes any remote file.
func (p ReconcilePlan) HasWrites() bool {
	for _, a := range p.Actions {
		if a.Kind == ActionWriteLocal || a.Kind == ActionPushRemote {
			return true
		}
	}
	return false
}

// Reconcile computes a deterministic, pure three-way reconciliation plan between
// the last synchronized baseline (base), current local Knowledge workspace files (local),
// and a fetched RemoteSnapshot (remote) under mode.
//
// Invariants enforced:
//   - Zero silent overwrites: concurrent local + remote edits always produce ActionRecordConflict;
//     in SyncModeBackup, local hand-edits when remote is unchanged stay untouched and emit LocalDrift.
//   - Deletion safety: local backup files are never deleted; ActionMarkRemoteRemoved is only emitted
//     when remote.CompleteInventory is true (and never when local also has unpushed edits).
//   - Mandatory secret refusal & content scanning: every ActionWriteLocal and ActionPushRemote passes
//     secret.FirstLine (refusing into ActionSkipNoop/SkipSecretRefused on hit) and attaches scan.Scan flags.
func Reconcile(base SyncState, local map[string]LocalFileState, remote RemoteSnapshot, mode SyncMode) ReconcilePlan {
	plan := ReconcilePlan{Mode: mode}
	if !mode.Valid() {
		msg := fmt.Sprintf("refusing reconciliation: unknown sync mode %q", mode)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			SkipReason: SkipInvalidMode,
			Warning:    msg,
		})
		return plan
	}

	completeInventory := remote.CompleteInventory
	if len(remote.Files) > MaxFilesPerWorkspace {
		completeInventory = false
		plan.Warnings = append(plan.Warnings, fmt.Sprintf(
			"remote snapshot returned %d files (limit %d); treating inventory as incomplete",
			len(remote.Files), MaxFilesPerWorkspace,
		))
	}

	limit := min(len(remote.Files), MaxFilesPerWorkspace)
	remoteByPath := make(map[string]RemoteFile, limit)
	refusedRemote := make(map[string]struct{})
	for _, rf := range remote.Files[:limit] {
		if err := rf.Validate(); err != nil {
			delete(remoteByPath, rf.RelPath)
			if _, already := refusedRemote[rf.RelPath]; !already {
				refusedRemote[rf.RelPath] = struct{}{}
				msg := fmt.Sprintf("refused remote file %q: %s", rf.RelPath, err)
				plan.RefusedFiles = append(plan.RefusedFiles, rf.RelPath)
				plan.Warnings = append(plan.Warnings, msg)
				plan.Actions = append(plan.Actions, ReconcileAction{
					Kind:       ActionSkipNoop,
					RelPath:    rf.RelPath,
					SkipReason: SkipInvalidFile,
					Warning:    msg,
				})
			}
			continue
		}
		if _, already := refusedRemote[rf.RelPath]; already {
			continue
		}
		if _, dup := remoteByPath[rf.RelPath]; dup {
			delete(remoteByPath, rf.RelPath)
			refusedRemote[rf.RelPath] = struct{}{}
			msg := fmt.Sprintf("refused duplicate remote file %q", rf.RelPath)
			plan.RefusedFiles = append(plan.RefusedFiles, rf.RelPath)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				RelPath:    rf.RelPath,
				SkipReason: SkipInvalidFile,
				Warning:    msg,
			})
			continue
		}
		remoteByPath[rf.RelPath] = rf
	}

	// Detect case-folding and file-vs-directory collisions within remote.Files
	// and fail closed on every colliding path so neither entry writes.
	refuseRemoteInternalCollisions(&plan, remoteByPath, refusedRemote)

	// Detect case-folding and file-vs-directory collisions between local and remote
	// paths so macOS APFS (case-insensitive) never silently overwrites a local file.
	remoteCrossCollisions, localCrossCollisions := detectCrossSideCollisions(local, remoteByPath)

	pathSet := make(map[string]struct{}, len(base.Files)+len(local)+len(remoteByPath))
	for p := range base.Files {
		pathSet[p] = struct{}{}
	}
	for p := range local {
		pathSet[p] = struct{}{}
	}
	for p := range remoteByPath {
		pathSet[p] = struct{}{}
	}
	allPaths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		allPaths = append(allPaths, p)
	}
	slices.Sort(allPaths)

	for _, relPath := range allPaths {
		if _, refused := refusedRemote[relPath]; refused {
			continue
		}
		if err := ValidateRemoteRelPath(relPath); err != nil {
			// Skip workspace.toml or any invalid path safely without touching remote or local.
			if strings.EqualFold(relPath, WorkspaceConfigFile) {
				plan.Actions = append(plan.Actions, ReconcileAction{
					Kind:       ActionSkipNoop,
					RelPath:    relPath,
					SkipReason: SkipUnchanged,
				})
				continue
			}
			msg := fmt.Sprintf("refused invalid path %q: %s", relPath, err)
			plan.RefusedFiles = append(plan.RefusedFiles, relPath)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				RelPath:    relPath,
				SkipReason: SkipInvalidFile,
				Warning:    msg,
			})
			continue
		}

		b, hasBaseEntry := base.Files[relPath]
		hasBase := hasBaseEntry && b.BaseSHA256 != ""
		l, hasLocal := local[relPath]
		r, hasRemote := remoteByPath[relPath]

		var localHash, remoteHash string
		if hasLocal {
			localHash = l.EffectiveSHA256()
		}
		if hasRemote {
			remoteHash = r.EffectiveSHA256()
		}

		fileKind := resolveFileKind(relPath, r.Kind, l.Kind, b.Kind)

		if col, ok := remoteCrossCollisions[relPath]; ok {
			conflict := &Conflict{
				RelPath:      relPath,
				RemoteSHA256: remoteHash,
				RemoteRev:    r.RemoteRev,
				DetectedAt:   remote.FetchedAt,
				Reason:       col.reason,
			}
			if len(col.peers) == 1 {
				if peerLocal, okL := local[col.peers[0]]; okL {
					conflict.LocalSHA256 = peerLocal.EffectiveSHA256()
				}
			}
			if hasBase {
				conflict.BaseSHA256 = b.BaseSHA256
			}
			plan.Warnings = append(plan.Warnings, col.reason)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:     ActionRecordConflict,
				RelPath:  relPath,
				FileKind: fileKind,
				Conflict: conflict,
				Warning:  col.reason,
			})
			continue
		}
		if col, ok := localCrossCollisions[relPath]; ok {
			plan.Warnings = append(plan.Warnings, col.reason)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				RelPath:    relPath,
				FileKind:   fileKind,
				SHA256:     localHash,
				SkipReason: SkipPathCollision,
				Warning:    col.reason,
			})
			continue
		}

		switch {
		case hasLocal && hasRemote:
			reconcileBothPresent(&plan, relPath, fileKind, mode, hasBase, b, l, localHash, r, remoteHash, remote.FetchedAt)
		case !hasLocal && hasRemote:
			reconcileRemoteOnly(&plan, relPath, fileKind, mode, hasBase, b, r, remoteHash, remote.FetchedAt)
		case hasLocal && !hasRemote:
			reconcileLocalOnly(&plan, relPath, fileKind, mode, hasBase, b, l, localHash, completeInventory, remote.FetchedAt)
		default:
			// Present only in base (absent on both local and remote).
			reconcileBaseOnly(&plan, relPath, fileKind, b, completeInventory)
		}
	}

	return plan
}

type crossSideCollision struct {
	peers  []string
	reason string
}

func refuseRemoteInternalCollisions(
	plan *ReconcilePlan,
	remoteByPath map[string]RemoteFile,
	refusedRemote map[string]struct{},
) {
	if len(remoteByPath) < 2 {
		return
	}
	remotePaths := make([]string, 0, len(remoteByPath))
	for p := range remoteByPath {
		remotePaths = append(remotePaths, p)
	}
	slices.Sort(remotePaths)

	foldedFiles := make(map[string][]string, len(remotePaths))
	foldedDirs := make(map[string]map[string][]string)
	for _, p := range remotePaths {
		lower := strings.ToLower(p)
		foldedFiles[lower] = append(foldedFiles[lower], p)
		for i := range len(p) {
			if p[i] != '/' {
				continue
			}
			dir := p[:i]
			dirKey := strings.ToLower(dir)
			byCase := foldedDirs[dirKey]
			if byCase == nil {
				byCase = make(map[string][]string)
				foldedDirs[dirKey] = byCase
			}
			byCase[dir] = append(byCase[dir], p)
		}
	}

	reasons := make(map[string]string)
	mark := func(p, reason string) {
		if _, exists := reasons[p]; !exists {
			reasons[p] = reason
		}
	}

	for _, paths := range foldedFiles {
		if len(paths) > 1 {
			msg := fmt.Sprintf("refused colliding remote paths %s (differ only in case)", strings.Join(paths, ", "))
			for _, p := range paths {
				mark(p, msg)
			}
		}
	}
	dirKeys := make([]string, 0, len(foldedDirs))
	for k := range foldedDirs {
		dirKeys = append(dirKeys, k)
	}
	slices.Sort(dirKeys)
	for _, dirKey := range dirKeys {
		byCase := foldedDirs[dirKey]
		if len(byCase) > 1 {
			casings := make([]string, 0, len(byCase))
			for d := range byCase {
				casings = append(casings, d+"/")
			}
			slices.Sort(casings)
			msg := fmt.Sprintf("refused colliding remote directories %s (differ only in case)", strings.Join(casings, ", "))
			for _, paths := range byCase {
				for _, p := range paths {
					mark(p, msg)
				}
			}
		}
		if filePaths, ok := foldedFiles[dirKey]; ok {
			var all []string
			all = append(all, filePaths...)
			for _, paths := range byCase {
				all = append(all, paths...)
			}
			slices.Sort(all)
			all = slices.Compact(all)
			msg := fmt.Sprintf("refused file-vs-directory remote collision involving %s", strings.Join(all, ", "))
			for _, p := range all {
				mark(p, msg)
			}
		}
	}

	if len(reasons) == 0 {
		return
	}
	collided := make([]string, 0, len(reasons))
	for p := range reasons {
		collided = append(collided, p)
	}
	slices.Sort(collided)
	for _, p := range collided {
		delete(remoteByPath, p)
		refusedRemote[p] = struct{}{}
		msg := reasons[p]
		plan.RefusedFiles = append(plan.RefusedFiles, p)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    p,
			SkipReason: SkipInvalidFile,
			Warning:    msg,
		})
	}
}

func detectCrossSideCollisions(
	local map[string]LocalFileState,
	remoteByPath map[string]RemoteFile,
) (map[string]crossSideCollision, map[string]crossSideCollision) {
	if len(local) == 0 || len(remoteByPath) == 0 {
		return nil, nil
	}
	localPaths := make([]string, 0, len(local))
	for p := range local {
		if ValidateRemoteRelPath(p) != nil {
			continue
		}
		localPaths = append(localPaths, p)
	}
	if len(localPaths) == 0 {
		return nil, nil
	}
	slices.Sort(localPaths)

	localFoldedFiles := make(map[string][]string, len(localPaths))
	localFoldedDirs := make(map[string]map[string][]string)
	for _, p := range localPaths {
		lower := strings.ToLower(p)
		localFoldedFiles[lower] = append(localFoldedFiles[lower], p)
		for i := range len(p) {
			if p[i] != '/' {
				continue
			}
			dir := p[:i]
			dirKey := strings.ToLower(dir)
			byCase := localFoldedDirs[dirKey]
			if byCase == nil {
				byCase = make(map[string][]string)
				localFoldedDirs[dirKey] = byCase
			}
			byCase[dir] = append(byCase[dir], p)
		}
	}

	remotePaths := make([]string, 0, len(remoteByPath))
	for p := range remoteByPath {
		remotePaths = append(remotePaths, p)
	}
	slices.Sort(remotePaths)

	remoteCols := make(map[string]crossSideCollision)
	localPeers := make(map[string][]string)
	localReasons := make(map[string]string)

	for _, rPath := range remotePaths {
		lowerR := strings.ToLower(rPath)
		var peers []string
		var reason string

		if lFiles, ok := localFoldedFiles[lowerR]; ok {
			for _, lp := range lFiles {
				if lp != rPath {
					peers = append(peers, lp)
					if reason == "" {
						reason = fmt.Sprintf("remote path %q collides in case with local path %q", rPath, lp)
					}
				}
			}
		}
		if byCase, ok := localFoldedDirs[lowerR]; ok {
			for _, lps := range byCase {
				peers = append(peers, lps...)
			}
			if reason == "" {
				reason = fmt.Sprintf("remote file %q collides with local directory %q/", rPath, rPath)
			}
		}
		for i := range len(rPath) {
			if rPath[i] != '/' {
				continue
			}
			dir := rPath[:i]
			dirKey := strings.ToLower(dir)
			if lFiles, ok := localFoldedFiles[dirKey]; ok {
				peers = append(peers, lFiles...)
				if reason == "" {
					reason = fmt.Sprintf("remote directory %q/ for %q collides with local file %q", dir, rPath, lFiles[0])
				}
			}
			if byCase, ok := localFoldedDirs[dirKey]; ok {
				for lDir, lps := range byCase {
					if lDir != dir {
						peers = append(peers, lps...)
						if reason == "" {
							reason = fmt.Sprintf("remote directory %q/ for %q collides in case with local directory %q/", dir, rPath, lDir)
						}
					}
				}
			}
		}

		if len(peers) == 0 {
			continue
		}
		slices.Sort(peers)
		peers = slices.Compact(peers)
		remoteCols[rPath] = crossSideCollision{peers: peers, reason: reason}
		for _, lp := range peers {
			localPeers[lp] = append(localPeers[lp], rPath)
			if _, has := localReasons[lp]; !has {
				localReasons[lp] = fmt.Sprintf("local path %q kept untouched due to path collision with remote %q", lp, rPath)
			}
		}
	}

	if len(remoteCols) == 0 {
		return nil, nil
	}
	localCols := make(map[string]crossSideCollision, len(localPeers))
	for lp, rps := range localPeers {
		slices.Sort(rps)
		rps = slices.Compact(rps)
		localCols[lp] = crossSideCollision{peers: rps, reason: localReasons[lp]}
	}
	return remoteCols, localCols
}

func resolveFileKind(relPath string, candidates ...WorkspaceFileKind) WorkspaceFileKind {
	for _, k := range candidates {
		if k.Valid() {
			return k
		}
	}
	k, err := ClassifyWorkspacePath(relPath)
	if err == nil && k.Valid() {
		return k
	}
	return FileKindMeta
}

func reconcileBothPresent(
	plan *ReconcilePlan,
	relPath string,
	fileKind WorkspaceFileKind,
	mode SyncMode,
	hasBase bool,
	b FileSyncEntry,
	l LocalFileState,
	localHash string,
	r RemoteFile,
	remoteHash string,
	fetchedAt int64,
) {
	if localHash == remoteHash {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    relPath,
			FileKind:   fileKind,
			SHA256:     localHash,
			RemoteRev:  r.RemoteRev,
			SkipReason: SkipUnchanged,
		})
		return
	}

	if !hasBase {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:     ActionRecordConflict,
			RelPath:  relPath,
			FileKind: fileKind,
			Conflict: &Conflict{
				RelPath:      relPath,
				LocalSHA256:  localHash,
				RemoteSHA256: remoteHash,
				RemoteRev:    r.RemoteRev,
				DetectedAt:   fetchedAt,
				Reason:       "file exists on both local and remote with different content and no sync baseline",
			},
		})
		return
	}

	localChanged := localHash != b.BaseSHA256
	remoteChanged := remoteHash != b.BaseSHA256

	switch {
	case !localChanged && remoteChanged:
		planWriteLocal(plan, relPath, fileKind, r, remoteHash)
	case localChanged && !remoteChanged:
		switch mode {
		case SyncModeBackup:
			msg := fmt.Sprintf("%s: local file was edited while remote is unchanged (keeping local copy in backup mode)", relPath)
			plan.LocalDrift = append(plan.LocalDrift, relPath)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				RelPath:    relPath,
				FileKind:   fileKind,
				SHA256:     localHash,
				SkipReason: SkipLocalDrift,
				Warning:    msg,
			})
		case SyncModeTwoWay:
			planPushRemote(plan, relPath, fileKind, l, localHash)
		}
	default:
		// Both local and remote changed differently since base.
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:     ActionRecordConflict,
			RelPath:  relPath,
			FileKind: fileKind,
			Conflict: &Conflict{
				RelPath:      relPath,
				BaseSHA256:   b.BaseSHA256,
				LocalSHA256:  localHash,
				RemoteSHA256: remoteHash,
				RemoteRev:    r.RemoteRev,
				DetectedAt:   fetchedAt,
				Reason:       "both local and remote changed since last sync",
			},
		})
	}
}

func reconcileRemoteOnly(
	plan *ReconcilePlan,
	relPath string,
	fileKind WorkspaceFileKind,
	mode SyncMode,
	hasBase bool,
	b FileSyncEntry,
	r RemoteFile,
	remoteHash string,
	fetchedAt int64,
) {
	if !hasBase {
		planWriteLocal(plan, relPath, fileKind, r, remoteHash)
		return
	}

	switch mode {
	case SyncModeBackup:
		// No local file exists to overwrite; restore from remote backup.
		planWriteLocal(plan, relPath, fileKind, r, remoteHash)
	case SyncModeTwoWay:
		// Local deleted a previously synced file while remote still holds it:
		// record conflict rather than silently deleting remote or re-creating local.
		reason := "file was deleted locally while remote is still present"
		if remoteHash != b.BaseSHA256 {
			reason = "file was deleted locally while remote changed"
		}
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:     ActionRecordConflict,
			RelPath:  relPath,
			FileKind: fileKind,
			Conflict: &Conflict{
				RelPath:      relPath,
				BaseSHA256:   b.BaseSHA256,
				RemoteSHA256: remoteHash,
				RemoteRev:    r.RemoteRev,
				DetectedAt:   fetchedAt,
				Reason:       reason,
			},
		})
	}
}

func reconcileLocalOnly(
	plan *ReconcilePlan,
	relPath string,
	fileKind WorkspaceFileKind,
	mode SyncMode,
	hasBase bool,
	b FileSyncEntry,
	l LocalFileState,
	localHash string,
	completeInventory bool,
	fetchedAt int64,
) {
	if !hasBase {
		switch mode {
		case SyncModeBackup:
			msg := fmt.Sprintf("%s: local-only file not present on remote (keeping local copy in backup mode)", relPath)
			plan.LocalDrift = append(plan.LocalDrift, relPath)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				RelPath:    relPath,
				FileKind:   fileKind,
				SHA256:     localHash,
				SkipReason: SkipLocalDrift,
				Warning:    msg,
			})
		case SyncModeTwoWay:
			if !completeInventory {
				msg := fmt.Sprintf("%s: absent from partial remote inventory; skipping push to avoid overwriting unseen remote file", relPath)
				plan.Warnings = append(plan.Warnings, msg)
				plan.Actions = append(plan.Actions, ReconcileAction{
					Kind:       ActionSkipNoop,
					RelPath:    relPath,
					FileKind:   fileKind,
					SHA256:     localHash,
					SkipReason: SkipIncompleteInventory,
					Warning:    msg,
				})
				return
			}
			planPushRemote(plan, relPath, fileKind, l, localHash)
		}
		return
	}

	// Previously synced file is missing from remote.
	if !completeInventory {
		msg := fmt.Sprintf("%s: absent from partial remote inventory; keeping local copy untouched", relPath)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    relPath,
			FileKind:   fileKind,
			SHA256:     localHash,
			SkipReason: SkipIncompleteInventory,
			Warning:    msg,
		})
		return
	}

	if localHash != b.BaseSHA256 {
		// Local was modified while remote removed the file: preserve local and record conflict.
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:     ActionRecordConflict,
			RelPath:  relPath,
			FileKind: fileKind,
			Conflict: &Conflict{
				RelPath:     relPath,
				BaseSHA256:  b.BaseSHA256,
				LocalSHA256: localHash,
				DetectedAt:  fetchedAt,
				Reason:      "local file changed while remote removed it",
			},
		})
		return
	}

	if b.RemoteRemoved {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    relPath,
			FileKind:   fileKind,
			SHA256:     localHash,
			SkipReason: SkipUnchanged,
		})
		return
	}

	// Complete inventory confirms remote removed the file; keep git backup intact and mark state.
	plan.Actions = append(plan.Actions, ReconcileAction{
		Kind:     ActionMarkRemoteRemoved,
		RelPath:  relPath,
		FileKind: fileKind,
		SHA256:   localHash,
	})
}

func reconcileBaseOnly(
	plan *ReconcilePlan,
	relPath string,
	fileKind WorkspaceFileKind,
	b FileSyncEntry,
	completeInventory bool,
) {
	if !completeInventory {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    relPath,
			FileKind:   fileKind,
			SkipReason: SkipIncompleteInventory,
		})
		return
	}
	if b.RemoteRemoved {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    relPath,
			FileKind:   fileKind,
			SkipReason: SkipUnchanged,
		})
		return
	}
	plan.Actions = append(plan.Actions, ReconcileAction{
		Kind:     ActionMarkRemoteRemoved,
		RelPath:  relPath,
		FileKind: fileKind,
	})
}

func planWriteLocal(plan *ReconcilePlan, relPath string, fileKind WorkspaceFileKind, r RemoteFile, remoteHash string) {
	if line, hasSecret := secret.FirstLine(r.Content); hasSecret {
		msg := fmt.Sprintf("%s: refused remote pull because line %d looks like a secret", relPath, line)
		plan.SecretBlocks = append(plan.SecretBlocks, relPath)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    relPath,
			FileKind:   fileKind,
			SkipReason: SkipSecretRefused,
			Warning:    msg,
		})
		return
	}
	flags := scanTagged(relPath, r.Content)
	plan.Actions = append(plan.Actions, ReconcileAction{
		Kind:      ActionWriteLocal,
		RelPath:   relPath,
		FileKind:  fileKind,
		Content:   r.Content,
		SHA256:    remoteHash,
		RemoteRev: r.RemoteRev,
		Flags:     flags,
	})
}

func planPushRemote(plan *ReconcilePlan, relPath string, fileKind WorkspaceFileKind, l LocalFileState, localHash string) {
	if len(l.Content) > MaxFileBytes || !utf8.ValidString(l.Content) || strings.ContainsRune(l.Content, 0) {
		msg := fmt.Sprintf("%s: refused local push because file is oversized, non-UTF-8, or contains NUL", relPath)
		plan.RefusedFiles = append(plan.RefusedFiles, relPath)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    relPath,
			FileKind:   fileKind,
			SkipReason: SkipInvalidFile,
			Warning:    msg,
		})
		return
	}
	if line, hasSecret := secret.FirstLine(l.Content); hasSecret {
		msg := fmt.Sprintf("%s: refused remote push because line %d looks like a secret", relPath, line)
		plan.SecretBlocks = append(plan.SecretBlocks, relPath)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			RelPath:    relPath,
			FileKind:   fileKind,
			SkipReason: SkipSecretRefused,
			Warning:    msg,
		})
		return
	}
	flags := scanTagged(relPath, l.Content)
	plan.Actions = append(plan.Actions, ReconcileAction{
		Kind:     ActionPushRemote,
		RelPath:  relPath,
		FileKind: fileKind,
		Content:  l.Content,
		SHA256:   localHash,
		Flags:    flags,
	})
}

func scanTagged(relPath, content string) []scan.Flag {
	raw := scan.Scan(content, scan.FormatOf(relPath))
	if len(raw) == 0 {
		return nil
	}
	out := make([]scan.Flag, len(raw))
	for i, fl := range raw {
		out[i] = fl.InFile(relPath)
	}
	return out
}

// ConflictChoice selects which side wins when resolving a recorded three-way sync conflict.
type ConflictChoice string

const (
	// ConflictKeepLocal resolves a conflict in favor of the local Knowledge copy.
	ConflictKeepLocal ConflictChoice = "keep-local"
	// ConflictKeepRemote resolves a conflict in favor of the remote provider's copy.
	ConflictKeepRemote ConflictChoice = "keep-remote"
)

// ParseConflictChoice parses a ConflictChoice wire identifier (case-insensitive).
func ParseConflictChoice(raw string) (ConflictChoice, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(ConflictKeepLocal):
		return ConflictKeepLocal, nil
	case string(ConflictKeepRemote):
		return ConflictKeepRemote, nil
	default:
		return "", fmt.Errorf("unknown conflict choice %q", raw)
	}
}

// Valid reports whether c is a known ConflictChoice.
func (c ConflictChoice) Valid() bool {
	switch c {
	case ConflictKeepLocal, ConflictKeepRemote:
		return true
	}
	return false
}

// String implements fmt.Stringer.
func (c ConflictChoice) String() string { return string(c) }

// UnmarshalJSON rejects unknown conflict choices.
func (c *ConflictChoice) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseConflictChoice(raw)
	if err != nil {
		return err
	}
	*c = parsed
	return nil
}

// ApplyConflictResolution resolves the open conflict for relPath in state
// according to choice, returning an updated defensive copy of SyncState.
//
// Baseline semantics:
//   - ConflictKeepLocal advances the baseline to the observed remote digest
//     (or removes the baseline entry if remote had deleted the file), so the
//     next reconciliation sees only a local change (pushing local in two-way
//     mode, or preserving local drift in backup mode).
//   - ConflictKeepRemote advances the baseline to the observed local digest
//     (or removes the baseline entry if local was absent), so the next
//     reconciliation sees only a remote change (pulling remote locally or
//     marking remote removed).
func ApplyConflictResolution(state SyncState, relPath string, choice ConflictChoice) (SyncState, error) {
	if err := ValidateRemoteRelPath(relPath); err != nil {
		return SyncState{}, fmt.Errorf("invalid conflict path %q: %w", relPath, err)
	}
	if !choice.Valid() {
		return SyncState{}, fmt.Errorf("invalid conflict choice %q", choice)
	}

	next := cloneSyncState(state)
	idx := -1
	for i, c := range next.Conflicts {
		if c.RelPath == relPath {
			idx = i
			break
		}
	}
	if idx < 0 {
		return SyncState{}, fmt.Errorf("no open conflict for %q", relPath)
	}

	conflict := next.Conflicts[idx]
	if choice == ConflictKeepLocal && conflict.LocalSHA256 == "" {
		return SyncState{}, fmt.Errorf("cannot resolve %q with keep-local after local deletion: remote deletion is not supported; choose keep-remote or restore the local file", relPath)
	}
	next.Conflicts = append(next.Conflicts[:idx], next.Conflicts[idx+1:]...)
	if len(next.Conflicts) == 0 {
		next.Conflicts = nil
	}

	entry := next.Files[relPath]
	if entry.RelPath == "" {
		entry.RelPath = relPath
	}
	if !entry.Kind.Valid() {
		entry.Kind = resolveFileKind(relPath)
	}

	switch choice {
	case ConflictKeepLocal:
		if conflict.RemoteSHA256 == "" {
			delete(next.Files, relPath)
		} else {
			entry.BaseSHA256 = conflict.RemoteSHA256
			entry.RemoteRev = conflict.RemoteRev
			entry.RemoteRemoved = false
			next.Files[relPath] = entry
		}
	case ConflictKeepRemote:
		if conflict.LocalSHA256 == "" {
			delete(next.Files, relPath)
		} else {
			entry.BaseSHA256 = conflict.LocalSHA256
			entry.RemoteRemoved = false
			next.Files[relPath] = entry
		}
	}

	return next, nil
}

// PushPreviewItem summarizes one planned ActionPushRemote file for owner review
// before dual-consent two-way sync pushes changes upstream.
type PushPreviewItem struct {
	RelPath  string            `json:"rel_path"`
	FileKind WorkspaceFileKind `json:"file_kind"`
	SHA256   string            `json:"sha256"`
	Bytes    int               `json:"bytes"`
	Flags    []scan.Flag       `json:"flags,omitempty"`
}

// PushConfirmation binds an explicit owner confirmation to the exact sorted
// set of ActionPushRemote files via a deterministic SHA-256 PlanHash.
type PushConfirmation struct {
	Slug         kernel.Slug       `json:"slug"`
	Items        []PushPreviewItem `json:"items"`
	SecretBlocks []string          `json:"secret_blocks,omitempty"`
	HasConflicts bool              `json:"has_conflicts,omitempty"`
	PlanHash     string            `json:"plan_hash"`
}

// BuildPushConfirmation builds a deterministic PushConfirmation over the sorted
// ActionPushRemote entries of plan.
func BuildPushConfirmation(slug kernel.Slug, plan ReconcilePlan) PushConfirmation {
	var items []PushPreviewItem
	for _, act := range plan.Actions {
		if act.Kind != ActionPushRemote {
			continue
		}
		sha := act.SHA256
		if sha == "" {
			sha = ContentSHA256(act.Content)
		}
		items = append(items, PushPreviewItem{
			RelPath:  act.RelPath,
			FileKind: act.FileKind,
			SHA256:   sha,
			Bytes:    len(act.Content),
			Flags:    slices.Clone(act.Flags),
		})
	}
	slices.SortFunc(items, func(a, b PushPreviewItem) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})

	secretBlocks := slices.Clone(plan.SecretBlocks)
	slices.Sort(secretBlocks)
	secretBlocks = slices.Compact(secretBlocks)

	h := sha256.New()
	writeField := func(s string) {
		_, _ = h.Write([]byte(strconv.Itoa(len(s))))
		_, _ = h.Write([]byte(":"))
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte("\n"))
	}
	writeField("push-confirmation-v1")
	writeField(string(slug))
	for _, it := range items {
		writeField("push")
		writeField(it.RelPath)
		writeField(it.SHA256)
	}

	return PushConfirmation{
		Slug:         slug,
		Items:        items,
		SecretBlocks: secretBlocks,
		HasConflicts: plan.HasConflicts(),
		PlanHash:     hex.EncodeToString(h.Sum(nil)),
	}
}
