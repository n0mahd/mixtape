package hubapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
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

func (s *State) savedResponse(ctx context.Context, outcome store.ChangeOutcome, files []string) SavedResponse {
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
		return out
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
	return out
}

func (s *State) savedResponseMap(ctx context.Context, outcome store.ChangeOutcome, files []string) map[string]any {
	out := s.savedResponse(ctx, outcome, files)
	m := map[string]any{
		"committed":     out.Committed,
		"files":         out.Files,
		"sent":          out.Sent,
		"needs_passkey": out.NeedsPasskey,
		"hub_url":       out.HubURL,
		"message":       out.Message,
	}
	if out.CommitSHA != nil {
		m["commit_sha"] = *out.CommitSHA
	}
	if out.Update != nil {
		m["update"] = *out.Update
	}
	if len(out.Reasons) > 0 {
		m["reasons"] = out.Reasons
	}
	return m
}

func (s *State) writeSavedResponse(ctx context.Context, w http.ResponseWriter, outcome store.ChangeOutcome, files []string) {
	writeJSON(w, http.StatusOK, s.savedResponse(ctx, outcome, files))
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
	Value string `json:"value"`
	Mode  string `json:"mode"`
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
	raw := strings.TrimSpace(req.Value)
	if raw == "" {
		raw = strings.TrimSpace(req.Mode)
	}
	mode, ok := catalog.ParseClaudeAgentsMd(raw)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, `value must be "alongside", "when-no-claude-md", or "never".`)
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

type adminInstructionAgentsReq struct {
	On    []string `json:"on"`
	Off   []string `json:"off"`
	Clear []string `json:"clear"`
}

type instructionAgentToggle uint8

const (
	instToggleOn instructionAgentToggle = iota + 1
	instToggleOff
	instToggleClear
)

type instructionAgentUpdate struct {
	harness kernel.HarnessKind
	mode    instructionAgentToggle
}

var listedProjectInstructionFiles = []string{"AGENTS.md", "CLAUDE.md", "CLAUDE.local.md", "GEMINI.md"}

func desiredProjectInstructionBridges(p *catalog.Placements, project string) []store.BridgeSpec {
	files, ok := p.Instructions.Project[project]
	if !ok {
		return nil
	}
	byOutput := map[string]store.BridgeSpec{}
	for file, rule := range files {
		for _, h := range rule.Bridge {
			bridge, okB := catalog.BridgeForProjectInstruction(file, h)
			if !okB {
				continue
			}
			out := bridge.OutputFile()
			if _, exists := byOutput[out]; !exists {
				byOutput[out] = store.BridgeSpec{
					Name:   out,
					Target: file,
					Kind:   bridge,
				}
			}
		}
	}
	out := make([]store.BridgeSpec, 0, len(byOutput))
	for _, spec := range byOutput {
		out = append(out, spec)
	}
	return out
}

func scanProjectPresentFiles(root string) (harness.PresentFiles, map[string]struct{}) {
	present := harness.PresentFiles{}
	bridges := map[string]struct{}{}
	for _, name := range harness.ProjectNames() {
		full := filepath.Join(root, name)
		fi, err := os.Lstat(full)
		if err != nil {
			continue
		}
		var facts harness.FileFacts
		if fi.Mode()&os.ModeSymlink != 0 {
			if target, ok := store.IsKnownBridgeSymlink(full); ok {
				facts.LinksTo = target
				bridges[name] = struct{}{}
			} else if target, rErr := os.Readlink(full); rErr == nil {
				facts.LinksTo = filepath.Base(target)
			}
		} else if fi.Mode().IsRegular() {
			if raw, rErr := safefs.ReadBoundedRegular(full, catalog.MaxEditBytes); rErr == nil {
				if target, ok := store.IsMixtapeInstructionBridgeContent(string(raw)); ok {
					facts.Imports = map[string]struct{}{target: {}}
					bridges[name] = struct{}{}
				}
			}
		}
		present[name] = facts
	}
	if managed, err := store.ReadManagedBridgeNames(root); err == nil {
		for _, n := range managed {
			bridges[n] = struct{}{}
		}
	}
	return present, bridges
}

