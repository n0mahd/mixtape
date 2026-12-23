package hubapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	maxMCPSkillFiles        = 50
	maxMCPHookFiles         = 20
	maxMCPEditSummaryChars  = 500
	maxMCPFileBytes         = 256 * 1024
	maxMCPArtifactReadBytes = 1 << 20
)

// DispatchCoreMCPTool dispatches any of the 46 built-in Core MCP tools.
func (s *State) DispatchCoreMCPTool(ctx context.Context, machine, name string, args map[string]any) ToolOutcome {
	agent := AgentActor(machine)
	switch name {
	case "mixtape_status":
		return s.toolMixtapeStatus()
	case "list_skills":
		return s.toolListSkills(args)
	case "read_skill":
		return s.toolReadSkill(args)
	case "list_hooks":
		return s.toolListHooks(args)
	case "read_hook":
		return s.toolReadHook(args)
	case "list_instructions":
		return s.toolListInstructions(args)
	case "read_instruction":
		return s.toolReadInstruction(args)
	case "list_memory":
		return s.toolListMemory(args)
	case "read_memory":
		return s.toolReadMemory(args)
	case "list_mcp_servers":
		return s.toolListMCPServers()
	case "list_machines":
		return s.toolListMachines()
	case "list_agent_workspaces":
		return s.toolListAgentWorkspaces(args)
	case "read_agent_workspace":
		return s.toolReadAgentWorkspace(args)
	case "list_discovered_agents":
		return s.toolListDiscoveredAgents(args)
	case "preview_agent_migration":
		return s.toolPreviewAgentMigration(args)
	case "list_routines":
		return s.toolListRoutines(args)
	case "read_routine":
		return s.toolReadRoutine(args)
	case "list_review_items":
		return s.toolListReviewItems()
	case "bring_in":
		return s.toolBringIn(machine, args)
	case "upsert_skill":
		return s.toolUpsertSkill(machine, args)
	case "delete_skill":
		return s.wrapWriteTool(s.opDeleteSkill(agent, args))
	case "set_skill_placement":
		return s.wrapWriteTool(s.opSetSkillPlacement(agent, args))
	case "upsert_instruction":
		return s.wrapWriteTool(s.opUpsertInstruction(agent, args))
	case "upsert_memory":
		return s.wrapWriteTool(s.opUpsertMemory(agent, args))
	case "set_skill_agents":
		return s.wrapWriteTool(s.opSetSkillAgents(agent, args))
	case "add_skill_from_github":
		return s.wrapWriteTool(s.opAddSkillFromGitHub(ctx, agent, args))
	case "list_proposals":
		return s.toolListProposals()
	case "propose_edit":
		return s.toolProposeEdit(machine, args)
	case "propose_hook":
		return s.toolProposeHook(machine, args)
	case "request_secret_link":
		return s.toolRequestSecretLink(machine, args)
	case "list_artifacts":
		return s.toolListArtifacts(machine)
	case "read_artifact":
		return s.toolReadArtifact(machine, args)
	case "read_artifact_file":
		return s.toolReadArtifactFile(machine, args)
	case "publish_artifact":
		return s.toolPublishArtifact(machine, args)
	case "promote_artifact":
		return s.toolPromoteArtifact(machine, args)
	case "list_artifact_comments":
		return s.toolListArtifactComments(machine, args)
	case "reply_artifact_comment":
		return s.toolReplyArtifactComment(machine, args)
	case "list_subagents":
		return s.toolListSubagents()
	case "read_subagent":
		return s.toolReadSubagent(args)
	case "upsert_subagent":
		return s.wrapWriteTool(s.opUpsertSubagent(agent, args))
	case "delete_subagent":
		return s.wrapWriteTool(s.opDeleteSubagent(agent, args))
	case "board_status", "board_read_context", "board_actions", "board_reply", "board_workflow_action":
		return s.dispatchBoardMCPTool(name, args)
	default:
		return toolUnknown()
	}
}

// ---------------------------------------------------------------- Shared Arg & Validation Helpers

func strArg(args map[string]any, key string) string {
	v, ok := args[key].(string)
	if !ok {
		return ""
	}
	return v
}

func boolArg(args map[string]any, key string) (bool, bool) {
	v, ok := args[key].(bool)
	return v, ok
}

func intArg(args map[string]any, key string) (int64, bool) {
	switch v := args[key].(type) {
	case float64:
		return int64(v), true
	case int:
		return int64(v), true
	case int64:
		return v, true
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

func strSliceArg(args map[string]any, key string) ([]string, bool) {
	raw, exists := args[key]
	if !exists || raw == nil {
		return nil, false
	}
	items, ok := raw.([]any)
	if !ok {
		if ss, sok := raw.([]string); sok {
			return ss, true
		}
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, sok := it.(string)
		if !sok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

type skillFileArg struct {
	Path    string
	Content string
}

func skillFilesArg(args map[string]any) ([]skillFileArg, error) {
	raw, exists := args["files"]
	if !exists || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("`files` must be an array")
	}
	out := make([]skillFileArg, 0, len(items))
	for _, it := range items {
		obj, ook := it.(map[string]any)
		if !ook {
			return nil, errors.New("each entry in `files` must be an object with path and content")
		}
		p, pok := obj["path"].(string)
		c, cok := obj["content"].(string)
		if !pok || !cok {
			return nil, errors.New("each entry in `files` must have string path and content")
		}
		out = append(out, skillFileArg{Path: p, Content: c})
	}
	return out, nil
}

func (s *State) parseSkillHomeArg(raw string) (catalog.SkillHome, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "private") || strings.EqualFold(trimmed, "global") {
		return catalog.PrivateHome(), nil
	}
	if strings.EqualFold(trimmed, "public") {
		return catalog.PublicHome(), nil
	}
	slug, err := kernel.NewSlug(trimmed)
	if err != nil {
		return catalog.SkillHome{}, fmt.Errorf("unknown scope %q; use \"private\", \"public\", or a registered project name", trimmed)
	}
	if _, ok := projectRootFor(s.Sources, slug); !ok {
		return catalog.SkillHome{}, fmt.Errorf("project %q is not registered on this hub", trimmed)
	}
	return catalog.ProjectHome(slug), nil
}

func resolveMemoryRelPath(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("memory note name is required")
	}
	name = strings.TrimPrefix(name, "/")
	if !strings.HasPrefix(name, "memory/") {
		name = "memory/" + name
	}
	if !strings.HasSuffix(name, ".md") {
		name += ".md"
	}
	if !validAckRelPath(name) || !strings.HasPrefix(name, "memory/") {
		return "", fmt.Errorf("invalid memory note path %q", raw)
	}
	return name, nil
}

func checkAgentScan(actor Actor, label, text string) (string, string, bool) {
	if !actor.IsAgent() {
		return "", "", true
	}
	flags := scan.Scan(text, scan.FormatOf(label))
	if len(flags) == 0 {
		return "", "", true
	}
	f := flags[0]
	return "content flagged", fmt.Sprintf(
		"%s line %d: %s (%s). An agent can't write text the content scanner flags; the owner can make this change on the hub.",
		label, f.Line, f.Label, strings.TrimSuffix(f.Reason, "."),
	), false
}

type writeOpResult struct {
	outcome store.ChangeOutcome
	repo    string
	files   []string
}

type writeOpRefusal struct {
	reason  string
	message string
}

func (s *State) wrapWriteTool(res writeOpResult, ref *writeOpRefusal) ToolOutcome {
	if ref != nil {
		return toolErr(ref.reason, ref.message)
	}
	origin := ""
	if s.Writer != nil {
		origin = s.Writer.Origin
	}
	hubURL := "/"
	reviewURL := "/send/review"
	if origin != "" {
		hubURL = origin + "/"
		reviewURL = origin + "/send/review"
	}
	if !res.outcome.Committed {
		return toolOK(map[string]any{
			"committed":        false,
			"repo":             res.repo,
			"files":            res.files,
			"commit_sha":       nil,
			"sent_to_machines": false,
			"hub_url":          hubURL,
			"review_url":       reviewURL,
			"next_step":        "No files changed, so nothing new was committed.",
		})
	}
	syncing := s.Writer != nil && s.Writer.Delegation != nil && s.Writer.Delegation.IsActive(nowUnix())
	if syncing {
		NudgeSync(s)
	}
	nextStep := fmt.Sprintf("Committed to git on the hub. Background sync is paused, so it reaches machines once the owner resumes sync at %s/settings#sync.", origin)
	if syncing {
		nextStep = "Committed to git on the hub. Background sync sends it to the owner's machines; nothing else to do."
	}
	return toolOK(map[string]any{
		"committed":        true,
		"repo":             res.repo,
		"files":            res.files,
		"commit_sha":       res.outcome.SHA,
		"sent_to_machines": false,
		"syncing":          syncing,
		"hub_url":          hubURL,
		"review_url":       reviewURL,
		"next_step":        nextStep,
	})
}

func refusalFromChangeErr(err error) *writeOpRefusal {
	var ce *ChangeError
	if errors.As(err, &ce) {
		switch ce.Kind {
		case ChangeErrReadOnly:
			return &writeOpRefusal{reason: "read-only hub", message: "This hub is read-only."}
		case ChangeErrForbidden:
			return &writeOpRefusal{reason: "forbidden", message: "Not authorised."}
		case ChangeErrRefused:
			return &writeOpRefusal{reason: "refused", message: ce.Error()}
		default:
			return &writeOpRefusal{reason: "refused", message: ce.Error()}
		}
	}
	return &writeOpRefusal{reason: "refused", message: err.Error()}
}

// ---------------------------------------------------------------- Read Tools (19)

func (s *State) toolMixtapeStatus() ToolOutcome {
	snap, err := s.Snapshot()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	cat := snap.Catalog
	privSkills, pubSkills, projSkills := 0, 0, 0
	for _, sk := range cat.Skills {
		switch sk.Home.Kind {
		case catalog.SkillHomePrivate:
			privSkills++
		case catalog.SkillHomePublic:
			pubSkills++
		case catalog.SkillHomeProject:
			projSkills++
		}
	}
	storeMem := 0
	for _, m := range cat.Memory {
		if m.InStore() {
			storeMem++
		}
	}
	pairedCount := 0
	var latestUpdate *uint64
	origin := ""
	if s.Writer != nil {
		origin = s.Writer.Origin
		pairedCount = len(s.Writer.Clients.List())
		if nums := s.Writer.Releases.Numbers(); len(nums) > 0 {
			n := nums[len(nums)-1]
			latestUpdate = &n
		}
	}
	subEnabled := s.SubagentsEnabled()
	subCount := 0
	if subEnabled {
		subCount = len(store.ListSubagents(s.Sources.Knowledge))
	}
	return toolOK(map[string]any{
		"hub_name":          s.HubName,
		"hub_url":           origin,
		"latest_update":     latestUpdate,
		"artifacts_enabled": s.ArtifactsActive() != nil,
		"subagents_enabled": subEnabled,
		"counts": map[string]any{
			"skills": map[string]any{
				"total":   len(cat.Skills),
				"private": privSkills,
				"public":  pubSkills,
				"project": projSkills,
			},
			"instructions": len(cat.Instructions),
			"memory":       storeMem,
			"hooks":        len(cat.Hooks),
			"subagents":    subCount,
			"mcp_servers": map[string]any{
				"local":   len(cat.MCPServers),
				"gateway": len(cat.MCPGateway),
				"builtin": 1,
				"total":   len(cat.MCPServers) + len(cat.MCPGateway) + 1,
			},
			"paired_machines":  pairedCount,
			"agent_workspaces": len(cat.Workspaces),
			"problems":         len(cat.Problems),
		},
	})
}

func (s *State) toolListSkills(args map[string]any) ToolOutcome {
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	filter := strings.TrimSpace(strArg(args, "scope"))
	if filter == "" {
		filter = "all"
	}
	out := make([]map[string]any, 0, len(cat.Skills))
	for _, sk := range cat.Skills {
		match := false
		switch filter {
		case "all":
			match = true
		case "global":
			match = sk.Home.Scope().IsGlobal()
		case "private":
			match = sk.Home.Kind == catalog.SkillHomePrivate
		case "public":
			match = sk.Home.Kind == catalog.SkillHomePublic
		default:
			match = !sk.Home.Scope().IsGlobal() && string(sk.Home.Project) == filter
		}
		if !match {
			continue
		}
		pl := cat.Placements.Of(sk.Home, sk.Name)
		agentsOff := make([]string, 0, len(pl.Off))
		for _, k := range pl.Off {
			agentsOff = append(agentsOff, k.ID())
		}
		var onlyProjs any
		if pl.OnlyProjects != nil {
			ps := make([]string, 0, len(*pl.OnlyProjects))
			for _, p := range *pl.OnlyProjects {
				ps = append(ps, string(p))
			}
			onlyProjs = ps
		}
		out = append(out, map[string]any{
			"name":        string(sk.Name),
			"scope":       sk.Home.Key(),
			"is_global":   sk.Home.Scope().IsGlobal(),
			"description": sk.Description,
			"path":        sk.Path,
			"files":       sk.Files,
			"executables": sk.Executables,
			"requires":    sk.Requires,
			"placement": map[string]any{
				"agents_off":    agentsOff,
				"only_projects": onlyProjs,
				"machines_off":  pl.MachinesOff,
				"machines_on":   pl.MachinesOn,
			},
			"skipped": sk.Skipped,
		})
	}
	return toolOK(map[string]any{"count": len(out), "skills": out})
}

func (s *State) toolReadSkill(args map[string]any) ToolOutcome {
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return toolErr("invalid input", "Skill name must be a valid slug.")
	}
	home, err := s.parseSkillHomeArg(strArg(args, "scope"))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	file := strings.TrimSpace(strArg(args, "file"))
	if file == "" {
		file = "SKILL.md"
	}
	if cerr := store.CheckSkillFilePath(file); cerr != nil {
		return toolErr("invalid input", cerr.Error())
	}
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	var skill *catalog.Skill
	for _, sk := range cat.Skills {
		if sk.Home == home && sk.Name == slug {
			cp := sk
			skill = &cp
			break
		}
	}
	if skill == nil {
		return toolErr("not found", fmt.Sprintf("Skill %s was not found in scope %s.", slug, home.Key()))
	}
	root, folder, ok := store.LocateSkillFolder(s.Sources, home, string(slug))
	if !ok {
		return toolErr("not found", fmt.Sprintf("Skill %s folder is missing.", slug))
	}
	opened, err := store.ReadSkillFileText(root, folder, file)
	if err != nil {
		return toolErr("read error", err.Error())
	}
	return toolOK(map[string]any{
		"name":       string(slug),
		"scope":      home.Key(),
		"file":       file,
		"executable": opened.Executable,
		"content":    opened.Text,
		"files":      skill.Files,
	})
}

func (s *State) toolListHooks(args map[string]any) ToolOutcome {
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	filter := strings.TrimSpace(strArg(args, "scope"))
	if filter == "" {
		filter = "all"
	}
	out := make([]map[string]any, 0, len(cat.Hooks))
	for _, h := range cat.Hooks {
		match := filter == "all" || (filter == "global" && h.Scope.IsGlobal()) || (!h.Scope.IsGlobal() && string(h.Scope.Project) == filter)
		if !match {
			continue
		}
		var harnesses any
		if len(h.Manifest.Harnesses) > 0 {
			hs := make([]string, 0, len(h.Manifest.Harnesses))
			for _, k := range h.Manifest.Harnesses {
				hs = append(hs, k.ID())
			}
			harnesses = hs
		}
		entry := map[string]any{
			"name":           string(h.Name),
			"scope":          scopeKey(h.Scope),
			"description":    h.Manifest.Description,
			"mode":           h.Manifest.EffectiveMode().ID(),
			"matcher":        h.Manifest.Matcher,
			"run":            h.Manifest.Run,
			"timeout":        h.Manifest.Timeout,
			"harnesses":      harnesses,
			"machines":       h.Manifest.Machines,
			"enabled":        h.Manifest.Enabled,
			"script_present": h.ScriptPresent,
			"path":           h.Path,
		}
		if h.Manifest.IsCustom() {
			evIDs := make([]string, len(h.Manifest.Events))
			for i, ev := range h.Manifest.Events {
				evIDs[i] = ev.ID()
			}
			entry["events"] = evIDs
		} else {
			entry["event"] = h.Manifest.Event.ID()
		}
		out = append(out, entry)
	}
	return toolOK(map[string]any{"count": len(out), "hooks": out})
}

func (s *State) toolReadHook(args map[string]any) ToolOutcome {
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return toolErr("invalid input", "Hook name must be a valid slug.")
	}
	scopeRaw := strings.TrimSpace(strArg(args, "scope"))
	sc := kernel.GlobalScope()
	root := s.Sources.Knowledge
	hooksDir := store.HooksDir
	if scopeRaw != "" && !strings.EqualFold(scopeRaw, "global") {
		ps, perr := kernel.NewSlug(scopeRaw)
		if perr != nil {
			return toolErr("invalid input", "Hook scope must be \"global\" or a project slug.")
		}
		pr, ok := projectRootFor(s.Sources, ps)
		if !ok {
			return toolErr("not found", fmt.Sprintf("Project %q is not registered on this hub.", scopeRaw))
		}
		sc = kernel.ProjectScope(ps)
		root = pr
		hooksDir = ".agents/hooks"
	}
	loaded, err := store.ReadHookIn(root, hooksDir, slug)
	if err != nil {
		return toolErr("not found", fmt.Sprintf("Hook %s was not found in scope %s.", slug, scopeKey(sc)))
	}
	res := map[string]any{
		"name":      string(slug),
		"scope":     scopeKey(sc),
		"mode":      loaded.Manifest.EffectiveMode().ID(),
		"enabled":   loaded.Manifest.Enabled,
		"hook_toml": loaded.ManifestText,
		"run_sh":    loaded.Script,
		"run":       loaded.Manifest.Run,
	}
	if loaded.Manifest.IsCustom() {
		evIDs := make([]string, len(loaded.Manifest.Events))
		for i, ev := range loaded.Manifest.Events {
			evIDs[i] = ev.ID()
		}
		res["events"] = evIDs
	} else {
		res["event"] = loaded.Manifest.Event.ID()
	}
	return toolOK(res)
}

