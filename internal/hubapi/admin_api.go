package hubapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// requireCLI enforces a live CLI admin token (`Authorization: Bearer`) on all
// `/api/admin/*` routes. Returns 403 on a read-only hub and 401 when missing/revoked.
func (s *State) requireCLI(w http.ResponseWriter, r *http.Request) (webauth.CLIAuth, bool) {
	if s.Writer == nil || s.Writer.Tokens == nil {
		writeJSONError(w, http.StatusForbidden, "This hub is read-only, so it has no CLI tokens and changes nothing.")
		return webauth.CLIAuth{}, false
	}
	auth, ok := s.Writer.Tokens.Check(r.Header)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "Invalid or missing CLI token. Create one in Settings → CLI tokens, then run `mxtp login <hub-url>`.")
		return webauth.CLIAuth{}, false
	}
	return auth, true
}

// SavedResponse is the canonical JSON answer returned by mutating `/api/admin/*` routes.
type SavedResponse struct {
	Committed    bool     `json:"committed"`
	CommitSHA    *string  `json:"commit_sha,omitempty"`
	Files        []string `json:"files"`
	Sent         bool     `json:"sent"`
	Update       *uint64  `json:"update,omitempty"`
	NeedsPasskey bool     `json:"needs_passkey"`
	Reasons      []string `json:"reasons,omitempty"`
	HubURL       string   `json:"hub_url"`
	Message      string   `json:"message"`
}

func (s *State) writeSavedResponse(ctx context.Context, w http.ResponseWriter, outcome store.ChangeOutcome, files []string) {
	hubURL := ""
	if s.Writer != nil {
		hubURL = s.Writer.Origin
	}
	if files == nil {
		files = []string{}
	}
	out := SavedResponse{
		Files:   files,
		HubURL:  hubURL,
		Message: "Nothing changed.",
	}
	if !outcome.Committed {
		writeJSON(w, http.StatusOK, out)
		return
	}
	sha := outcome.SHA
	out.Committed = true
	out.CommitSHA = &sha

	ar := TryAutoRelease(ctx, s)
	switch ar.Status {
	case AutoReleaseReleased:
		n := ar.Number
		out.Sent = true
		out.Update = &n
		out.Message = fmt.Sprintf("Saved to hub and sent to your machines as update %d.", n)
	case AutoReleaseUpToDate:
		out.Message = "Saved to hub; your machines already have it."
	case AutoReleaseNeedsPasskey:
		out.NeedsPasskey = true
		out.Reasons = ar.Reasons
		out.Message = fmt.Sprintf("Saved to hub. Your passkeys changed, so the next update needs your passkey: open %s/settings#updates.", hubURL)
	case AutoReleaseFailed:
		out.Reasons = []string{ar.Err}
		out.Message = fmt.Sprintf("Saved to hub. Background sync sends it once it can: %s", ar.Err)
	case AutoReleaseNotDelegated:
		out.NeedsPasskey = true
		out.Message = fmt.Sprintf("Saved to hub. Background sync is paused: resume it with your passkey at %s/settings#sync.", hubURL)
	}
	writeJSON(w, http.StatusOK, out)
}

func writeToolOutcomeAsAdmin(w http.ResponseWriter, out ToolOutcome) {
	if out.OK {
		writeJSON(w, http.StatusOK, out.Value)
		return
	}
	if out.Unknown {
		writeJSONError(w, http.StatusNotFound, "Unknown.")
		return
	}
	status := http.StatusConflict
	switch out.AuditReason {
	case "not found":
		status = http.StatusNotFound
	case "invalid arguments", "invalid input", "secret detected":
		status = http.StatusBadRequest
	case "read-only hub":
		status = http.StatusForbidden
	case "forbidden":
		status = http.StatusUnauthorized
	}
	if strings.Contains(strings.ToLower(out.Message), "not found") {
		status = http.StatusNotFound
	}
	writeJSONError(w, status, out.Message)
}