func kernelToHarnessKind(k kernel.HarnessKind) (harness.Kind, bool) {
	for _, r := range harness.AllReaders() {
		if r.Kind.ID() == k.ID() {
			return r.Kind, true
		}
	}
	return 0, false
}

// HandleAdminInstructionAgents serves `POST /api/admin/instructions/{scope}/{file}/agents`.
func (s *State) HandleAdminInstructionAgents(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	scope := strings.TrimSpace(r.PathValue("scope"))
	file := strings.TrimSpace(r.PathValue("file"))
	var req adminInstructionAgentsReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	var updates []instructionAgentUpdate
	for _, pair := range []struct {
		list []string
		mode instructionAgentToggle
	}{
		{req.On, instToggleOn},
		{req.Off, instToggleOff},
		{req.Clear, instToggleClear},
	} {
		for _, raw := range pair.list {
			id := strings.TrimSpace(raw)
			hk, err := kernel.ParseHarnessKind(id)
			if err != nil || hk.IsHost() {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Unknown agent %q.", id))
				return
			}
			updates = append(updates, instructionAgentUpdate{harness: hk, mode: pair.mode})
		}
	}
	if len(updates) == 0 {
		writeJSONError(w, http.StatusBadRequest, "Name at least one agent with on, off, or clear.")
		return
	}

	isGlobal := scope == "global"
	var projRoot string
	if isGlobal {
		if file != "AGENTS.md" {
			writeJSONError(w, http.StatusConflict, "Global agent toggles apply only to AGENTS.md.")
			return
		}
		for _, u := range updates {
			hk, okH := kernelToHarnessKind(u.harness)
			if !okH {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s has no global instructions file to toggle.", u.harness.ID()))
				return
			}
			rd := harness.ReadersOf(hk)
			if rd == nil || rd.Home == nil {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s has no global instructions file to toggle.", u.harness.ID()))
				return
			}
		}
	} else {
		slug, serr := kernel.NewSlug(scope)
		if serr != nil {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("Project %s isn't registered on this hub.", scope))
			return
		}
		root, found := projectRootFor(s.Sources, slug)
		if !found {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("Project %s isn't registered on this hub.", scope))
			return
		}
		if !slices.Contains(listedProjectInstructionFiles, file) {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s isn't a supported project instruction file.", file))
			return
		}
		present, bridges := scanProjectPresentFiles(root)
		for _, u := range updates {
			switch u.mode {
			case instToggleOn:
				bridge, okB := catalog.BridgeForProjectInstruction(file, u.harness)
				if !okB {
					writeJSONError(w, http.StatusConflict, fmt.Sprintf("Mixtape can't place a local git-excluded bridge for %s to read %s.", u.harness.ID(), file))
					return
				}
				outName := bridge.OutputFile()
				if _, exists := present[outName]; exists {
					if _, isBridge := bridges[outName]; !isBridge {
						writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s already exists in this repository, so Mixtape won't overwrite it with a local bridge.", outName))
						return
					}
				}
			case instToggleOff:
				if hk, okH := kernelToHarnessKind(u.harness); okH {
					acc := harness.ProjectAccess(hk, file, present, harness.ClaudeAgentsMDWhenNoClaudeMD)
					if acc.Kind == harness.AccessDirect {
						writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s reads %s natively from the repo root, so Mixtape can't turn it off.", u.harness.ID(), file))
						return
					}
				}
			case instToggleClear:
			}
		}
		projRoot = root
	}

	msg := fmt.Sprintf("Update agent instruction settings for %s/%s in Mixtape", scope, file)
	if len(updates) == 1 {
		verb := "Update"
		switch updates[0].mode {
		case instToggleOn:
			verb = "Enable"
		case instToggleOff:
			verb = "Disable"
		case instToggleClear:
			verb = "Reset"
		}
		msg = fmt.Sprintf("%s %s for %s/%s in Mixtape", verb, updates[0].harness.ID(), scope, file)
	}

	var desiredBridges []store.BridgeSpec
	outcome, cerr := EditPlacements(s, CLIActor(auth), msg, func(p *catalog.Placements) error {
		if isGlobal {
			for _, u := range updates {
				switch u.mode {
				case instToggleOn, instToggleClear:
					p.Instructions.SetInstructionGlobalOff(u.harness, false)
				case instToggleOff:
					p.Instructions.SetInstructionGlobalOff(u.harness, true)
				}
			}
		} else {
			for _, u := range updates {
				switch u.mode {
				case instToggleOn:
					p.Instructions.SetProjectInstructionBridge(scope, file, u.harness, true)
				case instToggleOff:
					p.Instructions.SetProjectInstructionOff(scope, file, u.harness, true)
				case instToggleClear:
					p.Instructions.SetProjectInstructionBridge(scope, file, u.harness, false)
					p.Instructions.SetProjectInstructionOff(scope, file, u.harness, false)
				}
			}
			desiredBridges = desiredProjectInstructionBridges(p, scope)
		}
		return nil
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	if projRoot != "" {
		if res, bErr := store.SyncProjectInstructionBridges(projRoot, desiredBridges); bErr == nil && (len(res.Created) > 0 || len(res.Removed) > 0) {
			s.Invalidate()
		}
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
	Mode        string   `json:"mode,omitempty"`
	Event       string   `json:"event,omitempty"`
	Events      []string `json:"events,omitempty"`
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
	mode := catalog.HookModeStandard
	if trimmedMode := strings.TrimSpace(req.Mode); trimmedMode != "" {
		parsedMode, mErr := catalog.ParseHookMode(trimmedMode)
		if mErr != nil {
			writeJSONError(w, http.StatusBadRequest, mErr.Error())
			return
		}
		mode = parsedMode
	}
	var ev catalog.HookEvent
	var events []catalog.HookEvent
	if mode == catalog.HookModeCustom {
		if strings.TrimSpace(req.Event) != "" {
			writeJSONError(w, http.StatusBadRequest, "custom hook cannot set `event`; use `events` instead")
			return
		}
		if len(req.Events) == 0 {
			writeJSONError(w, http.StatusBadRequest, "custom hook requires non-empty `events`")
			return
		}
		events = make([]catalog.HookEvent, 0, len(req.Events))
		for _, rawEv := range req.Events {
			parsedEv, evErr := catalog.ParseHookEvent(strings.TrimSpace(rawEv))
			if evErr != nil {
				writeJSONError(w, http.StatusBadRequest, "Invalid hook event.")
				return
			}
			events = append(events, parsedEv)
		}
	} else {
		if len(req.Events) > 0 {
			writeJSONError(w, http.StatusBadRequest, `events requires mode = "custom"`)
			return
		}
		parsedEv, evErr := catalog.ParseHookEvent(strings.TrimSpace(req.Event))
		if evErr != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid hook event.")
			return
		}
		ev = parsedEv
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
		Mode:        mode,
		Event:       ev,
		Events:      events,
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
	q := r.URL.Query()
	filter := gateway.LogFilter{
		Q:       strings.TrimSpace(q.Get("q")),
		Server:  strings.TrimSpace(q.Get("server")),
		Machine: strings.TrimSpace(q.Get("machine")),
		Limit:   100,
	}
	if rawV := strings.TrimSpace(q.Get("verdict")); rawV != "" {
		if v, vok := gateway.ParseVerdict(rawV); vok {
			filter.Verdict = &v
		}
	}
	entries := s.Gateway.Log.Query(filter)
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

type adminSettingsView struct {
	PushAfterSave bool `json:"push_after_save"`
	Cookies       bool `json:"cookies"`
	Subagents     bool `json:"subagents"`
	AutoUpdateAll bool `json:"auto_update_all"`
}

func (s *State) adminSettingsJSON() adminSettingsView {
	cur := s.Writer.Settings()
	autoUpdateAll := false
	if pl, _, err := store.ReadPlacements(s.Sources.Knowledge); err == nil {
		autoUpdateAll = pl.Updates.AutoUpdateAll
	}
	return adminSettingsView{
		PushAfterSave: cur.PushAfterSave,
		Cookies:       cur.Cookies,
		Subagents:     cur.Subagents,
		AutoUpdateAll: autoUpdateAll,
	}
}

// HandleAdminSettingsGet serves `GET /api/admin/settings`.
func (s *State) HandleAdminSettingsGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.adminSettingsJSON())
}

type adminSettingsPatchReq struct {
	PushAfterSave *bool `json:"push_after_save,omitempty"`
	Subagents     *bool `json:"subagents,omitempty"`
	AutoUpdateAll *bool `json:"auto_update_all,omitempty"`
	// Accepted as intentional no-ops for wire compatibility with older CLI clients;
	// background sync is managed via passkey-signed delegation in hub Settings.
	SendOnSave    *bool   `json:"send_on_save,omitempty"`
	DelegationTTL *string `json:"delegation_ttl,omitempty"`
}

// HandleAdminSettingsPatch serves `PATCH /api/admin/settings`.
// Note: turning cookies ON requires a passkey tap on the hub UI (CLI can only turn cookies off via `/api/admin/cookies/off`).
func (s *State) HandleAdminSettingsPatch(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminSettingsPatchReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid settings patch.")
		return
	}
	cur := s.Writer.Settings()
	next := cur
	if req.PushAfterSave != nil {
		next.PushAfterSave = *req.PushAfterSave
	}
	if req.Subagents != nil {
		next.Subagents = *req.Subagents
	}
	if next != cur {
		if err := s.Writer.SaveSettings(next); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.UIEvents.Bump()
	}
	if req.AutoUpdateAll != nil && s.adminSettingsJSON().AutoUpdateAll != *req.AutoUpdateAll {
		on := *req.AutoUpdateAll
		word := "off"
		if on {
			word = "on"
		}
		_, cerr := EditPlacements(s, CLIActor(auth), fmt.Sprintf("Turn auto-update %s for all skills", word), func(p *catalog.Placements) error {
			p.Updates.AutoUpdateAll = on
			return nil
		})
		if cerr != nil {
			WriteChangeError(w, r, cerr)
			return
		}
	}
	writeJSON(w, http.StatusOK, s.adminSettingsJSON())
}

