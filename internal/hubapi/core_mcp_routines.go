package hubapi

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

const gateScriptBackupNotice = "Non-executable backup copy (0644); Mixtape never executes backed-up gate scripts."

type routineSyncSummary struct {
	SourceKey     string `json:"source_key"`
	LastSyncedAt  int64  `json:"last_synced_at,omitempty"`
	RemoteRev     string `json:"remote_rev,omitempty"`
	RemoteRemoved bool   `json:"remote_removed,omitempty"`
	HasConflict   bool   `json:"has_conflict,omitempty"`
}

func (s *State) routineSyncIndex() map[kernel.Slug]routineSyncSummary {
	out := make(map[kernel.Slug]routineSyncSummary)
	if s == nil || s.RoutineStates == nil {
		return out
	}
	states, err := s.RoutineStates.List()
	if err != nil {
		return out
	}
	for _, st := range states {
		conflicts := make(map[kernel.Slug]struct{}, len(st.Conflicts))
		for _, cf := range st.Conflicts {
			conflicts[cf.Slug] = struct{}{}
		}
		for slug, entry := range st.Routines {
			_, hasConflict := conflicts[slug]
			out[slug] = routineSyncSummary{
				SourceKey:     string(st.SourceKey),
				LastSyncedAt:  entry.LastSyncedAt,
				RemoteRev:     entry.RemoteRev,
				RemoteRemoved: entry.RemoteRemoved,
				HasConflict:   hasConflict,
			}
		}
		for slug := range conflicts {
			if _, exists := out[slug]; !exists {
				out[slug] = routineSyncSummary{
					SourceKey:   string(st.SourceKey),
					HasConflict: true,
				}
			}
		}
	}
	return out
}

func checkAllowedRoutineArgs(args map[string]any, allowed ...string) error {
	for k := range args {
		if !slices.Contains(allowed, k) {
			return fmt.Errorf("unexpected argument %q", k)
		}
	}
	return nil
}

func formatRoutineFlags(flags []scan.Flag) []map[string]any {
	if len(flags) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(flags))
	for _, fl := range flags {
		item := map[string]any{
			"label":  fl.Label,
			"reason": fl.Reason,
		}
		if fl.Line > 0 {
			item["line"] = fl.Line
		}
		if fl.File != "" {
			item["file"] = fl.File
		}
		out = append(out, item)
	}
	return out
}

func parseRoutineScopeFilter(raw string) (includeGlobal bool, agentFilter kernel.Slug, includeAllAgents bool, err error) {
	trimmed := strings.TrimSpace(raw)
	switch {
	case trimmed == "" || strings.EqualFold(trimmed, "all"):
		return true, "", true, nil
	case strings.EqualFold(trimmed, "global"):
		return true, "", false, nil
	case strings.HasPrefix(strings.ToLower(trimmed), "agent:"):
		agentPart := strings.TrimSpace(trimmed[len("agent:"):])
		slug, sErr := kernel.NewSlug(agentPart)
		if sErr != nil {
			return false, "", false, fmt.Errorf("invalid agent scope %q: agent slug must be lowercase a-z, 0-9, and single hyphens", raw)
		}
		return false, slug, false, nil
	default:
		return false, "", false, fmt.Errorf("invalid scope %q; use \"all\", \"global\", or \"agent:<slug>\"", raw)
	}
}

func parseRoutineSourceFilter(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "", "all":
		return "all", nil
	case "t3", "openbot", "manual":
		return trimmed, nil
	default:
		return "", fmt.Errorf("invalid source %q; use \"all\", \"t3\", \"openbot\", or \"manual\"", raw)
	}
}