func writeRefusalAsAdmin(w http.ResponseWriter, ref *writeOpRefusal) {
	status := http.StatusConflict
	switch ref.reason {
	case "not found":
		status = http.StatusNotFound
	case "invalid arguments", "invalid input", "secret detected":
		status = http.StatusBadRequest
	case "read-only hub":
		status = http.StatusForbidden
	case "forbidden":
		status = http.StatusUnauthorized
	}
	writeJSONError(w, status, ref.message)
}

// ---------------------------------------------------------------- Skills Admin APIs

// HandleAdminSkillsList serves `GET /api/admin/skills`.
func (s *State) HandleAdminSkillsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolListSkills(map[string]any{"scope": r.URL.Query().Get("scope")}))
}

// HandleAdminSkillGet serves `GET /api/admin/skills/{home}/{name}`.
func (s *State) HandleAdminSkillGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	args := map[string]any{
		"scope": r.PathValue("home"),
		"name":  r.PathValue("name"),
	}
	if f := r.URL.Query().Get("file"); f != "" {
		args["file"] = f
	}
	writeToolOutcomeAsAdmin(w, s.toolReadSkill(args))
}

// HandleAdminSkillPut serves `PUT /api/admin/skills/{home}/{name}`.
func (s *State) HandleAdminSkillPut(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	body := map[string]any{}
	if err := decodeBoundedJSON(r, DefaultMaxJSONBody, &body); err != nil || body == nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid skill payload.")
		return
	}
	body["scope"] = r.PathValue("home")
	body["name"] = r.PathValue("name")
	res, ref := s.opUpsertSkill(CLIActor(auth), body)
	if ref != nil {
		writeRefusalAsAdmin(w, ref)
		return
	}
	s.writeSavedResponse(r.Context(), w, res.outcome, res.files)
}

// HandleAdminSkillDelete serves `DELETE /api/admin/skills/{home}/{name}`.
func (s *State) HandleAdminSkillDelete(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	res, ref := s.opDeleteSkill(CLIActor(auth), map[string]any{
		"scope": r.PathValue("home"),
		"name":  r.PathValue("name"),
	})
	if ref != nil {
		writeRefusalAsAdmin(w, ref)
		return
	}
	s.writeSavedResponse(r.Context(), w, res.outcome, res.files)
}

// HandleAdminSkillAgents serves `POST /api/admin/skills/{home}/{name}/agents`.
func (s *State) HandleAdminSkillAgents(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	body := map[string]any{}
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &body); err != nil || body == nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	body["scope"] = r.PathValue("home")
	body["name"] = r.PathValue("name")
	res, ref := s.opSetSkillAgents(CLIActor(auth), body)
	if ref != nil {
		writeRefusalAsAdmin(w, ref)
		return
	}
	s.writeSavedResponse(r.Context(), w, res.outcome, res.files)
}

// HandleAdminSkillMachinesGet serves `GET /api/admin/skills/{home}/{name}/machines`.
func (s *State) HandleAdminSkillMachinesGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	home, err := s.parseSkillHomeArg(r.PathValue("home"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "That isn't a skill name.")
		return
	}
	cat, err := s.Catalog()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}
	var sk *catalog.Skill
	for _, item := range cat.Skills {
		if item.Home == home && item.Name == slug {
			cp := item
			sk = &cp
			break
		}
	}
	if sk == nil {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Skill %s isn't in %s.", slug, home.Key()))
		return
	}
	pl := cat.Placements.Of(sk.Home, sk.Name)
	writeJSON(w, http.StatusOK, map[string]any{
		"skill":        string(sk.Name),
		"scope":        sk.Home.Key(),
		"requires":     sk.Requires,
		"machines_off": pl.MachinesOff,
		"machines_on":  pl.MachinesOn,
	})
}

type adminSkillMachinesReq struct {
	Machine *string `json:"machine,omitempty"`
	Mode    *string `json:"mode,omitempty"`
	Reset   bool    `json:"reset,omitempty"`
}