func (s *State) toolListInstructions(args map[string]any) ToolOutcome {
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	filter := strings.TrimSpace(strArg(args, "scope"))
	if filter == "" {
		filter = "all"
	}
	out := make([]map[string]any, 0, len(cat.Instructions))
	for _, inst := range cat.Instructions {
		match := filter == "all" || (filter == "global" && inst.Scope.IsGlobal()) || (!inst.Scope.IsGlobal() && string(inst.Scope.Project) == filter)
		if !match {
			continue
		}
		out = append(out, map[string]any{
			"scope": scopeKey(inst.Scope),
			"file":  inst.FileName,
			"path":  inst.Path,
			"bytes": len(inst.Body.Raw()),
		})
	}
	return toolOK(map[string]any{"count": len(out), "instructions": out})
}

func (s *State) toolReadInstruction(args map[string]any) ToolOutcome {
	scopeRaw := strings.TrimSpace(strArg(args, "scope"))
	file := strings.TrimSpace(strArg(args, "file"))
	if file == "" {
		file = "AGENTS.md"
	}
	sc := kernel.GlobalScope()
	if scopeRaw != "" && !strings.EqualFold(scopeRaw, "global") {
		ps, err := kernel.NewSlug(scopeRaw)
		if err != nil {
			return toolErr("invalid input", "Scope must be \"global\" or a registered project slug.")
		}
		if _, ok := projectRootFor(s.Sources, ps); !ok {
			return toolErr("not found", fmt.Sprintf("Project %q is not registered on this hub.", scopeRaw))
		}
		sc = kernel.ProjectScope(ps)
	}
	if sc.IsGlobal() && file != "AGENTS.md" {
		return toolErr("invalid input", "Global instructions only support AGENTS.md.")
	}
	if file != "AGENTS.md" && file != "CLAUDE.md" {
		return toolErr("invalid input", "Instruction file must be AGENTS.md or CLAUDE.md.")
	}
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	for _, inst := range cat.Instructions {
		if inst.Scope == sc && inst.FileName == file {
			return toolOK(map[string]any{
				"scope":   scopeKey(sc),
				"file":    file,
				"path":    inst.Path,
				"content": string(inst.Body.Raw()),
			})
		}
	}
	return toolErr("not found", fmt.Sprintf("%s was not found in scope %s.", file, scopeKey(sc)))
}

func (s *State) toolListMemory(args map[string]any) ToolOutcome {
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	kindFilter := strings.ToLower(strings.TrimSpace(strArg(args, "kind")))
	hostFilter := strings.ToLower(strings.TrimSpace(strArg(args, "host")))
	queryFilter := strings.ToLower(strings.TrimSpace(strArg(args, "query")))
	out := make([]map[string]any, 0)
	for _, m := range cat.Memory {
		if !m.InStore() {
			continue
		}
		kindLabel := ""
		if m.Kind != nil {
			kindLabel = m.Kind.Label()
		}
		if kindFilter != "" && strings.ToLower(kindLabel) != kindFilter {
			continue
		}
		if hostFilter != "" && strings.ToLower(m.Host) != hostFilter {
			continue
		}
		if queryFilter != "" {
			if !strings.Contains(strings.ToLower(m.Name), queryFilter) &&
				!strings.Contains(strings.ToLower(m.Description), queryFilter) {
				continue
			}
		}
		out = append(out, map[string]any{
			"name":        m.Name,
			"file":        m.File,
			"scope":       scopeKey(m.Scope),
			"type":        m.Kind,
			"host":        m.Host,
			"description": m.Description,
		})
	}
	return toolOK(map[string]any{"count": len(out), "notes": out})
}

func (s *State) toolReadMemory(args map[string]any) ToolOutcome {
	name := strings.TrimSpace(strArg(args, "name"))
	if name == "" {
		return toolErr("invalid input", "Memory note name is required.")
	}
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	var matched *catalog.MemoryPage
	for _, m := range cat.Memory {
		if !m.InStore() {
			continue
		}
		if m.Name == name || m.File == name || m.File == "memory/"+name || m.File == "memory/"+name+".md" {
			cp := m
			matched = &cp
			break
		}
	}
	if matched == nil {
		return toolErr("not found", fmt.Sprintf("Memory note %q was not found.", name))
	}
	raw, err := store.ReadSkillViewFile(s.Sources.Knowledge, ".", matched.File, 1<<20)
	if err != nil {
		return toolErr("read error", err.Error())
	}
	return toolOK(map[string]any{
		"name":    matched.Name,
		"file":    matched.File,
		"scope":   scopeKey(matched.Scope),
		"content": string(raw),
	})
}

func (s *State) toolListMCPServers() ToolOutcome {
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	var keyNames []string
	if s.Gateway != nil && s.Gateway.Keystore() != nil {
		listed, lerr := s.Gateway.Keystore().List()
		if lerr == nil {
			keyNames = listed
		}
	}
	if keyNames == nil {
		keyNames = []string{}
	}
	local := make([]map[string]any, 0, len(cat.MCPServers))
	for _, sv := range cat.MCPServers {
		local = append(local, map[string]any{
			"name":    string(sv.Name),
			"command": sv.Command,
		})
	}
	gwServers := make([]map[string]any, 0, len(cat.MCPGateway))
	for _, sv := range cat.MCPGateway {
		kindName := "remote"
		if _, isHub := sv.Kind.(catalog.GatewayHub); isHub {
			kindName = "hub"
		}
		gwServers = append(gwServers, map[string]any{
			"name": string(sv.Name),
			"kind": kindName,
		})
	}
	return toolOK(map[string]any{
		"builtin":       gateway.BuiltinServer,
		"gateway_mode":  cat.MCPGatewayMode,
		"local_servers": local,
		"gateway":       gwServers,
		"keys":          keyNames,
	})
}

func (s *State) toolListMachines() ToolOutcome {
	var clients []Client
	if s.Writer != nil {
		clients = s.Writer.Clients.List()
	}
	out := make([]map[string]any, 0, len(clients))
	for _, cl := range clients {
		var rel *uint64
		var probs []string
		if cl.Report != nil {
			rel = cl.Report.Release
			probs = cl.Report.Problems
		}
		if probs == nil {
			probs = []string{}
		}
		gwState := "none"
		if s.Gateway != nil {
			if held, ok := s.Gateway.Tokens.Held(cl.ID); ok {
				gwState = held.Header()
			}
		}
		out = append(out, map[string]any{
			"id":              cl.ID,
			"machine":         cl.Machine,
			"user":            cl.User,
			"paired":          cl.Paired,
			"last_seen":       cl.LastSeen,
			"applied_release": rel,
			"gateway_token":   gwState,
			"problems":        probs,
		})
	}
	return toolOK(map[string]any{
		"hub":      s.HubName,
		"tracked":  s.KnownMachines(),
		"count":    len(out),
		"machines": out,
	})
}

func (s *State) reviewGlobalSkillNames(cat *catalog.StoreCatalog) map[string]struct{} {
	out := map[string]struct{}{}
	if cat == nil {
		return out
	}
	for _, sk := range cat.Skills {
		if sk.Home.Scope().IsGlobal() {
			out[string(sk.Name)] = struct{}{}
		}
	}
	return out
}

func (s *State) reviewMixtapeMCPNames(cat *catalog.StoreCatalog) map[string]struct{} {
	out := map[string]struct{}{}
	if cat == nil {
		return out
	}
	for _, sv := range cat.MCPServers {
		out[string(sv.Name)] = struct{}{}
	}
	for _, sv := range cat.MCPGateway {
		out[string(sv.Name)] = struct{}{}
	}
	return out
}

func outsideMCPServerInput(copies []store.OutsideServer) (store.ServerInput, string) {
	if len(copies) == 0 {
		return store.ServerInput{}, "It is gone."
	}
	for _, c := range copies {
		if c.KeyHeld || len(c.SecretKeys) > 0 {
			return store.ServerInput{}, "Its config holds a key, so only the owner can import it into the hub's Secrets."
		}
	}
	first := copies[0]
	for _, next := range copies[1:] {
		if next.Remote != first.Remote || next.Command != first.Command || next.URL != first.URL ||
			!slices.Equal(next.Args, first.Args) || !equalStringMap(next.Env, first.Env) {
			return store.ServerInput{}, "Its copies in different agents differ, so the owner picks one on the hub's MCP page."
		}
	}
	slug := store.SuggestMCPSlug(first.Name)
	in := store.ServerInput{
		Name: slug,
	}
	if first.Remote || first.HasURL {
		in.Kind = catalog.MCPKindRemote
		in.URL = first.URL
	} else {
		in.Kind = catalog.MCPKindLocal
		in.Command = first.Command
		in.Args = slices.Clone(first.Args)
		if len(first.Env) > 0 {
			in.Env = make(map[string]string, len(first.Env))
			for k, v := range first.Env {
				in.Env[k] = v
			}
		}
	}
	if err := store.CheckMCPServer(in); err != nil {
		return store.ServerInput{}, err.Error()
	}
	return in, ""
}

func equalStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func noteSlugFromFile(fileName string) string {
	stem := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(stem) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "note"
	}
	return res
}

func (s *State) toolListReviewItems() ToolOutcome {
	snap, err := s.Snapshot()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	items := make([]map[string]any, 0)
	for _, p := range snap.Catalog.Problems {
		items = append(items, map[string]any{
			"id":    "problem:" + p.Path,
			"kind":  "problem",
			"where": p.Path,
			"fix":   "owner",
			"how":   p.Message,
		})
	}

	globalSkills := s.reviewGlobalSkillNames(snap.Catalog)
	for _, sk := range snap.Outside.Skills {
		if sk.Kept {
			continue
		}
		fix := "bring_in"
		how := "bring_in copies it into Global; mxtp links it into every agent on every machine."
		var id any = "skill:" + sk.Name
		if sk.Blocked != "" {
			fix = "owner"
			how = sk.Blocked
			id = nil
		} else if sk.Origin.Kind != store.OriginOwnFolder {
			fix = "owner"
			how = "Skill is linked from outside Mixtape; owner reviews on /skills#outside."
			id = nil
		} else if _, exists := globalSkills[sk.Name]; exists {
			fix = "owner"
			how = "Mixtape has a skill of that name already; the owner compares the two."
			id = nil
		}
		items = append(items, map[string]any{
			"id":    id,
			"kind":  "outside_skill",
			"name":  sk.Name,
			"fix":   fix,
			"where": sk.Shown,
			"how":   how,
		})
	}

	seenInstrID := map[string]struct{}{}
	for _, oi := range snap.Outside.Instructions {
		if oi.Kept {
			continue
		}
		instrID := "instruction:" + oi.Kind.ID()
		if _, dup := seenInstrID[instrID]; dup {
			instrID = "instruction:" + oi.Key
		}
		seenInstrID[instrID] = struct{}{}
		fix := "bring_in"
		how := "bring_in merges it into Global AGENTS.md so every agent on every machine reads it."
		var id any = instrID
		if oi.HasSecret {
			fix = "owner"
			how = "Holds what looks like a secret; secrets never go in git. Remove the secret first."
			id = nil
		} else if oi.Blocked != "" {
			fix = "owner"
			how = oi.Blocked
			id = nil
		} else if text, rerr := store.ReadOutsideInstructionOwnText(s.Sources, oi.Path); rerr != nil {
			fix = "owner"
			how = rerr.Error()
			id = nil
		} else if _, msg, ok := checkAgentScan(AgentActor(s.HubName), oi.Shown, text); !ok {
			fix = "owner"
			how = msg
			id = nil
		}
		items = append(items, map[string]any{
			"id":    id,
			"kind":  "outside_instruction",
			"name":  oi.Kind.ID(),
			"agent": oi.Kind.ID(),
			"fix":   fix,
			"where": oi.Shown,
			"how":   how,
		})
	}

	for _, pn := range snap.Outside.ProjectNotes {
		if pn.Kept {
			continue
		}
		for _, file := range pn.Files {
			rel := filepath.ToSlash(filepath.Join("memory", "projects", pn.Project, file))
			if _, serr := os.Lstat(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel))); serr == nil {
				continue
			}
			fix := "bring_in"
			how := "bring_in copies it into the project's memory in Mixtape."
			var id any = fmt.Sprintf("note:%s/%s", pn.Project, file)
			if text, rerr := store.ReadStrayNote(s.Sources.Home, pn.Dir, file); rerr != nil {
				fix = "owner"
				how = rerr.Error()
				id = nil
			} else if nerr := NoSecret(file, text); nerr != nil {
				fix = "owner"
				how = nerr.Error()
				id = nil
			} else if _, msg, ok := checkAgentScan(AgentActor(s.HubName), file, text); !ok {
				fix = "owner"
				how = msg
				id = nil
			}
			items = append(items, map[string]any{
				"id":      id,
				"kind":    "outside_memory",
				"name":    file,
				"project": pn.Project,
				"fix":     fix,
				"where":   pn.Shown,
				"how":     how,
			})
		}
	}

	for _, sn := range snap.Outside.StrayNotes {
		if sn.Kept {
			continue
		}
		for _, file := range sn.Files {
			slug := noteSlugFromFile(file)
			rel := "memory/" + slug + ".md"
			fix := "bring_in"
			how := fmt.Sprintf("bring_in copies it into Global %s.", rel)
			var id any = fmt.Sprintf("stray-note:%s/%s", sn.Key, file)
			if _, serr := os.Lstat(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel))); serr == nil {
				fix = "owner"
				how = fmt.Sprintf("Mixtape already has Global %s; the owner compares them.", rel)
				id = nil
			} else if text, rerr := store.ReadStrayNote(s.Sources.Home, sn.Dir, file); rerr != nil {
				fix = "owner"
				how = rerr.Error()
				id = nil
			} else if nerr := NoSecret(file, text); nerr != nil {
				fix = "owner"
				how = nerr.Error()
				id = nil
			} else if _, msg, ok := checkAgentScan(AgentActor(s.HubName), file, text); !ok {
				fix = "owner"
				how = msg
				id = nil
			}
			items = append(items, map[string]any{
				"id":    id,
				"kind":  "outside_memory",
				"name":  file,
				"fix":   fix,
				"where": sn.Shown,
				"how":   how,
			})
		}
	}

	for _, hk := range snap.Outside.Hooks {
		if hk.Kept {
			continue
		}
		items = append(items, map[string]any{
			"id":    "hook:" + hk.Name,
			"kind":  "outside_hook",
			"name":  hk.Name,
			"fix":   "bring_in",
			"where": hk.Config,
		})
	}

	for _, sa := range snap.Outside.Subagents {
		if sa.Kept || sa.State.Kind == store.SubagentStateSame {
			continue
		}
		fix := "bring_in"
		how := "bring_in copies it into Mixtape for every agent that has subagents."
		var id any = "subagent:" + sa.Name
		switch sa.State.Kind {
		case store.SubagentStateNew:
			if sa.HasSecret {
				fix = "owner"
				how = "Holds what looks like a secret; secrets never go in git."
				id = nil
			} else if text, rerr := store.OutsideSubagentText(sa); rerr != nil {
				fix = "owner"
				how = rerr.Error()
				id = nil
			} else if _, msg, ok := checkAgentScan(AgentActor(s.HubName), sa.Shown, text); !ok {
				fix = "owner"
				how = msg
				id = nil
			}
		case store.SubagentStateDiffers:
			fix = "owner"
			how = "Mixtape has a subagent of that name with other text; the owner compares them."
			id = nil
		case store.SubagentStateSame, store.SubagentStateBlocked:
			fix = "owner"
			how = sa.State.Reason
			id = nil
		default:
			fix = "owner"
			how = sa.State.Reason
			id = nil
		}
		items = append(items, map[string]any{
			"id":    id,
			"kind":  "outside_subagent",
			"name":  sa.Name,
			"fix":   fix,
			"where": sa.Shown,
			"how":   how,
		})
	}

	mixtapeMCP := s.reviewMixtapeMCPNames(snap.Catalog)
	mcpByName := map[string][]store.OutsideServer{}
	var mcpNames []string
	for _, o := range snap.Outside.MCP {
		if o.Kept {
			continue
		}
		if _, exists := mixtapeMCP[o.Name]; exists {
			continue
		}
		if _, seen := mcpByName[o.Name]; !seen {
			mcpNames = append(mcpNames, o.Name)
		}
		mcpByName[o.Name] = append(mcpByName[o.Name], o)
	}
	sort.Strings(mcpNames)
	for _, name := range mcpNames {
		copies := mcpByName[name]
		_, errWhy := outsideMCPServerInput(copies)
		fix := "bring_in"
		how := "bring_in adds it to mcp.toml; every machine's agents get it."
		var id any = "mcp:" + name
		if errWhy != "" {
			fix = "owner"
			how = errWhy
			id = nil
		}
		items = append(items, map[string]any{
			"id":    id,
			"kind":  "outside_mcp",
			"name":  name,
			"fix":   fix,
			"where": copies[0].File,
			"how":   how,
		})
	}

	if s.Writer != nil {
		for _, prop := range s.Writer.Proposals.Waiting() {
			items = append(items, map[string]any{
				"id":      "proposal:" + prop.ID,
				"kind":    "proposal",
				"name":    prop.Proposal.Name,
				"machine": prop.Machine,
				"fix":     "owner",
				"how":     "/proposals",
			})
		}
	}
	return toolOK(map[string]any{
		"count": len(items),
		"items": items,
	})
}

func (s *State) toolListProposals() ToolOutcome {
	if s.Writer == nil {
		return toolOK(map[string]any{"count": 0, "proposals": []any{}})
	}
	waiting := s.Writer.Proposals.Waiting()
	rows := make([]map[string]any, 0, len(waiting))
	for _, p := range waiting {
		rows = append(rows, map[string]any{
			"id":             p.ID,
			"kind":           p.Proposal.Kind,
			"name":           p.Proposal.Name,
			"machine":        p.Machine,
			"user":           p.User,
			"agent_proposed": p.IsAgent(),
			"received_at":    p.ReceivedAt,
			"summary":        p.Summary,
			"found":          p.Proposal.Found,
		})
	}
	return toolOK(map[string]any{"count": len(rows), "proposals": rows})
}