func validAgentRoutineSlug(raw string) bool {
	if raw == "" || len(raw) > 128 || raw == "." || raw == ".." {
		return false
	}
	if strings.ContainsAny(raw, `/\`) || strings.Contains(raw, "..") {
		return false
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (s *State) toolListRoutines(args map[string]any) ToolOutcome {
	if err := checkAllowedRoutineArgs(args, "scope", "source"); err != nil {
		return toolErr("invalid input", err.Error())
	}
	scopeRaw, err := optionalStrArg(args, "scope")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	sourceRaw, err := optionalStrArg(args, "source")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}

	includeGlobal, agentFilter, includeAllAgents, scopeErr := parseRoutineScopeFilter(scopeRaw)
	if scopeErr != nil {
		return toolErr("invalid input", scopeErr.Error())
	}
	sourceFilter, srcErr := parseRoutineSourceFilter(sourceRaw)
	if srcErr != nil {
		return toolErr("invalid input", srcErr.Error())
	}

	cat, catErr := s.Catalog()
	if catErr != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}

	syncIdx := s.routineSyncIndex()
	items := make([]map[string]any, 0, len(cat.Routines))

	if includeGlobal {
		for i := range cat.Routines {
			rv := &cat.Routines[i]
			srcID := rv.Config.Source.ID()
			if sourceFilter != "all" && srcID != sourceFilter {
				continue
			}
			entry := map[string]any{
				"slug":                   string(rv.Config.Slug),
				"scope":                  "global",
				"source":                 srcID,
				"title":                  rv.Config.EffectiveTitle(),
				"enabled":                rv.Config.Enabled,
				"schedule":               rv.Config.Schedule,
				"has_gate_script":        rv.GateScript != nil,
				"gate_script_executable": false,
				"has_webhook_trigger":    rv.Config.HasWebhookTrigger,
				"flag_count":             len(rv.Flags),
			}
			if rv.Config.Machine != "" {
				entry["machine"] = rv.Config.Machine
			}
			if rv.Config.Project != "" {
				entry["project"] = rv.Config.Project
			}
			if len(rv.Flags) > 0 {
				entry["flags"] = formatRoutineFlags(rv.Flags)
			}
			if st, ok := syncIdx[rv.Config.Slug]; ok {
				entry["sync_state"] = st
			}
			items = append(items, entry)
		}
	}

	if includeAllAgents || agentFilter != "" {
		for i := range cat.Workspaces {
			ws := &cat.Workspaces[i]
			if agentFilter != "" && ws.Config.Slug != agentFilter {
				continue
			}
			provID := ws.Config.Provider.ID()
			if sourceFilter != "all" && provID != sourceFilter {
				continue
			}
			for j := range ws.Routines {
				rf := &ws.Routines[j]
				entry := map[string]any{
					"slug":       rf.Name,
					"scope":      "agent:" + string(ws.Config.Slug),
					"agent":      string(ws.Config.Slug),
					"source":     provID,
					"title":      rf.Name,
					"rel_path":   rf.RelPath,
					"sha256":     rf.SHA256,
					"flag_count": len(rf.Flags),
				}
				if len(rf.Flags) > 0 {
					entry["flags"] = formatRoutineFlags(rf.Flags)
				}
				items = append(items, entry)
			}
		}
	}

	return toolOK(map[string]any{
		"count":    len(items),
		"routines": items,
		"settings": ReadRoutineSettings(s.Sources.Knowledge),
	})
}

func (s *State) toolReadRoutine(args map[string]any) ToolOutcome {
	if err := checkAllowedRoutineArgs(args, "slug", "agent"); err != nil {
		return toolErr("invalid input", err.Error())
	}
	slugRaw, err := optionalStrArg(args, "slug")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	agentRaw, err := optionalStrArg(args, "agent")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	slugRaw = strings.TrimSpace(slugRaw)
	agentRaw = strings.TrimSpace(agentRaw)
	if slugRaw == "" {
		return toolErr("invalid input", "Routine slug is required.")
	}

	cat, catErr := s.Catalog()
	if catErr != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}

	if agentRaw != "" {
		return s.readAgentRoutine(cat, agentRaw, slugRaw)
	}
	return s.readGlobalRoutine(cat, slugRaw)
}

func (s *State) readAgentRoutine(cat *catalog.StoreCatalog, agentRaw, slugRaw string) ToolOutcome {
	agentSlug, err := kernel.NewSlug(agentRaw)
	if err != nil {
		return toolErr("invalid input", "Agent workspace slug must be lowercase a-z, 0-9, and single hyphens.")
	}
	if !validAgentRoutineSlug(slugRaw) {
		return toolErr("invalid input", "Invalid routine slug.")
	}

	var ws *coreagents.WorkspaceView
	for i := range cat.Workspaces {
		if cat.Workspaces[i].Config.Slug == agentSlug {
			cp := cat.Workspaces[i]
			ws = &cp
			break
		}
	}
	if ws == nil {
		return toolErr("not found", fmt.Sprintf("Agent workspace %q was not found.", agentSlug))
	}

	trimmedSlug := slugRaw
	if len(trimmedSlug) > 3 && strings.EqualFold(trimmedSlug[len(trimmedSlug)-3:], ".md") {
		trimmedSlug = trimmedSlug[:len(trimmedSlug)-3]
	}
	var matched *coreagents.WorkspaceFile
	for i := range ws.Routines {
		rf := &ws.Routines[i]
		if rf.Name == slugRaw || rf.Name == trimmedSlug || strings.EqualFold(rf.Name, trimmedSlug) {
			cp := *rf
			matched = &cp
			break
		}
	}
	if matched == nil {
		return toolErr("not found", fmt.Sprintf("Routine %q was not found in agent workspace %q.", slugRaw, agentSlug))
	}

	body := string(matched.Body.Raw())
	if _, hasSecret := secret.FirstLine(body); hasSecret {
		return toolErr("secret detected", "Routine content appears to contain a secret and is withheld.")
	}

	resp := map[string]any{
		"slug":       matched.Name,
		"scope":      "agent:" + string(agentSlug),
		"agent":      string(agentSlug),
		"source":     ws.Config.Provider.ID(),
		"rel_path":   matched.RelPath,
		"sha256":     matched.SHA256,
		"content":    body,
		"flag_count": len(matched.Flags),
	}
	if len(matched.Flags) > 0 {
		resp["flags"] = formatRoutineFlags(matched.Flags)
	}
	return toolOK(resp)
}

func (s *State) readGlobalRoutine(cat *catalog.StoreCatalog, slugRaw string) ToolOutcome {
	slug, err := kernel.NewSlug(slugRaw)
	if err != nil {
		return toolErr("invalid input", "Routine slug must be lowercase a-z, 0-9, and single hyphens.")
	}

	var rv *coreroutines.RoutineView
	for i := range cat.Routines {
		if cat.Routines[i].Config.Slug == slug {
			cp := cat.Routines[i]
			rv = &cp
			break
		}
	}
	if rv == nil {
		return toolErr("not found", fmt.Sprintf("Routine %q was not found.", slug))
	}

	// Defense-in-depth: validate and format config before returning so an
	// in-memory catalog entry can never leak secret-bearing config fields.
	if err := rv.Config.Validate(); err != nil {
		return toolErr("secret detected", "Routine routine.toml appears invalid or secret-bearing and is withheld.")
	}
	if _, err := coreroutines.FormatRoutineConfig(rv.Config); err != nil {
		return toolErr("secret detected", "Routine routine.toml appears to contain a secret and is withheld.")
	}

	promptText := ""
	promptSHA := ""
	var promptFlags []scan.Flag
	if rv.Prompt != nil {
		promptText = string(rv.Prompt.Body.Raw())
		promptSHA = rv.Prompt.SHA256
		promptFlags = rv.Prompt.Flags
	}
	if _, hasSecret := secret.FirstLine(promptText); hasSecret {
		return toolErr("secret detected", "Routine PROMPT.md appears to contain a secret and is withheld.")
	}

	resp := map[string]any{
		"slug":          string(rv.Config.Slug),
		"scope":         "global",
		"source":        rv.Config.Source.ID(),
		"config":        rv.Config,
		"config_sha256": rv.ConfigSHA256,
		"prompt": map[string]any{
			"rel_path": coreroutines.PromptFile,
			"sha256":   promptSHA,
			"content":  promptText,
			"flags":    formatRoutineFlags(promptFlags),
		},
		"flag_count": len(rv.Flags),
	}

	if rv.GateScript != nil {
		gateText := string(rv.GateScript.Body.Raw())
		if _, hasSecret := secret.FirstLine(gateText); hasSecret {
			return toolErr("secret detected", "Routine gate.sh appears to contain a secret and is withheld.")
		}
		resp["gate_script"] = map[string]any{
			"rel_path":              coreroutines.GateScriptFile,
			"executable":            false,
			"non_executable_backup": true,
			"mode":                  "0644",
			"notice":                gateScriptBackupNotice,
			"sha256":                rv.GateScript.SHA256,
			"content":               gateText,
			"flags":                 formatRoutineFlags(rv.GateScript.Flags),
		}
	}

	if len(rv.Flags) > 0 {
		resp["flags"] = formatRoutineFlags(rv.Flags)
	}
	syncIdx := s.routineSyncIndex()
	if st, ok := syncIdx[rv.Config.Slug]; ok {
		resp["sync_state"] = st
	}
	return toolOK(resp)
}