// HandleAdminDreamGet serves `GET /api/admin/dream`.
func (s *State) HandleAdminDreamGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	cfg := ReadDreamConfig(s.Sources.Knowledge)
	runs := s.Writer.DreamRuns.List()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":            cfg.Enabled,
		"cadence":            cfg.Cadence,
		"session_threshold":  cfg.SessionThreshold,
		"deep_interval_days": cfg.DeepIntervalDays,
		"machine":            cfg.Machine,
		"agent":              cfg.Agent,
		"scopes":             cfg.Scopes,
		"last_run":           s.Writer.DreamRuns.LastRun(),
		"last_deep_at":       s.Writer.DreamRuns.LastDeepAt(),
		"recent_runs":        runs,
		"agent_workspaces":   s.readOnlyDreamWorkspaces(),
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
	resp := s.savedResponseMap(r.Context(), outcome, []string{filepath.ToSlash("mixtape/dream.toml")})
	resp["dream"] = next
	writeJSON(w, http.StatusOK, resp)
}

// HandleAdminSyncStatus serves `GET /api/admin/sync`.
func (s *State) HandleAdminSyncStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	status := s.Writer.Delegation.Status(nowUnix())
	running, last := s.Writer.Sync.Activity()
	var latest *uint64
	if nums := s.Writer.Releases.Numbers(); len(nums) > 0 {
		n := nums[len(nums)-1]
		latest = &n
	}
	syncState := "off"
	var waiting *string
	switch {
	case status.Active && running:
		syncState = "syncing"
	case status.Active && last != nil && (last.Status == AutoReleaseNeedsPasskey || last.Status == AutoReleaseFailed):
		syncState = "held"
		if last.Status == AutoReleaseNeedsPasskey && len(last.Reasons) > 0 {
			txt := "Waiting for your passkey: " + strings.Join(last.Reasons, "; ")
			waiting = &txt
		} else if last.Err != "" {
			txt := last.Err
			waiting = &txt
		}
	case status.Active:
		syncState = "synced"
	case status.Paused:
		syncState = "paused"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"live":           status.Active,
		"active":         status.Active,
		"paused":         status.Paused,
		"state":          syncState,
		"never_expires":  status.NeverExpires,
		"expires_at":     status.ExpiresAt,
		"post_quantum":   status.PostQuantum,
		"syncing":        running,
		"latest_update":  latest,
		"latest_release": latest,
		"waiting":        waiting,
		"hub_url":        s.Writer.Origin,
		"unlock":         fmt.Sprintf("Background sync is turned on only with your passkey: open %s/settings#sync.", s.Writer.Origin),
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
		"live":    false,
		"active":  false,
		"paused":  true,
		"message": "Background sync paused. Resume it with your passkey in Settings → Sync.",
	})
}