func (s *State) toolListSubagents() ToolOutcome {
	if !s.SubagentsEnabled() {
		return toolErr("subagents off", "Subagents is off on this hub; the owner can turn it on in Settings.")
	}
	list := store.ListSubagents(s.Sources.Knowledge)
	rows := make([]map[string]any, 0, len(list))
	for _, sa := range list {
		desc := ""
		if sa.Header != nil {
			desc = sa.Header.Description
		}
		rows = append(rows, map[string]any{
			"name":        sa.Name,
			"description": desc,
			"path":        sa.File,
			"problem":     sa.Problem,
		})
	}
	return toolOK(map[string]any{"count": len(rows), "subagents": rows})
}

func (s *State) toolReadSubagent(args map[string]any) ToolOutcome {
	if !s.SubagentsEnabled() {
		return toolErr("subagents off", "Subagents is off on this hub; the owner can turn it on in Settings.")
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return toolErr("invalid input", "Subagent name must be a valid slug.")
	}
	text, err := store.ReadSubagent(s.Sources.Knowledge, slug)
	if err != nil {
		return toolErr("not found", fmt.Sprintf("Subagent %s was not found.", slug))
	}
	return toolOK(map[string]any{
		"name":    string(slug),
		"path":    store.SubagentRel(slug),
		"content": text,
	})
}

// ---------------------------------------------------------------- Write & Proposal Tools (16)

func (s *State) opUpsertSkill(actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Skill name must be lowercase a-z, 0-9 and single hyphens."}
	}
	if string(slug) == harness.ClaudePluginName {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("The skill name %q is reserved for Mixtape's MCP plugin.", harness.ClaudePluginName)}
	}
	home, err := s.parseSkillHomeArg(strArg(args, "scope"))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	if home.Kind == catalog.SkillHomePublic {
		return writeOpResult{}, &writeOpRefusal{reason: "refused", message: "Public skills are managed by hand after a privacy check; upsert into \"private\" or a project scope instead."}
	}
	contentRaw, hasContent := args["content"].(string)
	if !hasContent {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid arguments", message: "`content` is required."}
	}
	skillMD, err := catalog.PrepareEdit(contentRaw, true)
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Invalid SKILL.md: %v.", err)}
	}
	if serr := store.CheckSkillFileText("SKILL.md", skillMD); serr != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: serr.Error()}
	}
	if serr := NoSecret("SKILL.md", skillMD); serr != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "secret detected", message: serr.Error()}
	}
	if reason, msg, ok := checkAgentScan(actor, "SKILL.md", skillMD); !ok {
		return writeOpResult{}, &writeOpRefusal{reason: reason, message: msg}
	}

	extraArgs, err := skillFilesArg(args)
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid arguments", message: err.Error()}
	}
	if len(extraArgs) > maxMCPSkillFiles {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("At most %d supporting files can be written at once.", maxMCPSkillFiles)}
	}
	seen := map[string]struct{}{}
	extraPrepared := make([]skillFileArg, 0, len(extraArgs))
	for _, f := range extraArgs {
		rel := strings.TrimSpace(f.Path)
		if rel == "SKILL.md" {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Pass SKILL.md in `content`, not in `files`."}
		}
		if err := store.CheckSkillFilePath(rel); err != nil {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
		}
		if harness.StartsByItself(strings.Split(rel, "/")) {
			return writeOpResult{}, &writeOpRefusal{reason: "refused", message: fmt.Sprintf("%s is a file an agent would start by itself, so Mixtape refuses to write it inside a skill.", rel)}
		}
		if _, dup := seen[strings.ToLower(rel)]; dup {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Duplicate file path %q.", rel)}
		}
		seen[strings.ToLower(rel)] = struct{}{}
		text, perr := catalog.PrepareEdit(f.Content, false)
		if perr != nil {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Invalid content for %s: %v.", rel, perr)}
		}
		if err := store.CheckSkillFileText(rel, text); err != nil {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
		}
		if err := NoSecret(rel, text); err != nil {
			return writeOpResult{}, &writeOpRefusal{reason: "secret detected", message: err.Error()}
		}
		if reason, msg, ok := checkAgentScan(actor, rel, text); !ok {
			return writeOpResult{}, &writeOpRefusal{reason: reason, message: msg}
		}
		extraPrepared = append(extraPrepared, skillFileArg{Path: rel, Content: text})
	}

	var (
		repoKind catalog.RepoKind
		root     string
		folder   string
		repoName string
	)
	if home.Kind == catalog.SkillHomePrivate {
		repoKind = catalog.RepoKnowledge{}
		root = s.Sources.Knowledge
		folder = "skills/" + string(slug)
		repoName = "knowledge"
	} else {
		p := home.Project
		pr, ok := projectRootFor(s.Sources, p)
		if !ok {
			return writeOpResult{}, &writeOpRefusal{reason: "not found", message: "That project isn't registered."}
		}
		repoKind = catalog.RepoProject{Slug: p}
		root = pr
		folder = ".agents/skills/" + string(slug)
		repoName = "project:" + string(p)
	}

	writtenPaths := []string{folder + "/SKILL.md"}
	for _, f := range extraPrepared {
		writtenPaths = append(writtenPaths, folder+"/"+f.Path)
	}
	msg := fmt.Sprintf("Create skill %s via MCP", slug)
	if _, serr := os.Stat(filepath.Join(root, filepath.FromSlash(folder))); serr == nil {
		msg = fmt.Sprintf("Update skill %s via MCP", slug)
	}
	repos := []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{folder},
		Message: msg,
	}}
	outcome, cerr := CommitAs(s, actor, repos, func() error {
		if err := store.WriteFileMode(root, folder+"/SKILL.md", []byte(skillMD), false); err != nil {
			return err
		}
		for _, f := range extraPrepared {
			// Agents never set or keep execute bits.
			if err := store.WriteFileMode(root, folder+"/"+f.Path, []byte(f.Content), false); err != nil {
				return err
			}
		}
		return store.InstallableFolder(filepath.Join(root, filepath.FromSlash(folder)), "SKILL.md", root)
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	return writeOpResult{outcome: outcome, repo: repoName, files: writtenPaths}, nil
}

// toolUpsertSkill handles `upsert_skill`, enforcing Decision 0109's clean
// Markdown-only boundary and 3-way Dreaming scopes when `automated: true`.
func (s *State) toolUpsertSkill(machine string, args map[string]any) ToolOutcome {
	automated, _ := boolArg(args, "automated")
	agent := AgentActor(machine)
	if !automated {
		return s.wrapWriteTool(s.opUpsertSkill(agent, args))
	}
	if s.Writer == nil {
		return toolErr("read-only hub", "This hub is read-only.")
	}
	cfg := ReadDreamConfig(s.Sources.Knowledge)
	mode := cfg.EffectiveMode(dream.ScopeSkills)
	if mode == dream.ScopeOff {
		return toolErr("dream scope off", "Dreaming Skills scope is Off; refusing automated skill write.")
	}
	if mode == dream.ScopeSuggest {
		return s.stageSkillAsProposal(machine, args, []string{"Dreaming Skills scope is Suggest; staged for owner review."})
	}

	contentRaw := strArg(args, "content")
	skillMD, err := catalog.PrepareEdit(contentRaw, true)
	if err != nil {
		return toolErr("invalid input", fmt.Sprintf("Invalid SKILL.md: %v.", err))
	}
	extraArgs, err := skillFilesArg(args)
	if err != nil {
		return toolErr("invalid arguments", err.Error())
	}
	candidates := []dream.SkillAutoApplyFile{{
		Path:           "SKILL.md",
		Text:           skillMD,
		Executable:     false,
		StartsByItself: false,
	}}
	for _, f := range extraArgs {
		rel := strings.TrimSpace(f.Path)
		text, perr := catalog.PrepareEdit(f.Content, false)
		if perr != nil {
			return toolErr("invalid input", fmt.Sprintf("Invalid content for %s: %v.", rel, perr))
		}
		candidates = append(candidates, dream.SkillAutoApplyFile{
			Path:           rel,
			Text:           text,
			Executable:     false,
			StartsByItself: harness.StartsByItself(strings.Split(rel, "/")),
		})
	}
	home, herr := s.parseSkillHomeArg(strArg(args, "scope"))
	if herr != nil {
		return toolErr("invalid input", herr.Error())
	}
	blocks := dream.CheckSkillAutoApply(candidates)
	if len(blocks) == 0 && home.Kind != catalog.SkillHomePublic {
		return s.wrapWriteTool(s.opUpsertSkill(agent, args))
	}
	var reasons []string
	if home.Kind == catalog.SkillHomePublic {
		reasons = append(reasons, "Public skills always wait for owner review before committing.")
	}
	for _, b := range blocks {
		if b.IsHardRefusal() {
			reason := "refused"
			if _, isSec := b.(dream.BlockSecret); isSec {
				reason = "secret detected"
			}
			return toolErr(reason, b.Summary())
		}
		reasons = append(reasons, b.Summary())
	}
	return s.stageSkillAsProposal(machine, args, reasons)
}

func (s *State) stageSkillAsProposal(machine string, args map[string]any, blockReasons []string) ToolOutcome {
	summary := strings.TrimSpace(strArg(args, "summary"))
	if summary == "" {
		summary = fmt.Sprintf("Suggested update to skill %s (requires owner review)", strings.TrimSpace(strArg(args, "name")))
	}
	propArgs := map[string]any{
		"target":  "skill",
		"name":    strArg(args, "name"),
		"scope":   strArg(args, "scope"),
		"content": strArg(args, "content"),
		"files":   args["files"],
		"summary": summary,
	}
	out := s.stageEditProposal(machine, propArgs)
	if out.OK {
		if obj, ok := out.Value.(map[string]any); ok {
			obj["committed"] = false
			obj["staged"] = true
			obj["fallback_reason"] = "Automated skill writes only auto-apply clean Markdown-only files without scanner warnings (Decision 0109); staged for owner review instead."
			obj["blocks"] = blockReasons
		}
	}
	return out
}

func (s *State) opDeleteSkill(actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Skill name must be a valid slug."}
	}
	home, err := s.parseSkillHomeArg(strArg(args, "scope"))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	root, folder, ok := store.LocateSkillFolder(s.Sources, home, string(slug))
	if !ok {
		return writeOpResult{}, &writeOpRefusal{reason: "not found", message: fmt.Sprintf("Skill %s was not found in scope %s.", slug, home.Key())}
	}
	var (
		repoKind catalog.RepoKind
		repoName string
	)
	switch home.Kind {
	case catalog.SkillHomePrivate:
		repoKind = catalog.RepoKnowledge{}
		repoName = "knowledge"
	case catalog.SkillHomePublic:
		repoKind = catalog.RepoPublicSkills{}
		repoName = "public-skills"
	case catalog.SkillHomeProject:
		repoKind = catalog.RepoProject{Slug: home.Project}
		repoName = "project:" + string(home.Project)
	}

	repos := []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{folder},
		Message: fmt.Sprintf("Delete skill %s", slug),
	}}
	if home.Kind != catalog.SkillHomePrivate {
		repos = append(repos, store.RepoChange{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{catalog.PlacementsFile},
			Message: fmt.Sprintf("Remove placement for deleted skill %s", slug),
		})
	} else {
		repos[0].Paths = append(repos[0].Paths, catalog.PlacementsFile)
	}
	knowledgeRoot := s.Sources.Knowledge
	outcome, cerr := CommitAs(s, actor, repos, func() error {
		if err := store.RemoveTree(root, folder); err != nil {
			return err
		}
		return store.RewritePlacements(knowledgeRoot, func(p *catalog.Placements) error {
			p.Remove(home, slug)
			return nil
		})
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	return writeOpResult{outcome: outcome, repo: repoName, files: []string{folder}}, nil
}

func (s *State) opSetSkillPlacement(actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Skill name must be a valid slug."}
	}
	home, err := s.parseSkillHomeArg(strArg(args, "scope"))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	agentsOffRaw, hasAgentsOff := strSliceArg(args, "agents_off")
	var parsedOff []kernel.HarnessKind
	if hasAgentsOff {
		for _, id := range agentsOffRaw {
			hk, herr := kernel.ParseHarnessKind(strings.TrimSpace(id))
			if herr != nil || hk.IsHost() {
				return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Unknown agent %q.", id)}
			}
			parsedOff = append(parsedOff, hk)
		}
	}
	_, hasOnlyProjsKey := args["only_projects"]
	var onlyProjects *[]kernel.Slug
	if hasOnlyProjsKey && args["only_projects"] != nil {
		rawProjs, ok := strSliceArg(args, "only_projects")
		if !ok {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "`only_projects` must be an array of project slugs or null."}
		}
		slugs := make([]kernel.Slug, 0, len(rawProjs))
		for _, p := range rawProjs {
			ps, perr := kernel.NewSlug(strings.TrimSpace(p))
			if perr != nil {
				return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Unknown project %q.", p)}
			}
			slugs = append(slugs, ps)
		}
		if len(slugs) > 0 {
			onlyProjects = &slugs
		}
	}
	outcome, cerr := EditPlacements(s, actor, fmt.Sprintf("Update placement for skill %s", slug), func(p *catalog.Placements) error {
		cur := p.Of(home, slug)
		if hasAgentsOff {
			cur.Off = parsedOff
		}
		if hasOnlyProjsKey {
			if !home.Scope().IsGlobal() {
				return errors.New("only_projects applies to Global skills only")
			}
			cur.OnlyProjects = onlyProjects
		}
		p.Set(home, slug, cur)
		return nil
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	return writeOpResult{outcome: outcome, repo: "knowledge", files: []string{catalog.PlacementsFile}}, nil
}

func (s *State) opSetSkillAgents(actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Skill name must be a valid slug."}
	}
	home, err := s.parseSkillHomeArg(strArg(args, "scope"))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	on, hasOn := boolArg(args, "on")
	if !hasOn {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid arguments", message: "`on` boolean is required."}
	}
	agentRaw := strings.TrimSpace(strArg(args, "agent"))
	var targetAgent *kernel.HarnessKind
	if agentRaw != "" && agentRaw != "all" {
		hk, herr := kernel.ParseHarnessKind(agentRaw)
		if herr != nil || hk.IsHost() {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Unknown agent %q.", agentRaw)}
		}
		targetAgent = &hk
	}
	outcome, cerr := EditPlacements(s, actor, fmt.Sprintf("Update agents for skill %s", slug), func(p *catalog.Placements) error {
		cur := p.Of(home, slug)
		if targetAgent == nil {
			if on {
				cur.Off = nil
			} else {
				cur.Off = append([]kernel.HarnessKind(nil), kernel.AgentHarnesses()...)
			}
		} else {
			filtered := cur.Off[:0]
			for _, k := range cur.Off {
				if k != *targetAgent {
					filtered = append(filtered, k)
				}
			}
			if !on {
				filtered = append(filtered, *targetAgent)
			}
			cur.Off = filtered
		}
		p.Set(home, slug, cur)
		return nil
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	return writeOpResult{outcome: outcome, repo: "knowledge", files: []string{catalog.PlacementsFile}}, nil
}

func (s *State) opUpsertInstruction(actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	contentRaw, hasContent := args["content"].(string)
	if !hasContent {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid arguments", message: "`content` is required."}
	}
	scopeRaw := strings.TrimSpace(strArg(args, "scope"))
	file := strings.TrimSpace(strArg(args, "file"))
	if file == "" {
		file = "AGENTS.md"
	}
	prepared, err := catalog.PrepareEdit(contentRaw, false)
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Invalid content: %v.", err)}
	}
	if len(prepared) > maxMCPFileBytes {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Instruction file exceeds 256 KiB."}
	}
	if err := NoSecret(file, prepared); err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "secret detected", message: err.Error()}
	}
	if reason, msg, ok := checkAgentScan(actor, file, prepared); !ok {
		return writeOpResult{}, &writeOpRefusal{reason: reason, message: msg}
	}

	var (
		repoKind catalog.RepoKind
		root     string
		repoName string
	)
	if scopeRaw == "" || strings.EqualFold(scopeRaw, "global") {
		if file != "AGENTS.md" {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Global instructions only support AGENTS.md."}
		}
		repoKind = catalog.RepoKnowledge{}
		root = s.Sources.Knowledge
		repoName = "knowledge"
	} else {
		slug, serr := kernel.NewSlug(scopeRaw)
		if serr != nil {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Scope must be \"global\" or a registered project slug."}
		}
		if file != "AGENTS.md" && file != "CLAUDE.md" {
			return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Project instruction file must be AGENTS.md or CLAUDE.md."}
		}
		pr, ok := projectRootFor(s.Sources, slug)
		if !ok {
			return writeOpResult{}, &writeOpRefusal{reason: "not found", message: fmt.Sprintf("Project %s is not registered on this hub.", slug)}
		}
		repoKind = catalog.RepoProject{Slug: slug}
		root = pr
		repoName = "project:" + string(slug)
	}
	repos := []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{file},
		Message: fmt.Sprintf("Update %s", file),
	}}
	outcome, cerr := CommitAs(s, actor, repos, func() error {
		return store.WriteFileMode(root, file, []byte(prepared), false)
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	return writeOpResult{outcome: outcome, repo: repoName, files: []string{file}}, nil
}

func (s *State) opUpsertMemory(actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	rel, err := resolveMemoryRelPath(strArg(args, "name"))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	contentRaw, hasContent := args["content"].(string)
	if !hasContent {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid arguments", message: "`content` is required."}
	}
	prepared, err := catalog.PrepareEdit(contentRaw, true)
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Invalid memory content: %v.", err)}
	}
	if len(prepared) > maxMCPFileBytes {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Memory note exceeds 256 KiB."}
	}
	if err := NoSecret(rel, prepared); err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "secret detected", message: err.Error()}
	}
	if reason, msg, ok := checkAgentScan(actor, rel, prepared); !ok {
		return writeOpResult{}, &writeOpRefusal{reason: reason, message: msg}
	}
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{rel},
		Message: fmt.Sprintf("Update memory note %s", rel),
	}}
	outcome, cerr := CommitAs(s, actor, repos, func() error {
		return store.WriteFileMode(root, rel, []byte(prepared), false)
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	return writeOpResult{outcome: outcome, repo: "knowledge", files: []string{rel}}, nil
}

func (s *State) opUpsertSubagent(actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	if !s.SubagentsEnabled() {
		return writeOpResult{}, &writeOpRefusal{reason: "subagents off", message: "Subagents is off on this hub; the owner can turn it on in Settings."}
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Subagent name must be a valid slug."}
	}
	contentRaw, hasContent := args["content"].(string)
	if !hasContent {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid arguments", message: "`content` is required."}
	}
	prepared, err := catalog.PrepareEdit(contentRaw, true)
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Invalid subagent content: %v.", err)}
	}
	if _, err := store.CheckSubagent(string(slug), prepared); err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	rel := store.SubagentRel(slug)
	if err := NoSecret(rel, prepared); err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "secret detected", message: err.Error()}
	}
	if reason, msg, ok := checkAgentScan(actor, rel, prepared); !ok {
		return writeOpResult{}, &writeOpRefusal{reason: reason, message: msg}
	}
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{rel},
		Message: fmt.Sprintf("Update subagent %s", slug),
	}}
	outcome, cerr := CommitAs(s, actor, repos, func() error {
		return store.WriteFileMode(root, rel, []byte(prepared), false)
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	return writeOpResult{outcome: outcome, repo: "knowledge", files: []string{rel}}, nil
}

func (s *State) opDeleteSubagent(actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	if !s.SubagentsEnabled() {
		return writeOpResult{}, &writeOpRefusal{reason: "subagents off", message: "Subagents is off on this hub; the owner can turn it on in Settings."}
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "Subagent name must be a valid slug."}
	}
	rel := store.SubagentRel(slug)
	if !store.SubagentExists(s.Sources.Knowledge, slug) {
		return writeOpResult{}, &writeOpRefusal{reason: "not found", message: fmt.Sprintf("Subagent %s was not found.", slug)}
	}
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{rel},
		Message: fmt.Sprintf("Delete subagent %s", slug),
	}}
	outcome, cerr := CommitAs(s, actor, repos, func() error {
		return store.RemoveFile(root, rel)
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	return writeOpResult{outcome: outcome, repo: "knowledge", files: []string{rel}}, nil
}

type fetchedGitHubSkill struct {
	slug        kernel.Slug
	folder      string
	treeSHA     string
	files       []fetchedGitHubFile
	lockInputs  []store.LockFileInput
	treeItems   []store.TreeItem
	folderPaths []string
}

type fetchedGitHubFile struct {
	rel        string
	bytes      []byte
	executable bool
}

func isIgnoredGitHubSkillFile(rel string) bool {
	base := filepath.Base(rel)
	switch base {
	case ".DS_Store", "Thumbs.db", "metadata.json":
		return true
	}
	return strings.HasPrefix(rel, ".git/") || strings.Contains(rel, "/.git/")
}

func fetchGitHubBlob(ctx context.Context, httpClient *http.Client, base, owner, repo, blobSHA string) ([]byte, *writeOpRefusal) {
	if !isValidGitSHA1(blobSHA) {
		return nil, &writeOpRefusal{reason: "fetch failed", message: "Invalid blob SHA returned by GitHub."}
	}
	blobURL := fmt.Sprintf("%s/repos/%s/%s/git/blobs/%s",
		base,
		url.PathEscape(owner),
		url.PathEscape(repo),
		url.PathEscape(blobSHA),
	)
	breq, err := http.NewRequestWithContext(ctx, http.MethodGet, blobURL, nil)
	if err != nil {
		return nil, &writeOpRefusal{reason: "fetch failed", message: err.Error()}
	}
	breq.Header.Set("Accept", "application/vnd.github+json")
	breq.Header.Set("User-Agent", "mixtape-hub")
	bresp, err := httpClient.Do(breq)
	if err != nil {
		return nil, &writeOpRefusal{reason: "fetch failed", message: err.Error()}
	}
	defer func() { ignoreErr(bresp.Body.Close()) }()
	if bresp.StatusCode != http.StatusOK {
		return nil, &writeOpRefusal{reason: "fetch failed", message: fmt.Sprintf("GitHub returned HTTP %d fetching blob for %s/%s.", bresp.StatusCode, owner, repo)}
	}
	var blobBody struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if derr := json.NewDecoder(io.LimitReader(bresp.Body, 2<<20)).Decode(&blobBody); derr != nil {
		return nil, &writeOpRefusal{reason: "fetch failed", message: "Invalid GitHub blob response."}
	}
	if blobBody.Encoding == "base64" {
		cleaned := strings.ReplaceAll(blobBody.Content, "\n", "")
		data, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			return nil, &writeOpRefusal{reason: "fetch failed", message: "Invalid base64 blob from GitHub."}
		}
		return data, nil
	}
	return []byte(blobBody.Content), nil
}

