package routines

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// ActionKind classifies one planned reconciliation action for a routine slug.
type ActionKind string

const (
	// ActionWriteLocal writes validated, secret-free routine files into <knowledge>/routines/<slug>/.
	ActionWriteLocal ActionKind = "write-local"
	// ActionRecordConflict records a three-way divergence without overwriting local hand-edits.
	ActionRecordConflict ActionKind = "record-conflict"
	// ActionMarkRemoteRemoved marks a previously synced routine as removed upstream
	// (only when CompleteInventory is true), keeping the git backup intact.
	ActionMarkRemoteRemoved ActionKind = "mark-remote-removed"
	// ActionSkipNoop leaves local files untouched (unchanged, local drift, incomplete
	// remote inventory, secret refusal, or invalid routine payload).
	ActionSkipNoop ActionKind = "skip-noop"
)

// SkipReason explains why an ActionSkipNoop was emitted.
type SkipReason string

const (
	// SkipUnchanged indicates local and remote already match or the routine is already marked removed.
	SkipUnchanged SkipReason = "unchanged"
	// SkipLocalDrift indicates local files were hand-edited while remote is unchanged (backup-only mode preserves local edits).
	SkipLocalDrift SkipReason = "local-drift"
	// SkipSecretRefused indicates Hub-side secret.FirstLine refused routine.toml, PROMPT.md, or gate.sh.
	SkipSecretRefused SkipReason = "secret-refused"
	// SkipInvalidRoutine indicates a remote routine failed schema, size, UTF-8, or duplicate validation.
	SkipInvalidRoutine SkipReason = "invalid-routine"
	// SkipIncompleteInventory indicates a missing remote routine was ignored because the snapshot was partial.
	SkipIncompleteInventory SkipReason = "incomplete-inventory"
)

// ReconcileAction is one deterministic, pure action planned for a single routine slug.
type ReconcileAction struct {
	Kind             ActionKind  `json:"kind"`
	Slug             kernel.Slug `json:"slug"`
	ExternalID       string      `json:"external_id,omitempty"`
	ConfigTOML       string      `json:"config_toml,omitempty"`
	Prompt           string      `json:"prompt,omitempty"`
	GateScript       string      `json:"gate_script,omitempty"`
	HasGateScript    bool        `json:"has_gate_script,omitempty"`
	RemoveGateScript bool        `json:"remove_gate_script,omitempty"`
	ConfigSHA256     string      `json:"config_sha256,omitempty"`
	PromptSHA256     string      `json:"prompt_sha256,omitempty"`
	GateSHA256       string      `json:"gate_sha256,omitempty"`
	CombinedSHA256   string      `json:"combined_sha256,omitempty"`
	RemoteRev        string      `json:"remote_rev,omitempty"`
	Flags            []scan.Flag `json:"flags,omitempty"`
	Conflict         *Conflict   `json:"conflict,omitempty"`
	SkipReason       SkipReason  `json:"skip_reason,omitempty"`
	Warning          string      `json:"warning,omitempty"`
}