// ---------------------------------------------------------------- Review & Projects Admin APIs

// HandleAdminReviewList serves `GET /api/admin/review`.
func (s *State) HandleAdminReviewList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	writeToolOutcomeAsAdmin(w, s.toolListReviewItems())
}

type adminReviewBringInReq struct {
	ID  string   `json:"id,omitempty"`
	IDs []string `json:"ids,omitempty"`
	All bool     `json:"all,omitempty"`
}

// HandleAdminReviewBringIn serves `POST /api/admin/review/bring-in`.
func (s *State) HandleAdminReviewBringIn(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminReviewBringInReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	ids := append([]string(nil), req.IDs...)
	if trimmed := strings.TrimSpace(req.ID); trimmed != "" {
		ids = append(ids, trimmed)
	}
	if req.All {
		listed := s.toolListReviewItems()
		if !listed.OK {
			writeToolOutcomeAsAdmin(w, listed)
			return
		}
		if obj, okObj := listed.Value.(map[string]any); okObj {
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
		if req.All {
			writeJSON(w, http.StatusOK, map[string]any{
				"committed":  false,
				"brought_in": []string{},
				"commits":    []string{},
				"left":       []any{},
				"message":    "Nothing to bring in.",
			})
			return
		}
		writeJSONError(w, http.StatusBadRequest, "Pass an id (or ids) from GET /api/admin/review, or all: true.")
		return
	}
	if len(ids) > 200 {
		writeJSONError(w, http.StatusBadRequest, "At most 200 ids at once.")
		return
	}

	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the Mixtape store.")
		return
	}
	actor := CLIActor(auth)
	var (
		broughtIn []string
		commits   []string
		left      []map[string]any
	)
	seen := map[string]struct{}{}
	record := func(id, sha, why string) {
		if why != "" {
			left = append(left, map[string]any{"id": id, "reason": why})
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
			left = append(left, map[string]any{"id": id, "reason": fmt.Sprintf("%s isn't a valid review item id.", id)})
			continue
		}
		switch kind {
		case "skill":
			sha, why := s.bringInOneSkill(actor, snap, rest)
			record(id, sha, why)
		case "instruction":
			sha, why := s.bringInOneInstruction(actor, snap, rest)
			record(id, sha, why)
		case "note":
			sha, why := s.bringInOneProjectNote(actor, snap, rest)
			record(id, sha, why)
		case "stray-note":
			sha, why := s.bringInOneStrayNote(actor, snap, rest)
			record(id, sha, why)
		case "subagent":
			sha, why := s.bringInOneSubagent(actor, snap, rest)
			record(id, sha, why)
		case "mcp":
			sha, why := s.bringInOneMCP(actor, snap, rest)
			record(id, sha, why)
		case "hook":
			sha, why := s.bringInOneHookAsOwner(actor, snap, rest, false)
			record(id, sha, why)
		default:
			left = append(left, map[string]any{"id": id, "reason": fmt.Sprintf("%s isn't a bring-in item id.", id)})
		}
	}

	if broughtIn == nil {
		broughtIn = []string{}
	}
	if commits == nil {
		commits = []string{}
	}
	if left == nil {
		left = []map[string]any{}
	}
	if len(commits) > 0 && s.Writer.Delegation != nil && s.Writer.Delegation.IsActive(nowUnix()) {
		NudgeSync(s)
	}
	msg := "Nothing brought in."
	if len(broughtIn) == 1 {
		msg = fmt.Sprintf("Brought in %s.", broughtIn[0])
	} else if len(broughtIn) > 1 {
		msg = fmt.Sprintf("Brought in %d items.", len(broughtIn))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"committed":  len(commits) > 0,
		"brought_in": broughtIn,
		"commits":    commits,
		"left":       left,
		"message":    msg,
	})
}