func writeGitHubGlobalProvenance(home, source, gitRef string, skills []fetchedGitHubSkill) {
	lfPath := store.GlobalLockPath(home)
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
	skillMap, ok := root["skills"].(map[string]any)
	if !ok || skillMap == nil {
		skillMap = map[string]any{}
		root["skills"] = skillMap
	}
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	sourceURL := "https://github.com/" + source + ".git"
	for _, sk := range skills {
		nm := string(sk.slug)
		var entry map[string]any
		if prev, has := skillMap[nm].(map[string]any); has && prev != nil {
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
		if gitRef != "" && gitRef != "HEAD" {
			entry["ref"] = gitRef
		}
		if sk.folder == "" {
			entry["skillPath"] = "SKILL.md"
		} else {
			entry["skillPath"] = sk.folder + "/SKILL.md"
		}
		entry["skillFolderHash"] = sk.treeSHA
		entry["updatedAt"] = nowRFC
		skillMap[nm] = entry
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

func renderGitHubProjectLock(projRoot, source string, skills []fetchedGitHubSkill) (string, error) {
	lfPath := store.ProjectLockPath(projRoot)
	var root map[string]any
	if raw, err := safefs.ReadBoundedRegular(lfPath, 2*1024*1024); err == nil {
		if jErr := json.Unmarshal(raw, &root); jErr != nil {
			root = nil
		}
	}
	if root == nil {
		root = map[string]any{
			"version": 1,
			"skills":  map[string]any{},
		}
	}
	skillMap, ok := root["skills"].(map[string]any)
	if !ok || skillMap == nil {
		skillMap = map[string]any{}
		root["skills"] = skillMap
	}
	for _, sk := range skills {
		skillMap[string(sk.slug)] = map[string]any{
			"source":       source,
			"sourceType":   "github",
			"computedHash": store.ComputedHash(sk.lockInputs),
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func (s *State) opAddSkillFromGitHub(ctx context.Context, actor Actor, args map[string]any) (writeOpResult, *writeOpRefusal) {
	rawRepo := strings.TrimSpace(strArg(args, "repo"))
	owner, repo, err := parseGitHubRepoSpec(rawRepo)
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	gitRef := strings.TrimSpace(strArg(args, "git_ref"))
	if gitRef == "" {
		gitRef = "HEAD"
	}
	if verr := validateGitHubRef(gitRef); verr != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: "git_ref contains invalid characters or path segments."}
	}
	targetHome, err := s.parseSkillHomeArg(strArg(args, "target"))
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	if targetHome.Kind == catalog.SkillHomePublic {
		return writeOpResult{}, &writeOpRefusal{reason: "refused", message: "Add skills from GitHub into \"private\" or a registered project scope."}
	}
	wantNames, _ := strSliceArg(args, "names")
	wantSet := map[string]struct{}{}
	for _, n := range wantNames {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			wantSet[strings.ToLower(trimmed)] = struct{}{}
		}
	}

	base := strings.TrimRight(strings.TrimSpace(s.GitHubAPIBase), "/")
	baseURL, berr := url.Parse(base)
	if berr != nil || baseURL == nil || baseURL.Host == "" || (baseURL.Scheme != "https" && baseURL.Scheme != "http") {
		return writeOpResult{}, &writeOpRefusal{reason: "fetch failed", message: "Invalid GitHub API base URL."}
	}
	refSegs := strings.Split(gitRef, "/")
	for i, seg := range refSegs {
		refSegs[i] = url.PathEscape(seg)
	}
	treeURL := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s?recursive=1",
		base,
		url.PathEscape(owner),
		url.PathEscape(repo),
		strings.Join(refSegs, "/"),
	)
	httpClient := s.githubFetchClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, treeURL, nil)
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: err.Error()}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mixtape-hub")
	resp, err := httpClient.Do(req)
	if err != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "fetch failed", message: fmt.Sprintf("Couldn't reach GitHub: %v.", err)}
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return writeOpResult{}, &writeOpRefusal{reason: "fetch failed", message: fmt.Sprintf("GitHub returned HTTP %d for %s/%s.", resp.StatusCode, owner, repo)}
	}
	type treeItem struct {
		Path string `json:"path"`
		Type string `json:"type"`
		Mode string `json:"mode"`
		SHA  string `json:"sha"`
	}
	var treeResp struct {
		SHA       string     `json:"sha"`
		Truncated bool       `json:"truncated"`
		Tree      []treeItem `json:"tree"`
	}
	if derr := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&treeResp); derr != nil {
		return writeOpResult{}, &writeOpRefusal{reason: "fetch failed", message: "Invalid GitHub tree response."}
	}
	if treeResp.Truncated {
		return writeOpResult{}, &writeOpRefusal{
			reason:  "fetch failed",
			message: fmt.Sprintf("GitHub truncated the file tree for %s/%s; refusing incomplete skill import.", owner, repo),
		}
	}

	treeSHAByPath := map[string]string{"": treeResp.SHA}
	type candidateSkill struct {
		slug   kernel.Slug
		folder string
	}
	var allSkillFolders []string
	var candidates []candidateSkill
	seenSlug := map[kernel.Slug]struct{}{}
	for _, entry := range treeResp.Tree {
		if entry.Type == "tree" {
			treeSHAByPath[entry.Path] = entry.SHA
			continue
		}
		if entry.Type != "blob" {
			continue
		}
		if entry.Path != "SKILL.md" && !strings.HasSuffix(entry.Path, "/SKILL.md") {
			continue
		}
		folder := ""
		candidateName := repo
		if entry.Path != "SKILL.md" {
			folder = strings.TrimSuffix(entry.Path, "/SKILL.md")
			candidateName = filepath.Base(folder)
		}
		allSkillFolders = append(allSkillFolders, folder)
		sl, serr := kernel.NewSlug(strings.ToLower(candidateName))
		if serr != nil {
			continue
		}
		if string(sl) == harness.ClaudePluginName {
			continue
		}
		if len(wantSet) > 0 {
			if _, wanted := wantSet[string(sl)]; !wanted {
				continue
			}
		}
		if _, dup := seenSlug[sl]; dup {
			continue
		}
		seenSlug[sl] = struct{}{}
		candidates = append(candidates, candidateSkill{slug: sl, folder: folder})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].folder < candidates[j].folder })
	if len(candidates) == 0 {
		return writeOpResult{}, &writeOpRefusal{reason: "not found", message: "No matching SKILL.md found in that repository."}
	}
	if len(candidates) > maxMCPSkillFiles {
		candidates = candidates[:maxMCPSkillFiles]
	}

	fetched := make([]fetchedGitHubSkill, 0, len(candidates))
	var totalFetchedBytes int64
	for _, cand := range candidates {
		var folderEntries []treeItem
		for _, entry := range treeResp.Tree {
			if entry.Type == "tree" && entry.Mode == "040000" {
				continue
			}
			var rel string
			if cand.folder == "" {
				// Root skill: exclude files belonging to any nested discovered skill folder.
				nested := false
				for _, other := range allSkillFolders {
					if other != "" && strings.HasPrefix(entry.Path, other+"/") {
						nested = true
						break
					}
				}
				if nested {
					continue
				}
				rel = entry.Path
			} else {
				prefix := cand.folder + "/"
				if !strings.HasPrefix(entry.Path, prefix) {
					continue
				}
				rel = strings.TrimPrefix(entry.Path, prefix)
			}
			if rel == "" {
				continue
			}
			if entry.Type != "blob" || (entry.Mode != "100644" && entry.Mode != "100755") {
				switch {
				case entry.Mode == "120000":
					return writeOpResult{}, &writeOpRefusal{
						reason:  "refused",
						message: fmt.Sprintf("Refusing symlink %s in %s; only regular files are allowed.", rel, cand.slug),
					}
				case entry.Mode == "160000" || entry.Type == "commit":
					return writeOpResult{}, &writeOpRefusal{
						reason:  "refused",
						message: fmt.Sprintf("Refusing submodule %s in %s; only regular files are allowed.", rel, cand.slug),
					}
				default:
					return writeOpResult{}, &writeOpRefusal{
						reason:  "refused",
						message: fmt.Sprintf("Refusing unsupported git entry %s (type %q, mode %q) in %s.", rel, entry.Type, entry.Mode, cand.slug),
					}
				}
			}
			if isIgnoredGitHubSkillFile(rel) {
				continue
			}
			folderEntries = append(folderEntries, treeItem{
				Path: rel,
				Type: entry.Type,
				Mode: entry.Mode,
				SHA:  entry.SHA,
			})
		}
		sort.Slice(folderEntries, func(i, j int) bool { return folderEntries[i].Path < folderEntries[j].Path })
		if len(folderEntries) > maxMCPSkillFiles {
			return writeOpResult{}, &writeOpRefusal{
				reason:  "invalid input",
				message: fmt.Sprintf("Skill %s has more than %d files.", cand.slug, maxMCPSkillFiles),
			}
		}

		skillFiles := make([]fetchedGitHubFile, 0, len(folderEntries))
		lockInputs := make([]store.LockFileInput, 0, len(folderEntries))
		treeItems := make([]store.TreeItem, 0, len(folderEntries))
		for _, fe := range folderEntries {
			if err := store.CheckSkillFilePath(fe.Path); err != nil {
				return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("%s/%s: %v", cand.slug, fe.Path, err)}
			}
			if harness.StartsByItself(strings.Split(fe.Path, "/")) {
				return writeOpResult{}, &writeOpRefusal{
					reason:  "refused",
					message: fmt.Sprintf("%s in %s is a file an agent would start by itself, so Mixtape refuses to install it.", fe.Path, cand.slug),
				}
			}
			isExec := fe.Mode == "100755"
			if actor.IsAgent() && isExec {
				return writeOpResult{}, &writeOpRefusal{
					reason:  "refused",
					message: fmt.Sprintf("Refusing executable skill file %s in %s for an agent; owner can add it on the hub.", fe.Path, cand.slug),
				}
			}
			rawBytes, ref := fetchGitHubBlob(ctx, httpClient, base, owner, repo, fe.SHA)
			if ref != nil {
				return writeOpResult{}, ref
			}
			totalFetchedBytes += int64(len(rawBytes))
			if totalFetchedBytes > store.MaxTreeBytes {
				return writeOpResult{}, &writeOpRefusal{
					reason:  "invalid input",
					message: fmt.Sprintf("Skill import exceeds the %d-byte total size limit.", store.MaxTreeBytes),
				}
			}
			if !strings.EqualFold(store.GitBlobSHA(rawBytes), fe.SHA) {
				return writeOpResult{}, &writeOpRefusal{
					reason:  "fetch failed",
					message: fmt.Sprintf("Blob integrity check failed for %s/%s.", cand.slug, fe.Path),
				}
			}
			writeBytes := rawBytes
			if fe.Path == "SKILL.md" {
				if !utf8.Valid(rawBytes) {
					return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("%s/SKILL.md is not valid UTF-8.", cand.slug)}
				}
				prepared, perr := catalog.PrepareEdit(string(rawBytes), true)
				if perr != nil {
					return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: fmt.Sprintf("Invalid %s/SKILL.md: %v.", cand.slug, perr)}
				}
				if serr := store.CheckSkillFileText("SKILL.md", prepared); serr != nil {
					return writeOpResult{}, &writeOpRefusal{reason: "invalid input", message: serr.Error()}
				}
				writeBytes = []byte(prepared)
			}
			if utf8.Valid(writeBytes) {
				text := string(writeBytes)
				if serr := NoSecret(fe.Path, text); serr != nil {
					return writeOpResult{}, &writeOpRefusal{reason: "secret detected", message: serr.Error()}
				}
				if reason, msg, ok := checkAgentScan(actor, fe.Path, text); !ok {
					return writeOpResult{}, &writeOpRefusal{reason: reason, message: msg}
				}
			}
			skillFiles = append(skillFiles, fetchedGitHubFile{
				rel:        fe.Path,
				bytes:      writeBytes,
				executable: isExec && !actor.IsAgent(),
			})
			lockInputs = append(lockInputs, store.LockFileInput{Path: fe.Path, Bytes: writeBytes})
			modeStr := "100644"
			if isExec {
				modeStr = "100755"
			}
			treeItems = append(treeItems, store.TreeItem{Path: fe.Path, Mode: modeStr, SHA: store.GitBlobSHA(writeBytes)})
		}

		tSHA := treeSHAByPath[cand.folder]
		if !isValidGitSHA1(tSHA) {
			tSHA = store.GitTreeSHA(treeItems)
		}
		fetched = append(fetched, fetchedGitHubSkill{
			slug:       cand.slug,
			folder:     cand.folder,
			treeSHA:    tSHA,
			files:      skillFiles,
			lockInputs: lockInputs,
			treeItems:  treeItems,
		})
	}

	var (
		repoKind catalog.RepoKind
		root     string
		repoName string
		dirPref  string
	)
	if targetHome.Kind == catalog.SkillHomePrivate {
		repoKind = catalog.RepoKnowledge{}
		root = s.Sources.Knowledge
		repoName = "knowledge"
		dirPref = "skills/"
	} else {
		p := targetHome.Project
		pr, ok := projectRootFor(s.Sources, p)
		if !ok {
			return writeOpResult{}, &writeOpRefusal{reason: "not found", message: "That project isn't registered."}
		}
		repoKind = catalog.RepoProject{Slug: p}
		root = pr
		repoName = "project:" + string(p)
		dirPref = ".agents/skills/"
	}

	sourceSlug := owner + "/" + repo
	var repoPaths []string
	var writtenPaths []string
	var skillNames []string
	for _, sk := range fetched {
		folder := dirPref + string(sk.slug)
		repoPaths = append(repoPaths, folder)
		skillNames = append(skillNames, string(sk.slug))
		for _, f := range sk.files {
			writtenPaths = append(writtenPaths, folder+"/"+f.rel)
		}
	}
	var projLockText string
	if targetHome.Kind == catalog.SkillHomeProject {
		txt, lerr := renderGitHubProjectLock(root, sourceSlug, fetched)
		if lerr != nil {
			return writeOpResult{}, &writeOpRefusal{reason: "refused", message: lerr.Error()}
		}
		projLockText = txt
		repoPaths = append(repoPaths, "skills-lock.json")
	}

	msg := fmt.Sprintf("Add skill %s from %s via MCP", strings.Join(skillNames, ", "), sourceSlug)
	repos := []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   repoPaths,
		Message: msg,
	}}
	outcome, cerr := CommitAs(s, actor, repos, func() error {
		for _, sk := range fetched {
			folder := dirPref + string(sk.slug)
			for _, f := range sk.files {
				if err := store.WriteFileMode(root, folder+"/"+f.rel, f.bytes, f.executable); err != nil {
					return err
				}
			}
			if err := store.InstallableFolder(filepath.Join(root, filepath.FromSlash(folder)), "SKILL.md", root); err != nil {
				return err
			}
		}
		if targetHome.Kind == catalog.SkillHomeProject && projLockText != "" {
			if err := store.WriteFileMode(root, "skills-lock.json", []byte(projLockText), false); err != nil {
				return err
			}
		}
		return nil
	})
	if cerr != nil {
		return writeOpResult{}, refusalFromChangeErr(cerr)
	}
	if targetHome.Kind == catalog.SkillHomePrivate {
		writeGitHubGlobalProvenance(s.Sources.Home, sourceSlug, gitRef, fetched)
	}
	return writeOpResult{outcome: outcome, repo: repoName, files: writtenPaths}, nil
}