// HandleAdminSkillMachinesPost serves `POST /api/admin/skills/{home}/{name}/machines`.
func (s *State) HandleAdminSkillMachinesPost(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	home, err := s.parseSkillHomeArg(r.PathValue("home"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "That isn't a skill name.")
		return
	}
	var req adminSkillMachinesReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	outcome, cerr := EditPlacements(s, CLIActor(auth), fmt.Sprintf("Update machine overrides for %s", slug), func(p *catalog.Placements) error {
		cur := p.Of(home, slug)
		if req.Reset {
			cur.ResetMachines()
		} else {
			if req.Machine == nil || req.Mode == nil {
				return errors.New("name a machine and mode (auto, on, or off), or pass reset: true")
			}
			cleanMachine, verr := ValidateMachineName(*req.Machine)
			if verr != nil {
				return verr
			}
			mode, mok := catalog.ParseMachineMode(*req.Mode)
			if !mok {
				return fmt.Errorf("unknown mode %q; say \"auto\", \"on\", or \"off\"", *req.Mode)
			}
			if serr := cur.SetMachineMode(cleanMachine, mode); serr != nil {
				return serr
			}
		}
		p.Set(home, slug, cur)
		return nil
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{catalog.PlacementsFile})
}

// HandleAdminSkillScope serves `POST /api/admin/skills/{home}/{name}/scope`.
func (s *State) HandleAdminSkillScope(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	body := map[string]any{}
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &body); err != nil || body == nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	res, ref := s.opSetSkillPlacement(CLIActor(auth), map[string]any{
		"scope":         r.PathValue("home"),
		"name":          r.PathValue("name"),
		"only_projects": body["projects"],
	})
	if ref != nil {
		writeRefusalAsAdmin(w, ref)
		return
	}
	s.writeSavedResponse(r.Context(), w, res.outcome, res.files)
}

// HandleAdminSkillsGitHub serves `POST /api/admin/skills/github`.
func (s *State) HandleAdminSkillsGitHub(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	body := map[string]any{}
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &body); err != nil || body == nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	res, ref := s.opAddSkillFromGitHub(r.Context(), CLIActor(auth), body)
	if ref != nil {
		writeRefusalAsAdmin(w, ref)
		return
	}
	s.writeSavedResponse(r.Context(), w, res.outcome, res.files)
}

// HandleAdminSkillsOutside serves `GET /api/admin/skills/outside`.
func (s *State) HandleAdminSkillsOutside(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":  len(snap.Outside.Skills),
		"skills": snap.Outside.Skills,
	})
}

// ---------------------------------------------------------------- Instructions Admin APIs

// HandleAdminInstructionsList serves `GET /api/admin/instructions`.
func (s *State) HandleAdminInstructionsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolListInstructions(map[string]any{"scope": r.URL.Query().Get("scope")}))
}

// HandleAdminInstructionGet serves `GET /api/admin/instructions/{scope}`.
func (s *State) HandleAdminInstructionGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolReadInstruction(map[string]any{
		"scope": r.PathValue("scope"),
		"file":  r.URL.Query().Get("file"),
	}))
}

// HandleAdminInstructionPut serves `PUT /api/admin/instructions/{scope}`.
func (s *State) HandleAdminInstructionPut(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	body := map[string]any{}
	if err := decodeBoundedJSON(r, DefaultMaxJSONBody, &body); err != nil || body == nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid instruction payload.")
		return
	}
	body["scope"] = r.PathValue("scope")
	res, ref := s.opUpsertInstruction(CLIActor(auth), body)
	if ref != nil {
		writeRefusalAsAdmin(w, ref)
		return
	}
	s.writeSavedResponse(r.Context(), w, res.outcome, res.files)
}

// HandleAdminInstructionsOutside serves `GET /api/admin/instructions/outside`.
func (s *State) HandleAdminInstructionsOutside(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":        len(snap.Outside.Instructions),
		"instructions": snap.Outside.Instructions,
	})
}

type claudeModeReq struct {
	Mode string `json:"mode"`
}