// ReconcilePlan is the complete deterministic output of Reconcile.
type ReconcilePlan struct {
	Source          SourceKind        `json:"source"`
	Actions         []ReconcileAction `json:"actions"`
	Warnings        []string          `json:"warnings,omitempty"`
	LocalDrift      []kernel.Slug     `json:"local_drift,omitempty"`
	SecretBlocks    []kernel.Slug     `json:"secret_blocks,omitempty"`
	RefusedRoutines []kernel.Slug     `json:"refused_routines,omitempty"`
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

// HasSecretBlocks reports whether any routine was refused by the secret detector.
func (p ReconcilePlan) HasSecretBlocks() bool {
	return len(p.SecretBlocks) > 0
}

// HasWrites reports whether the plan writes at least one routine locally.
func (p ReconcilePlan) HasWrites() bool {
	for _, a := range p.Actions {
		if a.Kind == ActionWriteLocal {
			return true
		}
	}
	return false
}

type preparedRemoteRoutine struct {
	routine     RemoteRoutine
	configTOML  string
	configSHA   string
	promptSHA   string
	gateSHA     string
	combinedSHA string
	hasGate     bool
}

// Reconcile computes a deterministic, pure backup-only three-way reconciliation plan
// between the last synchronized baseline (base), current local Knowledge routines
// (local), and a collected RemoteSnapshot (remote).
//
// Invariants enforced:
//   - Backup-only & zero silent overwrites: local hand-edits are preserved (`LocalDrift`
//     when remote is unchanged; `Conflict` when both sides changed or no baseline exists).
//   - Deletion safety: local git backups are never deleted; `ActionMarkRemoteRemoved` is
//     emitted only when `remote.CompleteInventory` is true and local was not hand-edited.
//   - Independent Hub-side secret refusal: every candidate write independently runs
//     `secret.FirstLine` on `routine.toml`, `PROMPT.md`, and `gate.sh`, refusing into
//     `ActionSkipNoop` / `SkipSecretRefused` on any hit.
//   - Content scanning: every `ActionWriteLocal` attaches `scan.Scan` flags using
//     `scan.FormatMarkdown` on `PROMPT.md` and `scan.FormatCode` on `gate.sh`.
func Reconcile(base SyncState, local map[kernel.Slug]LocalRoutineState, remote RemoteSnapshot) ReconcilePlan {
	plan := ReconcilePlan{Source: remote.Source}
	if !remote.Source.Valid() {
		msg := fmt.Sprintf("refusing reconciliation: invalid remote source %q", remote.Source)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			SkipReason: SkipInvalidRoutine,
			Warning:    msg,
		})
		return plan
	}

	completeInventory := remote.CompleteInventory
	if len(remote.Routines) > MaxRoutines {
		completeInventory = false
		plan.Warnings = append(plan.Warnings, fmt.Sprintf(
			"remote snapshot returned %d routines (limit %d); treating inventory as incomplete",
			len(remote.Routines), MaxRoutines,
		))
	}

	limit := min(len(remote.Routines), MaxRoutines)
	remoteBySlug := make(map[kernel.Slug]preparedRemoteRoutine, limit)
	refusedRemote := make(map[kernel.Slug]struct{})

	for _, rt := range remote.Routines[:limit] {
		slug, slugErr := kernel.NewSlug(string(rt.Slug))
		if slugErr != nil {
			completeInventory = false
			msg := fmt.Sprintf("refused routine with invalid slug %q: %s", rt.Slug, slugErr)
			plan.RefusedRoutines = append(plan.RefusedRoutines, rt.Slug)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				Slug:       rt.Slug,
				SkipReason: SkipInvalidRoutine,
				Warning:    msg,
			})
			continue
		}
		if _, already := refusedRemote[slug]; already {
			continue
		}
		if _, dup := remoteBySlug[slug]; dup {
			delete(remoteBySlug, slug)
			refusedRemote[slug] = struct{}{}
			completeInventory = false
			msg := fmt.Sprintf("refused duplicate remote routine slug %q", slug)
			plan.RefusedRoutines = append(plan.RefusedRoutines, slug)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				Slug:       slug,
				SkipReason: SkipInvalidRoutine,
				Warning:    msg,
			})
			continue
		}

		rt.Slug = slug
		if rt.Config.Slug == "" {
			rt.Config.Slug = slug
		}
		if rt.Config.Source != remote.Source {
			refusedRemote[slug] = struct{}{}
			msg := fmt.Sprintf("refused remote routine %q: source %q does not match snapshot source %q", slug, rt.Config.Source, remote.Source)
			plan.RefusedRoutines = append(plan.RefusedRoutines, slug)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				Slug:       slug,
				SkipReason: SkipInvalidRoutine,
				Warning:    msg,
			})
			continue
		}
		if err := rt.Validate(); err != nil {
			refusedRemote[slug] = struct{}{}
			if errors.Is(err, errSecretInConfig) {
				recordSecretBlock(&plan, slug, ConfigFile, 0)
				continue
			}
			msg := fmt.Sprintf("refused remote routine %q: %s", slug, err)
			plan.RefusedRoutines = append(plan.RefusedRoutines, slug)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				Slug:       slug,
				SkipReason: SkipInvalidRoutine,
				Warning:    msg,
			})
			continue
		}

		cfgTOML, fmtErr := FormatRoutineConfig(rt.Config)
		if fmtErr != nil {
			refusedRemote[slug] = struct{}{}
			if errors.Is(fmtErr, errSecretInConfig) {
				recordSecretBlock(&plan, slug, ConfigFile, 0)
				continue
			}
			msg := fmt.Sprintf("refused remote routine %q: cannot format routine.toml: %s", slug, fmtErr)
			plan.RefusedRoutines = append(plan.RefusedRoutines, slug)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				Slug:       slug,
				SkipReason: SkipInvalidRoutine,
				Warning:    msg,
			})
			continue
		}

		hasGate := rt.GateScript != ""
		cfgSHA := ContentSHA256(cfgTOML)
		promptSHA := ContentSHA256(rt.Prompt)
		gateSHA := ""
		if hasGate {
			gateSHA = ContentSHA256(rt.GateScript)
		}
		remoteBySlug[slug] = preparedRemoteRoutine{
			routine:     rt,
			configTOML:  cfgTOML,
			configSHA:   cfgSHA,
			promptSHA:   promptSHA,
			gateSHA:     gateSHA,
			combinedSHA: CombinedRoutineSHA256(cfgSHA, promptSHA, gateSHA),
			hasGate:     hasGate,
		}
	}

	slugSet := make(map[kernel.Slug]struct{}, len(base.Routines)+len(local)+len(remoteBySlug))
	for slug := range base.Routines {
		slugSet[slug] = struct{}{}
	}
	for slug := range local {
		slugSet[slug] = struct{}{}
	}
	for slug := range remoteBySlug {
		slugSet[slug] = struct{}{}
	}
	allSlugs := make([]kernel.Slug, 0, len(slugSet))
	for slug := range slugSet {
		allSlugs = append(allSlugs, slug)
	}
	slices.SortFunc(allSlugs, func(a, b kernel.Slug) int {
		return cmp.Compare(string(a), string(b))
	})

	for _, slug := range allSlugs {
		if _, refused := refusedRemote[slug]; refused {
			continue
		}
		if _, err := kernel.NewSlug(string(slug)); err != nil {
			msg := fmt.Sprintf("refused invalid routine slug %q: %s", slug, err)
			plan.RefusedRoutines = append(plan.RefusedRoutines, slug)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, ReconcileAction{
				Kind:       ActionSkipNoop,
				Slug:       slug,
				SkipReason: SkipInvalidRoutine,
				Warning:    msg,
			})
			continue
		}

		b, hasBaseEntry := base.Routines[slug]
		baseCombined := b.EffectiveBaseCombinedSHA()
		hasBase := hasBaseEntry && baseCombined != ""

		l, hasLocal := local[slug]
		r, hasRemote := remoteBySlug[slug]

		var localCombined string
		if hasLocal {
			_, _, _, localCombined = l.Hashes()
		}

		switch {
		case hasLocal && hasRemote:
			reconcileBothPresent(&plan, slug, hasBase, b, baseCombined, l, localCombined, r, remote.FetchedAt)
		case !hasLocal && hasRemote:
			planWriteLocal(&plan, slug, r, false)
		case hasLocal && !hasRemote:
			reconcileLocalOnly(&plan, slug, hasBase, b, baseCombined, localCombined, completeInventory, remote.FetchedAt)
		default:
			reconcileBaseOnly(&plan, slug, b, completeInventory)
		}
	}

	return plan
}