func isValidGitHubName(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		valid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !valid {
			return false
		}
	}
	return true
}

func validateGitHubRef(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") || strings.Contains(ref, "..") {
		return errors.New("invalid git_ref")
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if c <= 0x20 || c == 0x7f || c == '?' || c == '#' || c == '\\' {
			return errors.New("invalid git_ref")
		}
	}
	for _, seg := range strings.Split(ref, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("invalid git_ref")
		}
	}
	return nil
}

func isValidGitSHA1(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func parseGitHubRepoSpec(raw string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "https://github.com/")
	trimmed = strings.TrimPrefix(trimmed, "http://github.com/")
	trimmed = strings.TrimSuffix(trimmed, ".git")
	trimmed = strings.Trim(trimmed, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 2 || !isValidGitHubName(parts[0]) || !isValidGitHubName(parts[1]) {
		return "", "", errors.New("pass owner/repo or a github.com URL")
	}
	return parts[0], parts[1], nil
}

// ---------------------------------------------------------------- propose_edit (with 3-way Dreaming scopes)

func (s *State) toolProposeEdit(machine string, args map[string]any) ToolOutcome {
	if s.Writer == nil {
		return toolErr("read-only hub", "This hub is read-only.")
	}
	targetStr := strings.ToLower(strings.TrimSpace(strArg(args, "target")))
	var dreamScope dream.Scope
	switch targetStr {
	case "memory":
		dreamScope = dream.ScopeMemory
	case "instruction":
		dreamScope = dream.ScopeInstructions
	case "skill":
		dreamScope = dream.ScopeSkills
	default:
		return toolErr("invalid input", `target must be "memory", "instruction", or "skill".`)
	}

	automated, _ := boolArg(args, "automated")
	if automated {
		cfg := ReadDreamConfig(s.Sources.Knowledge)
		mode := cfg.EffectiveMode(dreamScope)
		switch mode {
		case dream.ScopeOff:
			return toolErr("dream scope off", fmt.Sprintf("Dreaming %s scope is Off; refusing automated edit.", targetStr))
		case dream.ScopeOn:
			return s.applyAutomatedProposeEdit(machine, targetStr, args)
		case dream.ScopeSuggest:
			// Fall through to staging a reviewable proposal.
		}
	}
	return s.stageEditProposal(machine, args)
}

func (s *State) applyAutomatedProposeEdit(machine, targetStr string, args map[string]any) ToolOutcome {
	agent := AgentActor(machine)
	switch targetStr {
	case "memory":
		content := strArg(args, "content")
		if len(scan.Scan(content, scan.FormatMarkdown)) > 0 {
			return s.stageEditProposal(machine, args)
		}
		res, ref := s.opUpsertMemory(agent, map[string]any{
			"name":    strArg(args, "name"),
			"content": content,
		})
		if ref != nil {
			return toolErr(ref.reason, ref.message)
		}
		out := s.wrapWriteTool(res, nil)
		if obj, ok := out.Value.(map[string]any); ok {
			obj["staged"] = false
			obj["dream_mode"] = string(dream.ScopeOn)
		}
		return out
	case "instruction":
		content := strArg(args, "content")
		if len(scan.Scan(content, scan.FormatMarkdown)) > 0 {
			return s.stageEditProposal(machine, args)
		}
		res, ref := s.opUpsertInstruction(agent, map[string]any{
			"scope":   strArg(args, "scope"),
			"file":    strArg(args, "file"),
			"content": content,
		})
		if ref != nil {
			return toolErr(ref.reason, ref.message)
		}
		out := s.wrapWriteTool(res, nil)
		if obj, ok := out.Value.(map[string]any); ok {
			obj["staged"] = false
			obj["dream_mode"] = string(dream.ScopeOn)
		}
		return out
	case "skill":
		// Delegates to toolUpsertSkill with automated: true so Decision 0109 Markdown-only fallback applies!
		skillArgs := map[string]any{
			"name":      strArg(args, "name"),
			"scope":     strArg(args, "scope"),
			"content":   strArg(args, "content"),
			"files":     args["files"],
			"summary":   strArg(args, "summary"),
			"automated": true,
		}
		return s.toolUpsertSkill(machine, skillArgs)
	default:
		return toolErr("invalid input", `target must be "memory", "instruction", or "skill".`)
	}
}

func (s *State) stageEditProposal(machine string, args map[string]any) ToolOutcome {
	summary := strings.TrimSpace(strArg(args, "summary"))
	if summary == "" {
		return toolErr("invalid input", "Provide a short `summary` explaining what changed and why.")
	}
	if len([]rune(summary)) > maxMCPEditSummaryChars {
		return toolErr("invalid input", fmt.Sprintf("Summary must be at most %d characters.", maxMCPEditSummaryChars))
	}
	if err := NoSecret("summary", summary); err != nil {
		return toolErr("secret detected", err.Error())
	}

	targetStr := strings.ToLower(strings.TrimSpace(strArg(args, "target")))
	var (
		editTarget EditTargetRepo
		root       string
		title      string
		goesTo     string
		entries    []skillFileArg
	)

	switch targetStr {
	case "memory":
		rel, err := resolveMemoryRelPath(strArg(args, "name"))
		if err != nil {
			return toolErr("invalid input", err.Error())
		}
		content, ok := args["content"].(string)
		if !ok {
			return toolErr("invalid input", "For `target: \"memory\"`, pass the note text in `content`.")
		}
		prepared, err := catalog.PrepareEdit(content, true)
		if err != nil {
			return toolErr("invalid input", err.Error())
		}
		if err := NoSecret(rel, prepared); err != nil {
			return toolErr("secret detected", err.Error())
		}
		editTarget = KnowledgeEditTarget()
		root = s.Sources.Knowledge
		title = rel
		goesTo = rel
		entries = []skillFileArg{{Path: rel, Content: prepared}}

	case "instruction":
		content, ok := args["content"].(string)
		if !ok {
			return toolErr("invalid input", "For `target: \"instruction\"`, pass the instruction text in `content`.")
		}
		scopeRaw := strings.TrimSpace(strArg(args, "scope"))
		file := strings.TrimSpace(strArg(args, "file"))
		if file == "" {
			file = "AGENTS.md"
		}
		prepared, err := catalog.PrepareEdit(content, false)
		if err != nil {
			return toolErr("invalid input", err.Error())
		}
		if err := NoSecret(file, prepared); err != nil {
			return toolErr("secret detected", err.Error())
		}
		if scopeRaw == "" || strings.EqualFold(scopeRaw, "global") {
			if file != "AGENTS.md" {
				return toolErr("invalid input", "Global instructions only support AGENTS.md.")
			}
			editTarget = KnowledgeEditTarget()
			root = s.Sources.Knowledge
			title = "Global AGENTS.md"
			goesTo = "AGENTS.md"
		} else {
			ps, perr := kernel.NewSlug(scopeRaw)
			if perr != nil {
				return toolErr("invalid input", "Scope must be \"global\" or a registered project slug.")
			}
			pr, pok := projectRootFor(s.Sources, ps)
			if !pok {
				return toolErr("not found", fmt.Sprintf("Project %s is not registered on this hub.", ps))
			}
			editTarget = ProjectEditTarget(ps)
			root = pr
			title = fmt.Sprintf("%s · %s", ps, file)
			goesTo = fmt.Sprintf("%s/%s", ps, file)
		}
		entries = []skillFileArg{{Path: file, Content: prepared}}

	case "skill":
		slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "name")))
		if err != nil {
			return toolErr("invalid input", "Skill name must be lowercase a-z, 0-9 and single hyphens.")
		}
		home, err := s.parseSkillHomeArg(strArg(args, "scope"))
		if err != nil {
			return toolErr("invalid input", err.Error())
		}
		switch home.Kind {
		case catalog.SkillHomePrivate:
			editTarget = KnowledgeEditTarget()
			root = s.Sources.Knowledge
			goesTo = "skills/" + string(slug)
		case catalog.SkillHomePublic:
			if s.Sources.PublicSkills == "" {
				return toolErr("not found", "Public skills aren't configured on this hub.")
			}
			editTarget = PublicSkillsEditTarget()
			root = s.Sources.PublicSkills
			goesTo = string(slug)
		case catalog.SkillHomeProject:
			pr, pok := projectRootFor(s.Sources, home.Project)
			if !pok {
				return toolErr("not found", "Project is not registered.")
			}
			editTarget = ProjectEditTarget(home.Project)
			root = pr
			goesTo = ".agents/skills/" + string(slug)
		}
		title = string(slug)
		if content, ok := args["content"].(string); ok {
			primary := strings.TrimSpace(strArg(args, "file"))
			if primary == "" {
				primary = "SKILL.md"
			}
			prepared, perr := catalog.PrepareEdit(content, primary == "SKILL.md")
			if perr != nil {
				return toolErr("invalid input", perr.Error())
			}
			if serr := NoSecret(primary, prepared); serr != nil {
				return toolErr("secret detected", serr.Error())
			}
			entries = append(entries, skillFileArg{Path: fmt.Sprintf("skills/%s/%s", slug, primary), Content: prepared})
		}
		extra, err := skillFilesArg(args)
		if err != nil {
			return toolErr("invalid arguments", err.Error())
		}
		for _, f := range extra {
			rel := strings.TrimSpace(f.Path)
			if harness.StartsByItself(strings.Split(rel, "/")) {
				return toolErr("refused", fmt.Sprintf("%s starts by itself when an agent loads a skill.", rel))
			}
			prepared, perr := catalog.PrepareEdit(f.Content, rel == "SKILL.md")
			if perr != nil {
				return toolErr("invalid input", perr.Error())
			}
			if serr := NoSecret(rel, prepared); serr != nil {
				return toolErr("secret detected", serr.Error())
			}
			entries = append(entries, skillFileArg{Path: fmt.Sprintf("skills/%s/%s", slug, rel), Content: prepared})
		}
		if len(entries) == 0 {
			return toolErr("invalid input", "Pass `content` and/or `files` for the skill edit.")
		}
	default:
		return toolErr("invalid input", `target must be "memory", "instruction", or "skill".`)
	}

	editBase := map[string]*string{}
	propFiles := make([]catalog.ProposalFile, 0, len(entries))
	fileNames := make([]string, 0, len(entries))
	var warnings []map[string]any
	anyChanged := false
	anyExisting := false
	keyHash := sha256.New()
	_, wErr := keyHash.Write([]byte("edit\x00" + editTarget.Repo + "\x00" + title + "\x00" + summary))
	ignoreErr(wErr)

	for _, e := range entries {
		repoRel, rerr := ResolveEditRepoPath(editTarget, e.Path)
		if rerr != nil {
			return toolErr("invalid input", rerr.Error())
		}
		baseHashStr, baseExists, herr := FileSHA256Hash(root, repoRel)
		if herr != nil {
			return toolErr("refused", herr.Error())
		}
		var baseHash *string
		if baseExists {
			anyExisting = true
			h := baseHashStr
			baseHash = &h
		}
		newSum := sha256.Sum256([]byte(e.Content))
		newHex := hex.EncodeToString(newSum[:])
		if baseHash == nil || *baseHash != newHex {
			anyChanged = true
		}
		for _, flag := range scan.Scan(e.Content, scan.FormatOf(e.Path)) {
			warnings = append(warnings, map[string]any{
				"file":   e.Path,
				"line":   flag.Line,
				"label":  flag.Label,
				"reason": flag.Reason,
			})
		}
		_, hwErr := keyHash.Write([]byte("\x00" + e.Path + "\x00" + e.Content))
		ignoreErr(hwErr)
		editBase[e.Path] = baseHash
		fileNames = append(fileNames, e.Path)
		propFiles = append(propFiles, catalog.ProposalFile{
			Path:       e.Path,
			Content:    base64.StdEncoding.EncodeToString([]byte(e.Content)),
			Executable: false,
		})
	}
	if !anyChanged {
		return toolOK(map[string]any{
			"committed": false,
			"staged":    false,
			"next_step": "No files changed, so nothing was staged.",
		})
	}
	key := hex.EncodeToString(keyHash.Sum(nil)[:16])
	np := catalog.NewProposal{
		Key:   key,
		Kind:  catalog.ProposalEdit,
		Name:  title,
		Files: propFiles,
		Found: "Proposed via MCP propose_edit",
	}
	etCopy := editTarget
	stored, created, err := s.Writer.Proposals.SubmitAgent(machine, np, AgentStageMeta{
		Summary:    summary,
		EditTarget: &etCopy,
		EditBase:   editBase,
	}, nowUnix())
	if err != nil {
		return toolErr("refused", err.Error())
	}
	if created {
		s.UIEvents.Bump()
	}
	action := "create"
	if anyExisting {
		action = "edit"
	}
	return toolOK(map[string]any{
		"id":               stored.ID,
		"staged":           true,
		"committed":        false,
		"status":           "pending_owner_review",
		"action":           action,
		"goes_to":          goesTo,
		"files":            fileNames,
		"summary":          summary,
		"scanner_warnings": warnings,
		"review_url":       strings.TrimRight(s.Writer.Origin, "/") + "/proposals",
		"next_step":        "Staged for owner approval on /proposals. Agents cannot self-approve staged proposals.",
	})
}

// ---------------------------------------------------------------- propose_hook (always non-executable proposal)

type proposedHookFileArg struct {
	Path       string
	Content    string
	Executable bool
}

type stagedHookFile struct {
	Path       string
	Content    string
	Executable bool
}

type parsedProposeHookArgs struct {
	Slug        kernel.Slug
	Mode        catalog.HookMode
	Event       catalog.HookEvent
	Events      []catalog.HookEvent
	Description string
	Matcher     string
	Timeout     *uint32
	Harnesses   []kernel.HarnessKind
	Machines    []string
	HasMachines bool
	ScriptRaw   string
	Files       []proposedHookFileArg
}

func optionalStringArg(args map[string]any, key string) (string, bool, error) {
	raw, exists := args[key]
	if !exists || raw == nil {
		return "", false, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", false, fmt.Errorf("`%s` must be a string", key)
	}
	return s, true, nil
}

func optionalStrictStringSliceArg(args map[string]any, key string) ([]string, bool, error) {
	raw, exists := args[key]
	if !exists || raw == nil {
		return nil, false, nil
	}
	switch v := raw.(type) {
	case []string:
		return v, true, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, it := range v {
			s, ok := it.(string)
			if !ok {
				return nil, false, fmt.Errorf("`%s` entries must be strings", key)
			}
			out = append(out, s)
		}
		return out, true, nil
	default:
		return nil, false, fmt.Errorf("`%s` must be an array of strings", key)
	}
}

func parseHookTimeoutArg(args map[string]any) (*uint32, string, string) {
	raw, exists := args["timeout"]
	if !exists || raw == nil {
		return nil, "", ""
	}
	var tv int64
	switch v := raw.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return nil, "invalid arguments", "`timeout` must be an integer."
		}
		tv = int64(v)
	case int:
		tv = int64(v)
	case int64:
		tv = v
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return nil, "invalid arguments", "`timeout` must be an integer."
		}
		tv = n
	default:
		return nil, "invalid arguments", "`timeout` must be an integer."
	}
	if tv < 1 || tv > store.MaxHookTimeout {
		return nil, "invalid input", fmt.Sprintf("timeout must be between 1 and %d seconds.", store.MaxHookTimeout)
	}
	u := uint32(tv)
	return &u, "", ""
}