func (s *State) bringInOneHookAsOwner(actor Actor, snap *Snapshot, nameOrKey string, allowTool bool) (string, string) {
	for _, hk := range snap.Outside.Hooks {
		if hk.Kept {
			continue
		}
		if hk.Name != nameOrKey && hk.Key != nameOrKey {
			continue
		}
		blocked := hk.Blocked()
		if allowTool {
			blocked = hk.HardBlocked()
		}
		if blocked != "" {
			return "", blocked
		}
		if !allowTool && hk.Owner.Kind != store.HookOwnerUser {
			return "", fmt.Sprintf("Hook %s is owned by a tool; pass allow_tool: true to bring it in.", hk.Name)
		}
		manifestText, merr := store.HookManifestForOutside(hk, s.HubName)
		if merr != nil {
			return "", merr.Error()
		}
		scriptText := store.HookScriptForOutside(hk)
		if serr := NoSecret("hook.toml", manifestText); serr != nil {
			return "", serr.Error()
		}
		if serr := NoSecret(store.HookScriptName, scriptText); serr != nil {
			return "", serr.Error()
		}
		if hk.Carry.File != nil {
			if serr := NoSecret(hk.Carry.File.Rel, string(hk.Carry.File.Bytes)); serr != nil {
				return "", serr.Error()
			}
		}
		slug, serr := kernel.NewSlug(strings.ToLower(hk.Name))
		if serr != nil {
			return "", "Hook name is not a valid slug."
		}
		folder := store.HookFolderRel(slug)
		if _, statErr := os.Lstat(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(folder))); statErr == nil {
			return "", fmt.Sprintf("Mixtape already has a hook named %s.", slug)
		}
		outcome, cerr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{folder},
			Message: fmt.Sprintf("Bring hook %s into Mixtape", slug),
		}}, func() error {
			if err := store.WriteFileMode(s.Sources.Knowledge, folder+"/hook.toml", []byte(manifestText), false); err != nil {
				return err
			}
			if err := store.WriteFileMode(s.Sources.Knowledge, folder+"/"+store.HookScriptName, []byte(scriptText), true); err != nil {
				return err
			}
			if hk.Carry.File != nil {
				carriedRel := filepath.ToSlash(filepath.Join(folder, filepath.ToSlash(hk.Carry.File.Rel)))
				if err := store.WriteFileMode(s.Sources.Knowledge, carriedRel, hk.Carry.File.Bytes, hk.Carry.File.Executable); err != nil {
					return err
				}
			}
			return nil
		})
		if cerr != nil {
			return "", cerr.Error()
		}
		return outcome.SHA, ""
	}
	return "", fmt.Sprintf("hook:%s isn't outside Mixtape any more.", nameOrKey)
}

// HandleAdminProjectsList serves `GET /api/admin/projects`.
func (s *State) HandleAdminProjectsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	frame, err := s.Frame()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}
	projects := frame.Projects
	if projects == nil {
		projects = []catalog.ProjectView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":    len(projects),
		"projects": projects,
	})
}