// HandleAdminClaudeMode serves `POST /api/admin/instructions/claude-mode`.
func (s *State) HandleAdminClaudeMode(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req claudeModeReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	mode, ok := catalog.ParseClaudeAgentsMd(strings.TrimSpace(req.Mode))
	if !ok {
		writeJSONError(w, http.StatusBadRequest, `mode must be "always", "when-no-claude-md", or "never".`)
		return
	}
	outcome, cerr := EditPlacements(s, CLIActor(auth), "Update Claude AGENTS.md mode", func(p *catalog.Placements) error {
		m := mode
		p.Instructions.ClaudeReadsAgentsMd = &m
		return nil
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{catalog.PlacementsFile})
}

// ---------------------------------------------------------------- Memory Admin APIs

// HandleAdminMemoryList serves `GET /api/admin/memory`.
func (s *State) HandleAdminMemoryList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	q := r.URL.Query()
	writeToolOutcomeAsAdmin(w, s.toolListMemory(map[string]any{
		"kind":  q.Get("kind"),
		"host":  q.Get("host"),
		"query": q.Get("query"),
	}))
}

// HandleAdminMemoryGet serves `GET /api/admin/memory/{name...}`.
func (s *State) HandleAdminMemoryGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolReadMemory(map[string]any{"name": r.PathValue("name")}))
}

// HandleAdminMemoryPut serves `PUT /api/admin/memory/{name...}`.
func (s *State) HandleAdminMemoryPut(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	body := map[string]any{}
	if err := decodeBoundedJSON(r, DefaultMaxJSONBody, &body); err != nil || body == nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid memory payload.")
		return
	}
	body["name"] = r.PathValue("name")
	res, ref := s.opUpsertMemory(CLIActor(auth), body)
	if ref != nil {
		writeRefusalAsAdmin(w, ref)
		return
	}
	s.writeSavedResponse(r.Context(), w, res.outcome, res.files)
}

// HandleAdminMemoryDelete serves `DELETE /api/admin/memory/{name...}`.
func (s *State) HandleAdminMemoryDelete(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	rel, err := resolveMemoryRelPath(r.PathValue("name"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{rel},
		Message: fmt.Sprintf("Delete memory note %s", rel),
	}}
	outcome, cerr := CommitAs(s, CLIActor(auth), repos, func() error {
		return store.RemoveFile(root, rel)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{rel})
}

// HandleAdminMemoryOutside serves `GET /api/admin/memory/outside`.
func (s *State) HandleAdminMemoryOutside(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"project_notes": snap.Outside.ProjectNotes,
		"stray_notes":   snap.Outside.StrayNotes,
	})
}

// ---------------------------------------------------------------- Hooks Admin APIs

// HandleAdminHooksList serves `GET /api/admin/hooks`.
func (s *State) HandleAdminHooksList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolListHooks(map[string]any{"scope": r.URL.Query().Get("scope")}))
}

// HandleAdminHookGet serves `GET /api/admin/hooks/{scope}/{name}`.
func (s *State) HandleAdminHookGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolReadHook(map[string]any{
		"scope": r.PathValue("scope"),
		"name":  r.PathValue("name"),
	}))
}

type adminHookPutReq struct {
	Event       string   `json:"event"`
	Description string   `json:"description"`
	Matcher     *string  `json:"matcher,omitempty"`
	Timeout     *uint32  `json:"timeout,omitempty"`
	Harnesses   []string `json:"harnesses,omitempty"`
	Machines    []string `json:"machines,omitempty"`
	Script      string   `json:"script"`
	Enabled     *bool    `json:"enabled,omitempty"`
}