func parseProposedHookFilesArg(args map[string]any) ([]proposedHookFileArg, string, string) {
	raw, exists := args["files"]
	if !exists || raw == nil {
		return nil, "", ""
	}
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case []map[string]any:
		items = make([]any, len(v))
		for i, m := range v {
			items[i] = m
		}
	default:
		return nil, "invalid arguments", "`files` must be an array of {path, content, executable?} objects."
	}
	if len(items) > maxMCPHookFiles {
		return nil, "invalid input", fmt.Sprintf("At most %d carried helper files can be proposed with a hook.", maxMCPHookFiles)
	}
	out := make([]proposedHookFileArg, 0, len(items))
	for _, it := range items {
		obj, ok := it.(map[string]any)
		if !ok {
			return nil, "invalid arguments", "Each entry in `files` must be an object with `path`, `content`, and optional `executable`."
		}
		for k := range obj {
			switch k {
			case "path", "content", "executable":
			default:
				return nil, "invalid arguments", fmt.Sprintf("Unknown field %q in `files` entry.", k)
			}
		}
		p, pok := obj["path"].(string)
		if !pok {
			return nil, "invalid arguments", "Each entry in `files` must have a string `path`."
		}
		c, cok := obj["content"].(string)
		if !cok {
			return nil, "invalid arguments", "Each entry in `files` must have a string `content`."
		}
		execFlag := false
		if rawExec, hasExec := obj["executable"]; hasExec {
			b, bok := rawExec.(bool)
			if !bok {
				return nil, "invalid arguments", "`executable` in `files` must be a boolean."
			}
			execFlag = b
		}
		out = append(out, proposedHookFileArg{
			Path:       p,
			Content:    c,
			Executable: execFlag,
		})
	}
	return out, "", ""
}

func parseProposeHookArgs(args map[string]any) (parsedProposeHookArgs, string, string) {
	for k := range args {
		switch k {
		case "name", "scope", "mode", "event", "events", "description", "matcher", "timeout", "harnesses", "machines", "script", "run_sh", "files":
		default:
			return parsedProposeHookArgs{}, "invalid arguments", fmt.Sprintf("Unknown argument %q for propose_hook.", k)
		}
	}

	nameRaw, hasName, err := optionalStringArg(args, "name")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}
	if !hasName {
		return parsedProposeHookArgs{}, "invalid arguments", "`name` is required."
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(nameRaw))
	if err != nil {
		return parsedProposeHookArgs{}, "invalid input", "Hook name must be lowercase a-z, 0-9 and single hyphens."
	}

	scopeRaw, _, err := optionalStringArg(args, "scope")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}
	if trimmedScope := strings.TrimSpace(scopeRaw); trimmedScope != "" && !strings.EqualFold(trimmedScope, "global") {
		return parsedProposeHookArgs{}, "invalid input", "propose_hook stages Global hooks only."
	}

	modeRaw, hasMode, err := optionalStringArg(args, "mode")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}
	mode := catalog.HookModeStandard
	if hasMode && strings.TrimSpace(modeRaw) != "" {
		parsedMode, mErr := catalog.ParseHookMode(strings.TrimSpace(modeRaw))
		if mErr != nil {
			return parsedProposeHookArgs{}, "invalid input", mErr.Error()
		}
		mode = parsedMode
	}

	eventRaw, hasEvent, err := optionalStringArg(args, "event")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}
	eventsRaw, hasEvents, err := optionalStrictStringSliceArg(args, "events")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}

	var ev catalog.HookEvent
	var events []catalog.HookEvent
	if mode == catalog.HookModeCustom {
		if hasEvent {
			return parsedProposeHookArgs{}, "invalid input", "custom hook cannot set `event`; use `events` instead."
		}
		if !hasEvents || len(eventsRaw) == 0 {
			return parsedProposeHookArgs{}, "invalid arguments", "`events` is required and must list at least one event when mode is \"custom\"."
		}
		seenEv := make(map[catalog.HookEvent]struct{}, len(eventsRaw))
		events = make([]catalog.HookEvent, 0, len(eventsRaw))
		for _, rawEv := range eventsRaw {
			parsedEv, evErr := catalog.ParseHookEvent(strings.TrimSpace(rawEv))
			if evErr != nil {
				return parsedProposeHookArgs{}, "invalid input", "events entries must be session-start, user-prompt, pre-tool-use, post-tool-use, or stop."
			}
			if _, dup := seenEv[parsedEv]; dup {
				return parsedProposeHookArgs{}, "invalid input", fmt.Sprintf("Duplicate event %q in `events`.", parsedEv.ID())
			}
			seenEv[parsedEv] = struct{}{}
			events = append(events, parsedEv)
		}
	} else {
		if hasEvents {
			return parsedProposeHookArgs{}, "invalid input", "`events` requires `mode: \"custom\"`."
		}
		if !hasEvent {
			return parsedProposeHookArgs{}, "invalid arguments", "`event` is required."
		}
		parsedEv, evErr := catalog.ParseHookEvent(strings.TrimSpace(eventRaw))
		if evErr != nil {
			return parsedProposeHookArgs{}, "invalid input", "event must be session-start, user-prompt, pre-tool-use, post-tool-use, or stop."
		}
		ev = parsedEv
	}

	scriptVal, hasScript, err := optionalStringArg(args, "script")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}
	runShVal, hasRunSh, err := optionalStringArg(args, "run_sh")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}
	var scriptRaw string
	switch {
	case hasScript && hasRunSh:
		if scriptVal != runShVal {
			return parsedProposeHookArgs{}, "invalid input", "Pass the hook script in either `script` or `run_sh`, not two different values."
		}
		scriptRaw = scriptVal
	case hasScript:
		scriptRaw = scriptVal
	case hasRunSh:
		scriptRaw = runShVal
	default:
		return parsedProposeHookArgs{}, "invalid input", "Pass the hook script in `script` (or `run_sh`)."
	}

	descRaw, _, err := optionalStringArg(args, "description")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}
	matcherRaw, _, err := optionalStringArg(args, "matcher")
	if err != nil {
		return parsedProposeHookArgs{}, "invalid arguments", err.Error()
	}
	if mode == catalog.HookModeCustom && strings.TrimSpace(matcherRaw) != "" {
		hasToolEvent := false
		for _, item := range events {
			if item.TakesMatcher() {
				hasToolEvent = true
				break
			}
		}
		if !hasToolEvent {
			return parsedProposeHookArgs{}, "invalid input", "`matcher` on a custom hook requires at least one tool event (`pre-tool-use` or `post-tool-use`) in `events`."
		}
	}

	timeoutPtr, reason, msg := parseHookTimeoutArg(args)
	if reason != "" {
		return parsedProposeHookArgs{}, reason, msg
	}

	var harnesses []kernel.HarnessKind
	if hraw, hasH, herr := optionalStrictStringSliceArg(args, "harnesses"); herr != nil {
		return parsedProposeHookArgs{}, "invalid arguments", herr.Error()
	} else if hasH {
		if len(hraw) == 0 {
			return parsedProposeHookArgs{}, "invalid input", "`harnesses` must not be empty; omit it to apply to all harnesses."
		}
		for _, id := range hraw {
			hk, kerr := kernel.ParseHarnessKind(strings.TrimSpace(id))
			if kerr != nil {
				return parsedProposeHookArgs{}, "invalid input", fmt.Sprintf("Unknown harness %q.", id)
			}
			if !slices.Contains(harnesses, hk) {
				harnesses = append(harnesses, hk)
			}
		}
	}

	var machines []string
	rawMachines, hasMachines, merr := optionalStrictStringSliceArg(args, "machines")
	if merr != nil {
		return parsedProposeHookArgs{}, "invalid arguments", merr.Error()
	}
	if hasMachines {
		if len(rawMachines) == 0 {
			return parsedProposeHookArgs{}, "invalid input", "`machines` must not be empty; omit it to run on every machine."
		}
		for _, raw := range rawMachines {
			m := strings.TrimSpace(raw)
			if m == "" || len(m) > 128 || strings.ContainsFunc(m, unicode.IsControl) {
				return parsedProposeHookArgs{}, "invalid input", fmt.Sprintf("Invalid machine name %q in machines.", raw)
			}
			if serr := NoSecret("machines", m); serr != nil {
				return parsedProposeHookArgs{}, "secret detected", serr.Error()
			}
			dup := false
			for _, ex := range machines {
				if strings.EqualFold(ex, m) {
					dup = true
					break
				}
			}
			if !dup {
				machines = append(machines, m)
			}
		}
	}

	files, reason, msg := parseProposedHookFilesArg(args)
	if reason != "" {
		return parsedProposeHookArgs{}, reason, msg
	}

	return parsedProposeHookArgs{
		Slug:        slug,
		Mode:        mode,
		Event:       ev,
		Events:      events,
		Description: descRaw,
		Matcher:     matcherRaw,
		Timeout:     timeoutPtr,
		Harnesses:   harnesses,
		Machines:    machines,
		HasMachines: hasMachines,
		ScriptRaw:   scriptRaw,
		Files:       files,
	}, "", ""
}

func validateProposedHookFiles(runName string, baseBytes int, files []proposedHookFileArg) ([]stagedHookFile, string, string) {
	seen := map[string]struct{}{
		strings.ToLower(store.HookManifestName): {},
		strings.ToLower(runName):                {},
	}
	totalBytes := baseBytes
	out := make([]stagedHookFile, 0, len(files))
	for _, hf := range files {
		rel := strings.TrimSpace(hf.Path)
		if err := catalog.CheckProposalPath(rel); err != nil {
			return nil, "invalid input", err.Error()
		}
		low := strings.ToLower(rel)
		if _, dup := seen[low]; dup {
			return nil, "invalid input", fmt.Sprintf("Duplicate or reserved file path %q (%s and %s are generated from the hook fields and script).", rel, store.HookManifestName, runName)
		}
		seen[low] = struct{}{}
		if !utf8.ValidString(hf.Content) {
			return nil, "invalid input", fmt.Sprintf("%s isn't valid UTF-8.", rel)
		}
		if strings.ContainsRune(hf.Content, 0) {
			return nil, "invalid input", fmt.Sprintf("%s holds a NUL character; it must be plain text.", rel)
		}
		text, perr := catalog.PrepareEdit(hf.Content, false)
		if perr != nil {
			return nil, "invalid input", fmt.Sprintf("Invalid content for %s: %v.", rel, perr)
		}
		if hf.Executable {
			if serr := store.CheckHookScript(text); serr != nil {
				return nil, "invalid input", fmt.Sprintf("%s: %s", rel, serr.Error())
			}
		}
		if len(text) > store.MaxHookBytes {
			return nil, "invalid input", fmt.Sprintf("%s exceeds %d KB.", rel, store.MaxHookBytes/1024)
		}
		if serr := NoSecret(rel, text); serr != nil {
			return nil, "secret detected", serr.Error()
		}
		if totalBytes > catalog.ProposalMaxBytes-len(text) {
			return nil, "invalid input", "The hook proposal's files come to more than 1 MB."
		}
		totalBytes += len(text)
		out = append(out, stagedHookFile{
			Path:       rel,
			Content:    text,
			Executable: hf.Executable,
		})
	}
	return out, "", ""
}

func (s *State) toolProposeHook(machine string, args map[string]any) ToolOutcome {
	if s.Writer == nil {
		return toolErr("read-only hub", "This hub is read-only.")
	}
	parsed, reason, msg := parseProposeHookArgs(args)
	if reason != "" {
		return toolErr(reason, msg)
	}

	hooksDir := filepath.Join(s.Sources.Knowledge, store.HooksDir)
	if hInfo, hErr := os.Lstat(hooksDir); hErr == nil && hInfo.Mode()&os.ModeSymlink != 0 {
		return toolErr("refused", "hooks is a symlink; Mixtape doesn't follow links in the store.")
	}
	relFolder := store.HookFolderRel(parsed.Slug)
	folderPath := filepath.Join(s.Sources.Knowledge, filepath.FromSlash(relFolder))
	var existing *store.LoadedHook
	if _, lErr := os.Lstat(folderPath); lErr == nil {
		loaded, rErr := store.ReadHook(s.Sources.Knowledge, parsed.Slug)
		if rErr != nil {
			return toolErr("refused", rErr.Error())
		}
		existing = &loaded
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return toolErr("refused", fmt.Sprintf("Couldn't inspect %s: %v", relFolder, lErr))
	}

	runName := store.HookScriptName
	var replaces *string
	hookBase := ""
	if existing != nil {
		runName = existing.Manifest.Run
		replaces = existing.Manifest.Replaces
		hookBase = existing.Base
	}

	description := strings.TrimSpace(parsed.Description)
	if description == "" {
		if existing != nil {
			description = existing.Manifest.Description
		} else {
			description = fmt.Sprintf("Hook %s", parsed.Slug)
		}
	}
	if serr := NoSecret("description", description); serr != nil {
		return toolErr("secret detected", serr.Error())
	}

	var matcherPtr *string
	if m := strings.TrimSpace(parsed.Matcher); m != "" {
		if serr := NoSecret("matcher", m); serr != nil {
			return toolErr("secret detected", serr.Error())
		}
		matcherPtr = &m
	}

	machines := parsed.Machines
	if !parsed.HasMachines && existing != nil {
		machines = slices.Clone(existing.Manifest.Machines)
	}

	if !utf8.ValidString(parsed.ScriptRaw) {
		return toolErr("invalid input", fmt.Sprintf("%s isn't valid UTF-8.", runName))
	}
	script, perr := catalog.PrepareEdit(parsed.ScriptRaw, false)
	if perr != nil {
		return toolErr("invalid input", fmt.Sprintf("Invalid script: %v.", perr))
	}
	if serr := store.CheckHookScript(script); serr != nil {
		return toolErr("invalid input", serr.Error())
	}
	if serr := NoSecret(runName, script); serr != nil {
		return toolErr("secret detected", serr.Error())
	}

	if parsed.Mode == catalog.HookModeCustom {
		replaces = nil
	}

	manifestText, err := store.HookManifestText(store.HookFields{
		Description: description,
		Mode:        parsed.Mode,
		Event:       parsed.Event,
		Events:      parsed.Events,
		Matcher:     matcherPtr,
		Run:         runName,
		Timeout:     parsed.Timeout,
		Harnesses:   parsed.Harnesses,
		Replaces:    replaces,
		Machines:    machines,
		Enabled:     true,
	})
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	if serr := NoSecret(store.HookManifestName, manifestText); serr != nil {
		return toolErr("secret detected", serr.Error())
	}

	baseBytes := len(manifestText) + len(script)
	if baseBytes > catalog.ProposalMaxBytes {
		return toolErr("invalid input", "The hook proposal's files come to more than 1 MB.")
	}
	carried, reason, msg := validateProposedHookFiles(runName, baseBytes, parsed.Files)
	if reason != "" {
		return toolErr(reason, msg)
	}

	stagedFiles := make([]stagedHookFile, 0, 2+len(carried))
	stagedFiles = append(stagedFiles,
		stagedHookFile{Path: store.HookManifestName, Content: manifestText, Executable: false},
		stagedHookFile{Path: runName, Content: script, Executable: true},
	)
	stagedFiles = append(stagedFiles, carried...)

	keyHash := sha256.New()
	_, wErr := keyHash.Write([]byte("hook\x00" + string(parsed.Slug) + "\x00"))
	ignoreErr(wErr)
	propFiles := make([]catalog.ProposalFile, 0, len(stagedFiles))
	fileNames := make([]string, 0, len(stagedFiles))
	warnings := make([]map[string]any, 0)
	for _, f := range stagedFiles {
		for _, flag := range scan.Scan(f.Content, scan.FormatOf(f.Path)) {
			warnings = append(warnings, map[string]any{
				"file":   f.Path,
				"line":   flag.Line,
				"label":  flag.Label,
				"reason": flag.Reason,
			})
		}
		execFlag := "0"
		if f.Executable {
			execFlag = "1"
		}
		_, fwErr := keyHash.Write([]byte(f.Path + "\x00" + execFlag + "\x00" + f.Content + "\x00"))
		ignoreErr(fwErr)
		fileNames = append(fileNames, f.Path)
		propFiles = append(propFiles, catalog.ProposalFile{
			Path:       f.Path,
			Content:    base64.StdEncoding.EncodeToString([]byte(f.Content)),
			Executable: f.Executable,
		})
	}

	np := catalog.NewProposal{
		Key:   hex.EncodeToString(keyHash.Sum(nil)[:16]),
		Kind:  catalog.ProposalHook,
		Name:  string(parsed.Slug),
		Files: propFiles,
		Found: "Proposed via MCP propose_hook",
	}
	stored, created, err := s.Writer.Proposals.SubmitAgent(machine, np, AgentStageMeta{
		HookBase: hookBase,
	}, nowUnix())
	if err != nil {
		var rerr *ProposalRefusalError
		if errors.As(err, &rerr) {
			switch rerr.Kind {
			case ProposalRefusedFull:
				return toolErr("proposal queue full", rerr.Message)
			case ProposalRefusedRule:
				return toolErr("invalid input", rerr.Message)
			case ProposalRefusedFailed:
				return toolErr("refused", rerr.Message)
			default:
				return toolErr("refused", rerr.Message)
			}
		}
		return toolErr("refused", err.Error())
	}
	if created {
		s.UIEvents.Bump()
	}
	origin := strings.TrimRight(s.Writer.Origin, "/")
	reviewURL := origin + "/hooks#hook-proposals"
	proposalsURL := origin + "/proposals"
	action := "create"
	if existing != nil {
		action = "edit"
	}
	return toolOK(map[string]any{
		"id":               stored.ID,
		"proposal_id":      stored.ID,
		"staged":           true,
		"committed":        false,
		"status":           "pending_owner_review",
		"action":           action,
		"duplicate":        !created,
		"name":             string(parsed.Slug),
		"hook_name":        string(parsed.Slug),
		"goes_to":          relFolder,
		"files":            fileNames,
		"scanner_warnings": warnings,
		"review_url":       reviewURL,
		"proposals_url":    proposalsURL,
		"next_step":        "Staged non-executable hook proposal outside git for owner passkey review. Agents cannot self-approve hooks.",
	})
}