func reconcileBothPresent(
	plan *ReconcilePlan,
	slug kernel.Slug,
	hasBase bool,
	b RoutineSyncEntry,
	baseCombined string,
	l LocalRoutineState,
	localCombined string,
	r preparedRemoteRoutine,
	fetchedAt int64,
) {
	if localCombined == r.combinedSHA {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:           ActionSkipNoop,
			Slug:           slug,
			ExternalID:     r.routine.Config.ExternalID,
			ConfigSHA256:   r.configSHA,
			PromptSHA256:   r.promptSHA,
			GateSHA256:     r.gateSHA,
			CombinedSHA256: r.combinedSHA,
			RemoteRev:      r.routine.RemoteRev,
			SkipReason:     SkipUnchanged,
		})
		return
	}

	if !hasBase {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionRecordConflict,
			Slug:       slug,
			ExternalID: r.routine.Config.ExternalID,
			Conflict: &Conflict{
				Slug:         slug,
				LocalSHA256:  localCombined,
				RemoteSHA256: r.combinedSHA,
				RemoteRev:    r.routine.RemoteRev,
				DetectedAt:   fetchedAt,
				Reason:       "routine exists on both local and remote with different content and no sync baseline",
			},
		})
		return
	}

	localChanged := localCombined != baseCombined
	remoteChanged := r.combinedSHA != baseCombined

	switch {
	case !localChanged && remoteChanged:
		removeGate := (l.HasGateScript || l.GateScript != "") && !r.hasGate
		planWriteLocal(plan, slug, r, removeGate)
	case localChanged && !remoteChanged:
		msg := fmt.Sprintf("%s: local routine was hand-edited while remote is unchanged (keeping local copy in backup mode)", slug)
		plan.LocalDrift = append(plan.LocalDrift, slug)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:           ActionSkipNoop,
			Slug:           slug,
			ExternalID:     b.ExternalID,
			CombinedSHA256: localCombined,
			SkipReason:     SkipLocalDrift,
			Warning:        msg,
		})
	default:
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionRecordConflict,
			Slug:       slug,
			ExternalID: r.routine.Config.ExternalID,
			Conflict: &Conflict{
				Slug:         slug,
				BaseSHA256:   baseCombined,
				LocalSHA256:  localCombined,
				RemoteSHA256: r.combinedSHA,
				RemoteRev:    r.routine.RemoteRev,
				DetectedAt:   fetchedAt,
				Reason:       "both local and remote changed since last sync",
			},
		})
	}
}