// HandleAdminHookPut serves `PUT /api/admin/hooks/{scope}/{name}` (CLI owner write).
func (s *State) HandleAdminHookPut(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	scope := strings.TrimSpace(r.PathValue("scope"))
	if scope != "global" {
		writeJSONError(w, http.StatusBadRequest, "Only global hooks can be edited via the CLI API.")
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "That isn't a hook name.")
		return
	}
	var req adminHookPutReq
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid hook payload.")
		return
	}
	ev, err := catalog.ParseHookEvent(strings.TrimSpace(req.Event))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid hook event.")
		return
	}
	if serr := store.CheckHookScript(req.Script); serr != nil {
		writeJSONError(w, http.StatusBadRequest, serr.Error())
		return
	}
	if serr := NoSecret("run.sh", req.Script); serr != nil {
		writeJSONError(w, http.StatusBadRequest, serr.Error())
		return
	}
	var harnesses []kernel.HarnessKind
	for _, h := range req.Harnesses {
		hk, herr := kernel.ParseHarnessKind(strings.TrimSpace(h))
		if herr != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Unknown harness %q.", h))
			return
		}
		harnesses = append(harnesses, hk)
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	manifestText, err := store.HookManifestText(store.HookFields{
		Description: req.Description,
		Event:       ev,
		Matcher:     req.Matcher,
		Run:         store.HookScriptName,
		Timeout:     req.Timeout,
		Harnesses:   harnesses,
		Machines:    req.Machines,
		Enabled:     enabled,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := NoSecret("hook.toml", manifestText); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	folder := store.HookFolderRel(slug)
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{folder},
		Message: fmt.Sprintf("Save hook %s", slug),
	}}
	outcome, cerr := CommitAs(s, CLIActor(auth), repos, func() error {
		if err := store.WriteFileMode(root, folder+"/hook.toml", []byte(manifestText), false); err != nil {
			return err
		}
		return store.WriteFileMode(root, folder+"/"+store.HookScriptName, []byte(req.Script), true)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{folder + "/hook.toml", folder + "/" + store.HookScriptName})
}

// HandleAdminHookDelete serves `DELETE /api/admin/hooks/{scope}/{name}`.
func (s *State) HandleAdminHookDelete(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(r.PathValue("scope")) != "global" {
		writeJSONError(w, http.StatusBadRequest, "Only global hooks can be deleted via the CLI API.")
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "That isn't a hook name.")
		return
	}
	folder := store.HookFolderRel(slug)
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{folder},
		Message: fmt.Sprintf("Delete hook %s", slug),
	}}
	outcome, cerr := CommitAs(s, CLIActor(auth), repos, func() error {
		return store.RemoveTree(root, folder)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{folder})
}

type hookEnabledReq struct {
	Enabled bool `json:"enabled"`
}

// HandleAdminHookSetEnabled serves `POST /api/admin/hooks/{scope}/{name}/enabled`.
func (s *State) HandleAdminHookSetEnabled(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(r.PathValue("scope")) != "global" {
		writeJSONError(w, http.StatusBadRequest, "Only global hooks can be toggled via the CLI API.")
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "That isn't a hook name.")
		return
	}
	var req hookEnabledReq
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	loaded, err := store.ReadHook(s.Sources.Knowledge, slug)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Hook %s was not found.", slug))
		return
	}
	fields := store.HookFieldsOf(loaded.Manifest)
	fields.Enabled = req.Enabled
	manifestText, err := store.HookManifestText(fields)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	rel := store.HookFolderRel(slug) + "/hook.toml"
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{rel},
		Message: fmt.Sprintf("Toggle hook %s enabled=%t", slug, req.Enabled),
	}}
	outcome, cerr := CommitAs(s, CLIActor(auth), repos, func() error {
		return store.WriteFileMode(root, rel, []byte(manifestText), false)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{rel})
}

// ---------------------------------------------------------------- MCP & Keystore Admin APIs

// HandleAdminMCPList serves `GET /api/admin/mcp`.
func (s *State) HandleAdminMCPList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolListMCPServers())
}

// HandleAdminMCPOutside serves `GET /api/admin/mcp/outside`.
func (s *State) HandleAdminMCPOutside(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":   len(snap.Outside.MCP),
		"servers": snap.Outside.MCP,
	})
}

// HandleAdminMCPSecretsList serves `GET /api/admin/mcp/secrets` (names ONLY, never values).
func (s *State) HandleAdminMCPSecretsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Gateway == nil || s.Gateway.Keystore() == nil {
		writeJSONError(w, http.StatusNotFound, "Keystore is unavailable.")
		return
	}
	names, err := s.Gateway.Keystore().List()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read keystore.")
		return
	}
	if names == nil {
		names = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": names})
}

type adminSecretPutReq struct {
	Value string `json:"value"`
}