func (s *State) bringInOneSkill(actor Actor, snap *Snapshot, name string) (string, string) {
	globalSkills := s.reviewGlobalSkillNames(snap.Catalog)
	for _, sk := range snap.Outside.Skills {
		if sk.Kept || sk.Name != name {
			continue
		}
		if sk.Blocked != "" {
			return "", sk.Blocked
		}
		if sk.Origin.Kind != store.OriginOwnFolder {
			return "", "Skill is linked from outside Mixtape; owner reviews on /skills#outside."
		}
		if _, exists := globalSkills[sk.Name]; exists {
			return "", "Mixtape already has a Global skill with that name; the owner compares them."
		}
		slug, serr := kernel.NewSlug(strings.ToLower(sk.Name))
		if serr != nil {
			return "", "Skill name is not a valid slug."
		}
		if string(slug) == harness.ClaudePluginName {
			return "", fmt.Sprintf("Skill name %q is reserved.", slug)
		}
		tree, terr := store.ReadSkillTreeSafe(s.Sources.Home, sk, false)
		if terr != nil {
			return "", terr.Error()
		}
		if len(tree.Skipped) > 0 {
			return "", "Skill folder contains symlinks or special files."
		}
		hasSkillMD := false
		for _, f := range tree.Files {
			if f.Rel == "SKILL.md" {
				hasSkillMD = true
			}
			if harness.StartsByItself(strings.Split(f.Rel, "/")) {
				return "", fmt.Sprintf("%s starts by itself when an agent loads a skill.", f.Rel)
			}
			if f.Executable {
				return "", fmt.Sprintf("%s is executable, so an agent can't bring it in; the owner can on the hub.", f.Rel)
			}
			if utf8.Valid(f.Bytes) {
				txt := string(f.Bytes)
				if nerr := NoSecret(f.Rel, txt); nerr != nil {
					return "", nerr.Error()
				}
				if _, msg, ok := checkAgentScan(actor, f.Rel, txt); !ok {
					return "", msg
				}
			}
		}
		if !hasSkillMD {
			return "", "Skill folder is missing SKILL.md."
		}
		relFolder := "skills/" + string(slug)
		outcome, cerr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{relFolder},
			Message: fmt.Sprintf("Bring skill %s into Mixtape via MCP", slug),
		}}, func() error {
			if werr := store.WriteTree(s.Sources.Knowledge, relFolder, tree); werr != nil {
				return werr
			}
			return store.InstallableFolder(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(relFolder)), "SKILL.md", s.Sources.Knowledge)
		})
		if cerr != nil {
			return "", cerr.Error()
		}
		return outcome.SHA, ""
	}
	return "", fmt.Sprintf("skill:%s isn't outside Mixtape any more, or can't come in plainly.", name)
}

func (s *State) bringInOneInstruction(actor Actor, snap *Snapshot, rest string) (string, string) {
	for _, oi := range snap.Outside.Instructions {
		if oi.Kept || oi.HasSecret || oi.Blocked != "" {
			continue
		}
		if oi.Kind.ID() != rest && oi.Key != rest {
			continue
		}
		text, rerr := store.ReadOutsideInstructionOwnText(s.Sources, oi.Path)
		if rerr != nil {
			return "", rerr.Error()
		}
		if nerr := NoSecret(oi.Shown, text); nerr != nil {
			return "", nerr.Error()
		}
		if _, msg, ok := checkAgentScan(actor, oi.Shown, text); !ok {
			return "", msg
		}
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			return "", "Instruction file has no extra text to merge."
		}
		outcome, cerr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{"AGENTS.md"},
			Message: fmt.Sprintf("Merge %s instructions into Global AGENTS.md via MCP", oi.Kind.ID()),
		}}, func() error {
			existingBytes, rerr := safefs.ReadBoundedRegular(filepath.Join(s.Sources.Knowledge, "AGENTS.md"), maxMCPFileBytes)
			if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				return rerr
			}
			existing := strings.TrimRight(string(existingBytes), "\r\n")
			merged := trimmed + "\n"
			if existing != "" {
				merged = existing + "\n\n" + trimmed + "\n"
			}
			prepared, perr := catalog.PrepareEdit(merged, false)
			if perr != nil {
				return perr
			}
			return store.WriteFileMode(s.Sources.Knowledge, "AGENTS.md", []byte(prepared), false)
		})
		if cerr != nil {
			return "", cerr.Error()
		}
		return outcome.SHA, ""
	}
	return "", fmt.Sprintf("instruction:%s isn't outside Mixtape any more, or can't come in plainly.", rest)
}

func (s *State) bringInOneProjectNote(actor Actor, snap *Snapshot, rest string) (string, string) {
	project, file, ok := strings.Cut(rest, "/")
	if !ok || project == "" || file == "" {
		return "", fmt.Sprintf("note:%s is not a valid note id.", rest)
	}
	if _, serr := kernel.NewSlug(project); serr != nil {
		return "", "Invalid project name in note id."
	}
	for _, pn := range snap.Outside.ProjectNotes {
		if pn.Kept || pn.Project != project {
			continue
		}
		if !slices.Contains(pn.Files, file) {
			continue
		}
		text, rerr := store.ReadStrayNote(s.Sources.Home, pn.Dir, file)
		if rerr != nil {
			return "", rerr.Error()
		}
		if nerr := NoSecret(file, text); nerr != nil {
			return "", nerr.Error()
		}
		if _, msg, okScan := checkAgentScan(actor, file, text); !okScan {
			return "", msg
		}
		rel := filepath.ToSlash(filepath.Join("memory", "projects", project, file))
		if _, serr := os.Lstat(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel))); serr == nil {
			return "", fmt.Sprintf("Mixtape already has %s; the owner compares them.", rel)
		}
		prepared, perr := catalog.PrepareEdit(text, false)
		if perr != nil {
			return "", perr.Error()
		}
		outcome, cerr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{rel},
			Message: fmt.Sprintf("Bring %s memory note %s into Mixtape via MCP", project, file),
		}}, func() error {
			return store.WriteFileMode(s.Sources.Knowledge, rel, []byte(prepared), false)
		})
		if cerr != nil {
			return "", cerr.Error()
		}
		return outcome.SHA, ""
	}
	return "", fmt.Sprintf("note:%s isn't outside Mixtape any more, or can't come in plainly.", rest)
}

func (s *State) bringInOneStrayNote(actor Actor, snap *Snapshot, rest string) (string, string) {
	idx := strings.LastIndexByte(rest, '/')
	if idx <= 0 || idx == len(rest)-1 {
		return "", fmt.Sprintf("stray-note:%s is not a valid note id.", rest)
	}
	folderKey, file := rest[:idx], rest[idx+1:]
	for _, sn := range snap.Outside.StrayNotes {
		if sn.Kept || sn.Key != folderKey {
			continue
		}
		if !slices.Contains(sn.Files, file) {
			continue
		}
		text, rerr := store.ReadStrayNote(s.Sources.Home, sn.Dir, file)
		if rerr != nil {
			return "", rerr.Error()
		}
		if nerr := NoSecret(file, text); nerr != nil {
			return "", nerr.Error()
		}
		if _, msg, okScan := checkAgentScan(actor, file, text); !okScan {
			return "", msg
		}
		slug := noteSlugFromFile(file)
		rel := "memory/" + slug + ".md"
		if _, serr := os.Lstat(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel))); serr == nil {
			return "", fmt.Sprintf("Mixtape already has Global %s; the owner compares them.", rel)
		}
		prepared, perr := catalog.PrepareEdit(text, false)
		if perr != nil {
			return "", perr.Error()
		}
		outcome, cerr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{rel},
			Message: fmt.Sprintf("Bring stray note %s into Global memory via MCP", file),
		}}, func() error {
			return store.WriteFileMode(s.Sources.Knowledge, rel, []byte(prepared), false)
		})
		if cerr != nil {
			return "", cerr.Error()
		}
		return outcome.SHA, ""
	}
	return "", fmt.Sprintf("stray-note:%s isn't outside Mixtape any more, or can't come in plainly.", rest)
}

func (s *State) bringInOneSubagent(actor Actor, snap *Snapshot, name string) (string, string) {
	for _, sa := range snap.Outside.Subagents {
		if sa.Kept || sa.Name != name || sa.State.Kind != store.SubagentStateNew {
			continue
		}
		if sa.HasSecret {
			return "", "Holds what looks like a secret; secrets never go in git."
		}
		slug, serr := kernel.NewSlug(sa.Name)
		if serr != nil {
			return "", "Subagent name is not a valid slug."
		}
		text, rerr := store.OutsideSubagentText(sa)
		if rerr != nil {
			return "", rerr.Error()
		}
		if nerr := NoSecret(sa.Shown, text); nerr != nil {
			return "", nerr.Error()
		}
		if _, msg, okScan := checkAgentScan(actor, sa.Shown, text); !okScan {
			return "", msg
		}
		rel := store.SubagentRel(slug)
		outcome, cerr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{rel},
			Message: fmt.Sprintf("Bring subagent %s into Mixtape via MCP", slug),
		}}, func() error {
			return store.WriteFileMode(s.Sources.Knowledge, rel, []byte(text), false)
		})
		if cerr != nil {
			return "", cerr.Error()
		}
		return outcome.SHA, ""
	}
	return "", fmt.Sprintf("subagent:%s isn't outside Mixtape any more, or can't come in plainly.", name)
}

func (s *State) bringInOneMCP(actor Actor, snap *Snapshot, name string) (string, string) {
	mixtapeMCP := s.reviewMixtapeMCPNames(snap.Catalog)
	if _, exists := mixtapeMCP[name]; exists {
		return "", fmt.Sprintf("%s is in Mixtape already.", name)
	}
	var copies []store.OutsideServer
	for _, o := range snap.Outside.MCP {
		if !o.Kept && o.Name == name {
			copies = append(copies, o)
		}
	}
	if len(copies) == 0 {
		return "", fmt.Sprintf("mcp:%s isn't outside Mixtape any more, or can't come in plainly.", name)
	}
	in, errWhy := outsideMCPServerInput(copies)
	if errWhy != "" {
		return "", errWhy
	}
	cur, rerr := store.ReadMCPFile(s.Sources.Knowledge)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return "", rerr.Error()
	}
	updated, uerr := store.UpsertMCPServer(cur, in)
	if uerr != nil {
		return "", uerr.Error()
	}
	if store.MCPHoldsKey(updated) {
		return "", "Its config holds what looks like a key, so only the owner can import it into Secrets."
	}
	outcome, cerr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{catalog.MCPFile},
		Message: fmt.Sprintf("Bring MCP server %s into Mixtape via MCP", in.Name),
	}}, func() error {
		return store.WriteFileMode(s.Sources.Knowledge, catalog.MCPFile, []byte(updated), false)
	})
	if cerr != nil {
		return "", cerr.Error()
	}
	return outcome.SHA, ""
}

func (s *State) toolBringIn(machine string, args map[string]any) ToolOutcome {
	if s.Writer == nil {
		return toolErr("read-only hub", "This hub is read-only.")
	}
	wantAll, _ := boolArg(args, "all")
	ids, _ := strSliceArg(args, "ids")
	if wantAll {
		listed := s.toolListReviewItems()
		if !listed.OK {
			return listed
		}
		if obj, ok := listed.Value.(map[string]any); ok {
			if rawItems, okItems := obj["items"].([]map[string]any); okItems {
				ids = nil
				for _, it := range rawItems {
					if it["fix"] == "bring_in" {
						if idStr, okID := it["id"].(string); okID && idStr != "" {
							ids = append(ids, idStr)
						}
					}
				}
			}
		}
	}
	if len(ids) == 0 {
		return toolErr("invalid input", "Pass `ids` from list_review_items or `all: true`.")
	}
	if len(ids) > 200 {
		return toolErr("invalid input", "At most 200 ids at once.")
	}

	snap, err := s.Snapshot()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	actor := AgentActor(machine)
	var (
		broughtIn       []string
		commits         []string
		stagedProposals []map[string]any
		left            []map[string]any
	)
	seen := map[string]struct{}{}
	recordBring := func(id, sha, why string) {
		if why != "" {
			left = append(left, map[string]any{"id": id, "reason": why, "why": why})
			return
		}
		broughtIn = append(broughtIn, id)
		if sha != "" {
			commits = append(commits, sha)
		}
	}

	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		kind, rest, hasColon := strings.Cut(id, ":")
		if !hasColon {
			left = append(left, map[string]any{"id": id, "reason": fmt.Sprintf("%s isn't an id list_review_items gave.", id)})
			continue
		}
		switch kind {
		case "skill":
			sha, why := s.bringInOneSkill(actor, snap, rest)
			recordBring(id, sha, why)
		case "instruction":
			sha, why := s.bringInOneInstruction(actor, snap, rest)
			recordBring(id, sha, why)
		case "note":
			sha, why := s.bringInOneProjectNote(actor, snap, rest)
			recordBring(id, sha, why)
		case "stray-note":
			sha, why := s.bringInOneStrayNote(actor, snap, rest)
			recordBring(id, sha, why)
		case "subagent":
			sha, why := s.bringInOneSubagent(actor, snap, rest)
			recordBring(id, sha, why)
		case "mcp":
			sha, why := s.bringInOneMCP(actor, snap, rest)
			recordBring(id, sha, why)
		case "hook":
			matched := false
			for _, hk := range snap.Outside.Hooks {
				if hk.Kept || hk.Name != rest {
					continue
				}
				matched = true
				// Hooks brought in by an agent are ALWAYS staged as non-executable proposals, never committed live!
				manifestText, merr := store.HookManifestForOutside(hk, s.HubName)
				scriptText := store.HookScriptForOutside(hk)
				if merr != nil || NoSecret("hook.toml", manifestText) != nil || NoSecret("run.sh", scriptText) != nil {
					left = append(left, map[string]any{"id": id, "reason": "Requires owner import on the hub."})
					break
				}
				slug, serr := kernel.NewSlug(strings.ToLower(hk.Name))
				if serr != nil {
					left = append(left, map[string]any{"id": id, "reason": "Hook name is not a valid slug."})
					break
				}
				sum := sha256.Sum256([]byte("bring-hook\x00" + string(slug) + "\x00" + manifestText + "\x00" + scriptText))
				np := catalog.NewProposal{
					Key:  hex.EncodeToString(sum[:16]),
					Kind: catalog.ProposalHook,
					Name: string(slug),
					Files: []catalog.ProposalFile{
						{Path: "hook.toml", Content: base64.StdEncoding.EncodeToString([]byte(manifestText)), Executable: false},
						{Path: store.HookScriptName, Content: base64.StdEncoding.EncodeToString([]byte(scriptText)), Executable: true},
					},
					Found: hk.Config,
				}
				stored, created, perr := s.Writer.Proposals.SubmitAgent(machine, np, AgentStageMeta{}, nowUnix())
				if perr != nil {
					left = append(left, map[string]any{"id": id, "reason": perr.Error()})
					break
				}
				if created {
					s.UIEvents.Bump()
				}
				stagedProposals = append(stagedProposals, map[string]any{
					"id":     stored.ID,
					"item":   id,
					"status": "pending_owner_review",
				})
				break
			}
			if !matched {
				left = append(left, map[string]any{"id": id, "reason": fmt.Sprintf("%s isn't outside Mixtape any more.", id)})
			}
		default:
			left = append(left, map[string]any{"id": id, "reason": fmt.Sprintf("%s isn't an id list_review_items gave.", id)})
		}
	}

	syncing := s.Writer.Delegation != nil && s.Writer.Delegation.IsActive(nowUnix())
	if len(commits) > 0 && syncing {
		NudgeSync(s)
	}
	return toolOK(map[string]any{
		"committed":        len(commits) > 0,
		"brought_in":       broughtIn,
		"commits":          commits,
		"staged_proposals": stagedProposals,
		"left":             left,
		"syncing":          syncing,
	})
}

func (s *State) toolRequestSecretLink(machine string, args map[string]any) ToolOutcome {
	if s.Writer == nil || s.Gateway == nil {
		return toolErr("gateway off", "The hub's MCP gateway isn't enabled.")
	}
	note := strings.TrimSpace(strArg(args, "note"))
	keyName := strings.TrimSpace(strArg(args, "key_name"))
	oauthServer := strings.TrimSpace(strArg(args, "oauth_server"))
	var kind gateway.ConnectKind
	switch {
	case keyName != "":
		if !gateway.ValidKeyName(keyName) {
			return toolErr("bad key_name", "key_name must be lowercase letters, digits, '.', '-' or '_', up to 64 bytes.")
		}
		kind = gateway.ConnectKind{Kind: "secret", KeyName: keyName}
	case oauthServer != "":
		sv, ok := s.Gateway.Servers()[oauthServer]
		if !ok || sv == nil || !sv.IsOAuth() {
			return toolErr("not oauth server", fmt.Sprintf("No OAuth2 MCP server named %q in the latest signed update.", oauthServer))
		}
		kind = gateway.ConnectKind{Kind: "oauth", Server: oauthServer}
	default:
		return toolErr("missing target", "Pass either `key_name` (a keystore secret name) or `oauth_server` (an OAuth2 server slug).")
	}
	link := s.Gateway.OAuth.CreateConnectLink(kind, machine, note)
	connectURL := fmt.Sprintf("%s/mcp/connect/%s", strings.TrimRight(s.Writer.Origin, "/"), link.ID)
	return toolOK(map[string]any{
		"link_id":      link.ID,
		"connect_url":  connectURL,
		"expires_at":   link.ExpiresAt,
		"instructions": "Give connect_url to the owner so they can enter the secret or finish OAuth in their hub browser without pasting secrets into chat.",
	})
}

// ---------------------------------------------------------------- Artifact MCP Tools (7)

func (s *State) artifactMCPCtx(machine string) (artifacts.ArtifactStore, artifacts.Publisher, ToolOutcome, bool) {
	st := s.ArtifactsActive()
	if st == nil {
		return nil, artifacts.Publisher{}, toolErr("artifacts off", "Artifacts is off on this hub; the owner can turn it on in Settings."), false
	}
	return st, artifacts.AgentPublisher(machine), ToolOutcome{}, true
}

