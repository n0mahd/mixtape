package agents

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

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
	for _, rf := range remote.Files[:limit] {
		if err := rf.Validate(); err != nil {
			msg := fmt.Sprintf("refused remote file %q: %s", rf.RelPath, err)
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
		if _, dup := remoteByPath[rf.RelPath]; dup {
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