// HandleAdminMCPSecretPut serves `PUT /api/admin/mcp/secrets/{name}` (write-only; never echoes value).
func (s *State) HandleAdminMCPSecretPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Gateway == nil || s.Gateway.Keystore() == nil {
		writeJSONError(w, http.StatusNotFound, "Keystore is unavailable.")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if !gateway.ValidKeyName(name) {
		writeJSONError(w, http.StatusBadRequest, "Invalid key name.")
		return
	}
	var req adminSecretPutReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid secret payload.")
		return
	}
	if req.Value == "" {
		writeJSONError(w, http.StatusBadRequest, "Secret value cannot be empty.")
		return
	}
	sb := mcrypto.NewSecretBytes([]byte(req.Value))
	err := s.Gateway.Keystore().Set(name, sb)
	sb.Zero()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Gateway.KeyChanged(name)
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": name})
}

// HandleAdminMCPSecretDelete serves `DELETE /api/admin/mcp/secrets/{name}`.
func (s *State) HandleAdminMCPSecretDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Gateway == nil || s.Gateway.Keystore() == nil {
		writeJSONError(w, http.StatusNotFound, "Keystore is unavailable.")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	removed, err := s.Gateway.Keystore().Delete(name)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if removed {
		s.Gateway.KeyChanged(name)
		s.UIEvents.Bump()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

// HandleAdminMCPPut serves `PUT /api/admin/mcp/{name}`.
func (s *State) HandleAdminMCPPut(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var in store.ServerInput
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &in); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid MCP server payload.")
		return
	}
	in.Name = strings.TrimSpace(r.PathValue("name"))
	if err := store.CheckMCPServer(in); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{"mcp.toml"},
		Message: fmt.Sprintf("Save MCP server %s", in.Name),
	}}
	outcome, cerr := CommitAs(s, CLIActor(auth), repos, func() error {
		cur, rerr := store.ReadMCPFile(root)
		if rerr != nil {
			cur = ""
		}
		next, uerr := store.UpsertMCPServer(cur, in)
		if uerr != nil {
			return uerr
		}
		return store.WriteFileMode(root, "mcp.toml", []byte(next), false)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{"mcp.toml"})
}

// HandleAdminMCPDelete serves `DELETE /api/admin/mcp/{name}`.
func (s *State) HandleAdminMCPDelete(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{"mcp.toml"},
		Message: fmt.Sprintf("Remove MCP server %s", name),
	}}
	outcome, cerr := CommitAs(s, CLIActor(auth), repos, func() error {
		cur, err := store.ReadMCPFile(root)
		if err != nil {
			return err
		}
		next, removed, rerr := store.RemoveMCPServer(cur, name)
		if rerr != nil {
			return rerr
		}
		if !removed {
			return fmt.Errorf("MCP server %q not found", name)
		}
		return store.WriteFileMode(root, "mcp.toml", []byte(next), false)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{"mcp.toml"})
}

// HandleAdminMCPActivity serves `GET /api/admin/mcp/activity`.
func (s *State) HandleAdminMCPActivity(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Gateway == nil || s.Gateway.Log == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []any{}})
		return
	}
	entries := s.Gateway.Log.Recent(200)
	if entries == nil {
		entries = []gateway.LogEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

// ---------------------------------------------------------------- Subagents, Proposals, Settings, Dream & Sync Admin APIs

// HandleAdminSubagentsList serves `GET /api/admin/subagents`.
func (s *State) HandleAdminSubagentsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	list := store.ListSubagents(s.Sources.Knowledge)
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":   s.SubagentsEnabled(),
		"count":     len(list),
		"subagents": list,
	})
}

// HandleAdminSubagentsOutside serves `GET /api/admin/subagents/outside`.
func (s *State) HandleAdminSubagentsOutside(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	cat, err := s.Catalog()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}
	outside := store.OutsideSubagents(s.Sources.Home, s.Sources.Knowledge, cat.Placements.Keep)
	writeJSON(w, http.StatusOK, map[string]any{
		"count":     len(outside),
		"subagents": outside,
	})
}