func reconcileLocalOnly(
	plan *ReconcilePlan,
	slug kernel.Slug,
	hasBase bool,
	b RoutineSyncEntry,
	baseCombined string,
	localCombined string,
	completeInventory bool,
	fetchedAt int64,
) {
	if !hasBase {
		msg := fmt.Sprintf("%s: local-only routine not present on remote (keeping local copy in backup mode)", slug)
		plan.LocalDrift = append(plan.LocalDrift, slug)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:           ActionSkipNoop,
			Slug:           slug,
			CombinedSHA256: localCombined,
			SkipReason:     SkipLocalDrift,
			Warning:        msg,
		})
		return
	}

	if !completeInventory {
		msg := fmt.Sprintf("%s: absent from partial remote inventory; keeping local backup untouched", slug)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:           ActionSkipNoop,
			Slug:           slug,
			ExternalID:     b.ExternalID,
			CombinedSHA256: localCombined,
			SkipReason:     SkipIncompleteInventory,
			Warning:        msg,
		})
		return
	}

	if localCombined != baseCombined {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionRecordConflict,
			Slug:       slug,
			ExternalID: b.ExternalID,
			Conflict: &Conflict{
				Slug:        slug,
				BaseSHA256:  baseCombined,
				LocalSHA256: localCombined,
				DetectedAt:  fetchedAt,
				Reason:      "local routine changed while remote removed it",
			},
		})
		return
	}

	if b.RemoteRemoved {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:           ActionSkipNoop,
			Slug:           slug,
			ExternalID:     b.ExternalID,
			CombinedSHA256: localCombined,
			SkipReason:     SkipUnchanged,
		})
		return
	}

	// Complete inventory confirms remote removed the routine; keep the git backup
	// intact and only record RemoteRemoved in SyncState.
	plan.Actions = append(plan.Actions, ReconcileAction{
		Kind:           ActionMarkRemoteRemoved,
		Slug:           slug,
		ExternalID:     b.ExternalID,
		CombinedSHA256: localCombined,
	})
}