func artifactStoreErrToTool(err error) ToolOutcome {
	var se artifacts.StoreError
	if errors.As(err, &se) {
		reason := "refused"
		switch se.Kind {
		case artifacts.StoreErrRefused:
			reason = "refused"
		case artifacts.StoreErrNotFound:
			reason = "not found"
		case artifacts.StoreErrInvalid:
			reason = "invalid input"
		case artifacts.StoreErrSecret:
			reason = "secret detected"
		case artifacts.StoreErrQuota:
			reason = "quota"
		case artifacts.StoreErrConflict:
			reason = "conflict"
		case artifacts.StoreErrIO:
			return toolErr("store failed", "The artifact store failed; nothing changed.")
		}
		return toolErr(reason, se.Error())
	}
	return toolErr("refused", err.Error())
}

func liveShareCount(st artifacts.ArtifactStore, slug artifacts.SiteSlug) int {
	shares, err := st.Shares(slug)
	if err != nil {
		return 0
	}
	now := nowUnix()
	count := 0
	for _, sh := range shares {
		if sh.Live(now) {
			count++
		}
	}
	return count
}

func pickArtifactVersion(a *artifacts.Artifact, requested *uint32) (artifacts.VersionNo, error) {
	if requested != nil {
		v, ok := artifacts.NewVersionNo(*requested)
		if !ok || v.Get() > a.Latest {
			return 0, fmt.Errorf("there is no version %d", *requested)
		}
		return v, nil
	}
	if a.Live != nil {
		return *a.Live, nil
	}
	if a.Preview != nil {
		return *a.Preview, nil
	}
	v, ok := artifacts.NewVersionNo(a.Latest)
	if !ok {
		return 0, errors.New("this artifact has no version yet")
	}
	return v, nil
}

func (s *State) artifactLinks(slug artifacts.SiteSlug, version *artifacts.VersionNo) map[string]any {
	hub := ""
	if s.Writer != nil {
		hub = strings.TrimRight(s.Writer.Origin, "/")
	}
	out := map[string]any{
		"page":           fmt.Sprintf("%s/artifacts/%s", hub, slug),
		"live":           fmt.Sprintf("%s/a/%s/", hub, slug),
		"mirror":         fmt.Sprintf("~/.local/share/mixtape/artifacts/%s/live", slug),
		"mirror_preview": fmt.Sprintf("~/.local/share/mixtape/artifacts/%s/preview", slug),
	}
	if version != nil {
		out["version"] = fmt.Sprintf("%s/a/%s--v%d/", hub, slug, version.Get())
	}
	return out
}

func (s *State) toolListArtifacts(machine string) ToolOutcome {
	st, _, errOut, ok := s.artifactMCPCtx(machine)
	if !ok {
		return errOut
	}
	list, err := st.List(false)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	rows := make([]map[string]any, 0, len(list))
	for _, a := range list {
		sum := artifacts.ArtifactSummaryOf(a, liveShareCount(st, a.Slug))
		raw, merr := json.Marshal(sum)
		if merr != nil {
			continue
		}
		row := map[string]any{}
		if uerr := json.Unmarshal(raw, &row); uerr != nil {
			continue
		}
		row["links"] = s.artifactLinks(a.Slug, nil)
		rows = append(rows, row)
	}
	return toolOK(map[string]any{"count": len(rows), "artifacts": rows})
}

func (s *State) toolReadArtifact(machine string, args map[string]any) ToolOutcome {
	st, by, errOut, ok := s.artifactMCPCtx(machine)
	if !ok {
		return errOut
	}
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	art, err := st.Get(slug)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionRead{}, art, 0); mayErr != nil {
		return artifactStoreErrToTool(mayErr)
	}
	if art == nil {
		return toolErr("not found", "Artifact not found.")
	}
	var reqVer *uint32
	if vn, hasV := intArg(args, "version"); hasV && vn > 0 && vn <= math.MaxUint32 {
		u := uint32(vn)
		reqVer = &u
	}
	v, err := pickArtifactVersion(art, reqVer)
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	m, err := st.Manifest(slug, v)
	if err != nil || m == nil {
		return toolErr("not found", fmt.Sprintf("There is no version %d.", v.Get()))
	}
	const maxArtifactVersionsShown = 20
	versions := make([]map[string]any, 0)
	for n := art.Latest; n >= 1 && len(versions) < maxArtifactVersionsShown; n-- {
		vn, okVer := artifacts.NewVersionNo(n)
		if !okVer {
			continue
		}
		vm, verr := st.Manifest(slug, vn)
		if verr != nil || vm == nil {
			continue
		}
		versions = append(versions, map[string]any{
			"version":     vn,
			"message":     vm.Message,
			"by":          vm.By,
			"at":          vm.At,
			"files":       len(vm.Files),
			"total_bytes": vm.TotalBytes,
		})
	}
	files := make([]map[string]any, 0, len(m.Files))
	for _, f := range m.Files {
		files = append(files, map[string]any{"path": f.Path, "size": f.Size, "mime": f.MIME})
	}
	sort.Slice(files, func(i, j int) bool {
		return fmt.Sprint(files[i]["path"]) < fmt.Sprint(files[j]["path"])
	})
	return toolOK(map[string]any{
		"artifact": art,
		"shares":   liveShareCount(st, slug),
		"versions": versions,
		"version":  v,
		"message":  m.Message,
		"files":    files,
		"links":    s.artifactLinks(slug, &v),
	})
}

func (s *State) toolReadArtifactFile(machine string, args map[string]any) ToolOutcome {
	st, by, errOut, ok := s.artifactMCPCtx(machine)
	if !ok {
		return errOut
	}
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	art, err := st.Get(slug)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionRead{}, art, 0); mayErr != nil {
		return artifactStoreErrToTool(mayErr)
	}
	if art == nil {
		return toolErr("not found", "Artifact not found.")
	}
	var reqVer *uint32
	if vn, hasV := intArg(args, "version"); hasV && vn > 0 && vn <= math.MaxUint32 {
		u := uint32(vn)
		reqVer = &u
	}
	v, err := pickArtifactVersion(art, reqVer)
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	m, err := st.Manifest(slug, v)
	if err != nil || m == nil {
		return toolErr("not found", fmt.Sprintf("There is no version %d.", v.Get()))
	}
	fp, err := artifacts.NewFilePath(strings.TrimLeft(strings.TrimSpace(strArg(args, "path")), "/"))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	entry, exists := m.Files[fp]
	if !exists {
		return toolErr("not found", fmt.Sprintf("Version %d has no %s.", v.Get(), fp))
	}
	if !artifacts.IsTextMIME(entry.MIME) {
		return toolErr("invalid input", fmt.Sprintf("%s isn't text (%s); open it in the hub instead.", fp, entry.MIME))
	}
	if entry.Size > maxMCPArtifactReadBytes {
		return toolErr("invalid input", fmt.Sprintf("%s is over 1 MiB; open it in the hub instead.", fp))
	}
	rc, err := st.OpenBlob(entry.Blob)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	defer func() { ignoreErr(rc.Close()) }()
	data, err := io.ReadAll(io.LimitReader(rc, maxMCPArtifactReadBytes))
	if err != nil {
		return toolErr("store failed", "Couldn't read artifact file.")
	}
	return toolOK(map[string]any{
		"slug":    slug,
		"version": v,
		"path":    fp,
		"mime":    entry.MIME,
		"content": string(data),
	})
}

func isArtifactConfigPath(p string) bool {
	return slices.Contains(artifacts.ConfigFiles, p)
}

func artifactConfigToJSON(cfg artifacts.SiteConfig) *string {
	obj := map[string]any{
		"clean_urls": cfg.CleanURLs,
		"listing":    cfg.Listing,
	}
	if cfg.Fallback != nil {
		obj["fallback"] = cfg.Fallback.String()
	}
	if len(cfg.Redirects) > 0 {
		reds := make([]map[string]any, 0, len(cfg.Redirects))
		for _, r := range cfg.Redirects {
			reds = append(reds, map[string]any{
				"from":   r.From.String(),
				"to":     r.To,
				"status": r.Status,
			})
		}
		obj["redirects"] = reds
	}
	if len(cfg.Headers) > 0 {
		hdrs := make([]map[string]any, 0, len(cfg.Headers))
		for _, hr := range cfg.Headers {
			pairs := make([]map[string]string, 0, len(hr.Headers))
			for _, hp := range hr.Headers {
				pairs = append(pairs, map[string]string{
					"key":   hp.Header.Name(),
					"value": hp.Value,
				})
			}
			hdrs = append(hdrs, map[string]any{
				"source":  hr.Source.String(),
				"headers": pairs,
			})
		}
		obj["headers"] = hdrs
	}
	metaObj := map[string]any{}
	if cfg.Meta.Title != "" {
		metaObj["title"] = cfg.Meta.Title
	}
	if cfg.Meta.Description != "" {
		metaObj["description"] = cfg.Meta.Description
	}
	if cfg.Meta.Favicon != nil {
		metaObj["favicon"] = cfg.Meta.Favicon.String()
	}
	if len(metaObj) > 0 {
		obj["meta"] = metaObj
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	s := string(raw)
	return &s
}

func (s *State) toolPublishArtifact(machine string, args map[string]any) ToolOutcome {
	st, by, errOut, ok := s.artifactMCPCtx(machine)
	if !ok {
		return errOut
	}
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	target := artifacts.TargetLive
	if strings.EqualFold(strings.TrimSpace(strArg(args, "target")), "preview") {
		target = artifacts.TargetPreview
	}
	existing, err := st.Get(slug)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionPublish{Target: target}, existing, liveShareCount(st, slug)); mayErr != nil {
		return artifactStoreErrToTool(mayErr)
	}

	var baseVer *uint32
	if rawBase, hasBase := args["base_version"]; hasBase && rawBase != nil {
		bn, okInt := intArg(args, "base_version")
		if !okInt || bn < 1 || bn > math.MaxUint32 {
			return toolErr("invalid input", "base_version must be >= 1.")
		}
		u := uint32(bn)
		baseVer = &u
	}
	deletePaths, hasDel := strSliceArg(args, "delete_paths")
	if !hasDel && args["delete_paths"] != nil {
		return toolErr("invalid input", "`delete_paths` must be an array of paths.")
	}
	if len(deletePaths) > 0 && baseVer == nil {
		return toolErr("invalid input", "delete_paths needs a base_version to delete from.")
	}

	var rawFiles []any
	if rf, exists := args["files"]; exists && rf != nil {
		arr, okArr := rf.([]any)
		if !okArr {
			return toolErr("invalid input", "`files` must be an array.")
		}
		rawFiles = arr
	}
	if len(rawFiles) == 0 && baseVer == nil {
		return toolErr("invalid input", "A version needs at least one file.")
	}

	type decodedArtifactFile struct {
		path string
		data []byte
	}
	decoded := make([]decodedArtifactFile, 0, len(rawFiles))
	var totalBytes uint64
	for _, it := range rawFiles {
		obj, ook := it.(map[string]any)
		if !ook {
			return toolErr("invalid input", "Each file must be an object with path and content.")
		}
		p := strings.TrimLeft(strings.TrimSpace(strArg(obj, "path")), "/")
		if !isArtifactConfigPath(p) {
			if _, ferr := artifacts.NewFilePath(p); ferr != nil {
				return toolErr("invalid input", ferr.Error())
			}
		}
		content := strArg(obj, "content")
		enc := strings.ToLower(strings.TrimSpace(strArg(obj, "encoding")))
		var data []byte
		switch enc {
		case "", "utf8", "utf-8", "text":
			data = []byte(content)
		case "base64":
			var derr error
			data, derr = base64.StdEncoding.DecodeString(strings.TrimSpace(content))
			if derr != nil {
				return toolErr("invalid input", fmt.Sprintf("%s isn't valid base64.", p))
			}
		default:
			return toolErr("invalid input", fmt.Sprintf("%q isn't an encoding; use utf8 or base64.", enc))
		}
		totalBytes += uint64(len(data))
		if totalBytes > artifacts.MaxInlineMCPBytes {
			return toolErr("invalid input", "Inline MCP publish exceeds 8 MiB limit.")
		}
		if isArtifactConfigPath(p) || artifacts.IsTextMIME(artifacts.MIMEForPath(p)) {
			if utf8.Valid(data) {
				if serr := NoSecret(p, string(data)); serr != nil {
					return toolErr("secret detected", serr.Error())
				}
			}
		}
		decoded = append(decoded, decodedArtifactFile{path: p, data: data})
	}

	fileMap := map[string]artifacts.WireFile{}
	var configPtr *string
	if baseVer != nil {
		if existing == nil {
			return toolErr("invalid input", "There is no base version yet.")
		}
		bv, perr := pickArtifactVersion(existing, baseVer)
		if perr != nil {
			return toolErr("invalid input", perr.Error())
		}
		bm, merr := st.Manifest(slug, bv)
		if merr != nil || bm == nil {
			return toolErr("not found", fmt.Sprintf("There is no version %d.", bv.Get()))
		}
		for fp, fe := range bm.Files {
			ps := fp.String()
			fileMap[ps] = artifacts.WireFile{
				Path:   ps,
				SHA256: fe.Blob,
				Size:   fe.Size,
			}
		}
		configPtr = artifactConfigToJSON(bm.Config)
		for _, rawDel := range deletePaths {
			d := strings.TrimLeft(strings.TrimSpace(rawDel), "/")
			if _, exists := fileMap[d]; !exists {
				return toolErr("invalid input", fmt.Sprintf("Version %d has no %s.", *baseVer, d))
			}
			delete(fileMap, d)
		}
	}

	for _, df := range decoded {
		if isArtifactConfigPath(df.path) {
			if !utf8.Valid(df.data) {
				return toolErr("invalid input", fmt.Sprintf("%s isn't UTF-8 text.", df.path))
			}
			cfgStr := string(df.data)
			configPtr = &cfgStr
			continue
		}
		blobID, perr := st.PutBlob(by, nil, artifacts.MaxFileBytes, bytes.NewReader(df.data))
		if perr != nil {
			return artifactStoreErrToTool(perr)
		}
		fileMap[df.path] = artifacts.WireFile{
			Path:   df.path,
			SHA256: blobID,
			Size:   uint64(len(df.data)),
		}
	}

	wireFiles := make([]artifacts.WireFile, 0, len(fileMap))
	for _, wf := range fileMap {
		wireFiles = append(wireFiles, wf)
	}
	sort.Slice(wireFiles, func(i, j int) bool { return wireFiles[i].Path < wireFiles[j].Path })

	var titlePtr *string
	if t := strings.TrimSpace(strArg(args, "title")); t != "" {
		titlePtr = &t
	}
	var msgPtr *string
	if m := strings.TrimSpace(strArg(args, "message")); m != "" {
		msgPtr = &m
	}
	started, err := st.Start(by, artifacts.PublishStart{
		Slug:    string(slug),
		Title:   titlePtr,
		Files:   wireFiles,
		Config:  configPtr,
		Message: msgPtr,
		Target:  target,
	})
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	if len(started.Missing) > 0 {
		return toolErr("invalid input", "Some of the base version's files aren't in the store any more; publish them again.")
	}
	pub, err := st.Finish(by, artifacts.PublishFinish{Draft: started.Draft})
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	return toolOK(map[string]any{
		"published": pub,
		"links":     s.artifactLinks(slug, &pub.Version),
	})
}

func (s *State) toolPromoteArtifact(machine string, args map[string]any) ToolOutcome {
	st, by, errOut, ok := s.artifactMCPCtx(machine)
	if !ok {
		return errOut
	}
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	vn, hasV := intArg(args, "version")
	if !hasV || vn < 1 || vn > math.MaxUint32 {
		return toolErr("invalid input", "version must be >= 1.")
	}
	v, vok := artifacts.NewVersionNo(uint32(vn))
	if !vok {
		return toolErr("invalid input", "Invalid version number.")
	}
	art, err := st.Promote(by, slug, v)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	return toolOK(map[string]any{
		"artifact": art,
		"links":    s.artifactLinks(slug, &v),
	})
}

func (s *State) toolListArtifactComments(machine string, args map[string]any) ToolOutcome {
	st, by, errOut, ok := s.artifactMCPCtx(machine)
	if !ok {
		return errOut
	}
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	art, err := st.Get(slug)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionRead{}, art, 0); mayErr != nil {
		return artifactStoreErrToTool(mayErr)
	}
	comments, err := st.Comments(slug)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	verFilter, hasVer := intArg(args, "version")
	unresolvedOnly, _ := boolArg(args, "unresolved_only")
	out := make([]artifacts.Comment, 0, len(comments))
	for _, c := range comments {
		if hasVer && int64(c.Version.Get()) != verFilter {
			continue
		}
		if unresolvedOnly && c.Resolved {
			continue
		}
		out = append(out, c)
	}
	return toolOK(map[string]any{"count": len(out), "comments": out})
}

func (s *State) toolReplyArtifactComment(machine string, args map[string]any) ToolOutcome {
	st, by, errOut, ok := s.artifactMCPCtx(machine)
	if !ok {
		return errOut
	}
	if resolve, _ := boolArg(args, "resolve"); resolve {
		return toolErr("refused", "Only the owner can resolve artifact comments.")
	}
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	commentID := strings.TrimSpace(strArg(args, "comment_id"))
	body := strings.TrimSpace(strArg(args, "body"))
	if commentID == "" || body == "" {
		return toolErr("invalid input", "comment_id and body are required.")
	}
	comments, err := st.Comments(slug)
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	var parent *artifacts.Comment
	for _, c := range comments {
		if c.ID == commentID {
			cp := c
			parent = &cp
			break
		}
	}
	if parent == nil {
		return toolErr("not found", "That comment isn't there any more.")
	}
	replyTo := commentID
	var pathPtr *string
	if parent.Path != nil {
		ps := string(*parent.Path)
		pathPtr = &ps
	}
	created, err := st.AddComment(by, slug, artifacts.NewComment{
		Version: parent.Version,
		Path:    pathPtr,
		Body:    body,
		ReplyTo: &replyTo,
	})
	if err != nil {
		return artifactStoreErrToTool(err)
	}
	return toolOK(created)
}