// HandleAdminProposalsList serves `GET /api/admin/proposals`.
func (s *State) HandleAdminProposalsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolListProposals())
}

// HandleAdminProposalApprove serves `POST /api/admin/proposals/{id}/approve`.
func (s *State) HandleAdminProposalApprove(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	outcome, files, err := ApproveProposal(s, CLIActor(auth), id)
	if err != nil {
		WriteChangeError(w, r, err)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, files)
}

type adminDeclineReq struct {
	Note string `json:"note,omitempty"`
}

// HandleAdminProposalDecline serves `POST /api/admin/proposals/{id}/decline`.
func (s *State) HandleAdminProposalDecline(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req adminDeclineReq
	ignoreErr(decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req))
	if err := DeclineProposal(s, CLIActor(auth), id, req.Note); err != nil {
		WriteChangeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"declined": true, "id": id})
}

// HandleAdminSettingsGet serves `GET /api/admin/settings`.
func (s *State) HandleAdminSettingsGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.Writer.Settings())
}

type adminSettingsPatchReq struct {
	PushAfterSave *bool `json:"push_after_save,omitempty"`
	Subagents     *bool `json:"subagents,omitempty"`
}

// HandleAdminSettingsPatch serves `PATCH /api/admin/settings`.
// Note: turning cookies ON requires a passkey tap on the hub UI (CLI can only turn cookies off via `/api/admin/cookies/off`).
func (s *State) HandleAdminSettingsPatch(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	var req adminSettingsPatchReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid settings patch.")
		return
	}
	cur := s.Writer.Settings()
	if req.PushAfterSave != nil {
		cur.PushAfterSave = *req.PushAfterSave
	}
	if req.Subagents != nil {
		cur.Subagents = *req.Subagents
	}
	if err := s.Writer.SaveSettings(cur); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, cur)
}

// HandleAdminDreamGet serves `GET /api/admin/dream`.
func (s *State) HandleAdminDreamGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	cfg := ReadDreamConfig(s.Sources.Knowledge)
	writeJSON(w, http.StatusOK, map[string]any{
		"config":           cfg,
		"runs":             s.Writer.DreamRuns.List(),
		"last_run":         s.Writer.DreamRuns.LastRun(),
		"last_deep_at":     s.Writer.DreamRuns.LastDeepAt(),
		"agent_workspaces": s.readOnlyDreamWorkspaces(),
	})
}

// HandleAdminDreamPatch serves `PATCH /api/admin/dream`.
func (s *State) HandleAdminDreamPatch(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var patch DreamAdminPatch
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &patch); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid dream settings patch.")
		return
	}
	cur := ReadDreamConfig(s.Sources.Knowledge)
	next, err := ApplyDreamAdminPatch(cur, patch, s.Writer.Clients.List())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	outcome, cerr := SaveDreamConfig(s, CLIActor(auth), next, cur.Enabled)
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{filepath.ToSlash("mixtape/dream.toml")})
}

// HandleAdminSyncStatus serves `GET /api/admin/sync`.
func (s *State) HandleAdminSyncStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	status := s.Writer.Delegation.Status(nowUnix())
	running, _ := s.Writer.Sync.Activity()
	var latest *uint64
	if nums := s.Writer.Releases.Numbers(); len(nums) > 0 {
		n := nums[len(nums)-1]
		latest = &n
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active":         status.Active,
		"paused":         status.Paused,
		"never_expires":  status.NeverExpires,
		"expires_at":     status.ExpiresAt,
		"post_quantum":   status.PostQuantum,
		"syncing":        running,
		"latest_release": latest,
		"hub_url":        s.Writer.Origin,
	})
}

// HandleAdminSyncPause serves `POST /api/admin/sync/pause` and `POST /api/admin/sync/lock`.
// A CLI token can pause background sync, NEVER resume it (resuming requires an owner passkey tap).
func (s *State) HandleAdminSyncPause(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if err := s.Writer.Delegation.Pause(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{
		"active":  false,
		"paused":  true,
		"message": "Background sync paused. Resume it with your passkey in Settings → Sync.",
	})
}