func reconcileBaseOnly(
	plan *ReconcilePlan,
	slug kernel.Slug,
	b RoutineSyncEntry,
	completeInventory bool,
) {
	if !completeInventory {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			Slug:       slug,
			ExternalID: b.ExternalID,
			SkipReason: SkipIncompleteInventory,
		})
		return
	}
	if b.RemoteRemoved {
		plan.Actions = append(plan.Actions, ReconcileAction{
			Kind:       ActionSkipNoop,
			Slug:       slug,
			ExternalID: b.ExternalID,
			SkipReason: SkipUnchanged,
		})
		return
	}
	plan.Actions = append(plan.Actions, ReconcileAction{
		Kind:       ActionMarkRemoteRemoved,
		Slug:       slug,
		ExternalID: b.ExternalID,
	})
}

func planWriteLocal(plan *ReconcilePlan, slug kernel.Slug, r preparedRemoteRoutine, removeGate bool) {
	if line, hasSecret := secret.FirstLine(r.configTOML); hasSecret {
		recordSecretBlock(plan, slug, ConfigFile, line)
		return
	}
	if line, hasSecret := secret.FirstLine(r.routine.Prompt); hasSecret {
		recordSecretBlock(plan, slug, PromptFile, line)
		return
	}
	if r.hasGate {
		if line, hasSecret := secret.FirstLine(r.routine.GateScript); hasSecret {
			recordSecretBlock(plan, slug, GateScriptFile, line)
			return
		}
	}

	var flags []scan.Flag
	for _, fl := range scan.Scan(r.routine.Prompt, scan.FormatMarkdown) {
		flags = append(flags, fl.InFile(PromptFile))
	}
	if r.hasGate {
		for _, fl := range scan.Scan(r.routine.GateScript, scan.FormatCode) {
			flags = append(flags, fl.InFile(GateScriptFile))
		}
	}

	plan.Actions = append(plan.Actions, ReconcileAction{
		Kind:             ActionWriteLocal,
		Slug:             slug,
		ExternalID:       r.routine.Config.ExternalID,
		ConfigTOML:       r.configTOML,
		Prompt:           r.routine.Prompt,
		GateScript:       r.routine.GateScript,
		HasGateScript:    r.hasGate,
		RemoveGateScript: removeGate,
		ConfigSHA256:     r.configSHA,
		PromptSHA256:     r.promptSHA,
		GateSHA256:       r.gateSHA,
		CombinedSHA256:   r.combinedSHA,
		RemoteRev:        r.routine.RemoteRev,
		Flags:            flags,
	})
}

func recordSecretBlock(plan *ReconcilePlan, slug kernel.Slug, file string, line int) {
	var msg string
	if line > 0 {
		msg = fmt.Sprintf("%s/%s: refused routine backup because line %d looks like a secret", slug, file, line)
	} else {
		msg = fmt.Sprintf("%s/%s: refused routine backup because config contains a secret-shaped value", slug, file)
	}
	plan.SecretBlocks = append(plan.SecretBlocks, slug)
	plan.Warnings = append(plan.Warnings, msg)
	plan.Actions = append(plan.Actions, ReconcileAction{
		Kind:       ActionSkipNoop,
		Slug:       slug,
		SkipReason: SkipSecretRefused,
		Warning:    msg,
	})
}
