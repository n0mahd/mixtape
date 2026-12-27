package hubapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// ProposalsFile is `<stateDir>/proposals.json` (mode 0600, out of git).
	ProposalsFile = "proposals.json"
	// AgentClientPrefix marks proposals staged by MCP agents (exempt from ForgetUnpaired).
	AgentClientPrefix = "agent:"
	// KeepDecidedProposals bounds how many decided proposal statuses are retained.
	KeepDecidedProposals = 100
	// KeepDecidedProposalsFor is 30 days in seconds.
	KeepDecidedProposalsFor uint64 = 30 * 24 * 60 * 60

	maxProposalsFileBytes int64 = int64(catalog.ProposalMaxOpen) * int64(catalog.ProposalMaxBody)
)

// EditTargetRepo identifies which repository a Kind::Edit proposal targets.
type EditTargetRepo struct {
	Repo    string      `json:"repo"`
	Project kernel.Slug `json:"project,omitempty"`
}

// KnowledgeEditTarget returns the Knowledge repo EditTargetRepo.
func KnowledgeEditTarget() EditTargetRepo {
	return EditTargetRepo{Repo: "knowledge"}
}

// PublicSkillsEditTarget returns the PublicSkills repo EditTargetRepo.
func PublicSkillsEditTarget() EditTargetRepo {
	return EditTargetRepo{Repo: "public-skills"}
}

// ProjectEditTarget returns a registered project's EditTargetRepo.
func ProjectEditTarget(slug kernel.Slug) EditTargetRepo {
	return EditTargetRepo{Repo: "project", Project: slug}
}

// AgentStageMeta holds optional metadata attached to agent-staged proposals.
type AgentStageMeta struct {
	HookBase   string
	Summary    string
	EditTarget *EditTargetRepo
	EditBase   map[string]*string
}

// StoredProposal is one proposal persisted in `<stateDir>/proposals.json`.
type StoredProposal struct {
	ID            string                `json:"id"`
	ClientID      string                `json:"client_id"`
	Machine       string                `json:"machine"`
	User          string                `json:"user"`
	ReceivedAt    uint64                `json:"received_at"`
	State         catalog.ProposalState `json:"state"`
	DecidedAt     *uint64               `json:"decided_at,omitempty"`
	Note          string                `json:"note,omitempty"`
	AgentProposed bool                  `json:"agent_proposed,omitempty"`
	HookBase      *string               `json:"hook_base,omitempty"`
	Summary       *string               `json:"summary,omitempty"`
	EditTarget    *EditTargetRepo       `json:"edit_target,omitempty"`
	EditBase      map[string]*string    `json:"edit_base,omitempty"`
	Proposal      catalog.NewProposal   `json:"proposal"`
}

// IsAgent reports whether this proposal was staged by an agent via MCP rather
// than a paired machine's mxtp sync pass.
func (sp StoredProposal) IsAgent() bool {
	return sp.AgentProposed || strings.HasPrefix(sp.ClientID, AgentClientPrefix)
}

// ProposalTargetKey returns a canonical, same-machine-scoped identity key for
// sp covering (origin/machine, kind, normalized scope, target path or slug).
// Proposals from different machines, different client IDs, or different actor
// channels (paired client vs agent MCP) never share a key.
func ProposalTargetKey(sp StoredProposal) string {
	h := sha256.New()
	var lenBuf [8]byte
	writeBytes := func(b []byte) {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(b)))
		h.Write(lenBuf[:])
		h.Write(b)
	}
	writeStr := func(s string) {
		writeBytes([]byte(s))
	}
	writeBool := func(v bool) {
		if v {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
	}

	isAgent, clientID, machine := proposalOriginKey(sp)
	writeBool(isAgent)
	writeStr(clientID)
	writeStr(machine)
	writeStr(string(sp.Proposal.Kind))
	writeStr(proposalScopeKey(sp))
	writeStr(proposalTargetPathKey(sp))
	return hex.EncodeToString(h.Sum(nil))
}

func proposalOriginKey(sp StoredProposal) (bool, string, string) {
	isAgent := sp.IsAgent()
	clientID := strings.TrimSpace(sp.ClientID)
	machine := strings.ToLower(strings.TrimSpace(sp.Machine))
	if clientID == "" && machine == "" {
		// Unidentifiable origin: never collapse across unknown senders.
		clientID = "unknown:" + sp.ID
	}
	return isAgent, clientID, machine
}

func proposalScopeKey(sp StoredProposal) string {
	var parts [2]string
	if sp.Proposal.Project != nil && *sp.Proposal.Project != "" {
		parts[0] = "project:" + strings.ToLower(strings.TrimSpace(string(*sp.Proposal.Project)))
	} else {
		parts[0] = "global"
	}
	repo := "knowledge"
	proj := ""
	if sp.EditTarget != nil {
		if r := strings.ToLower(strings.TrimSpace(sp.EditTarget.Repo)); r != "" {
			repo = r
		}
		proj = strings.ToLower(strings.TrimSpace(string(sp.EditTarget.Project)))
	}
	if proj != "" {
		parts[1] = "repo:" + repo + ":" + proj
	} else {
		parts[1] = "repo:" + repo
	}
	return parts[0] + "|" + parts[1]
}

func proposalTargetPathKey(sp StoredProposal) string {
	name := strings.ToLower(strings.TrimSpace(sp.Proposal.Name))
	switch sp.Proposal.Kind {
	case catalog.ProposalHook:
		if name != "" {
			return "hooks/" + name
		}
		return proposalFilesTargetKey(sp)
	case catalog.ProposalSkill:
		if name != "" {
			return "skills/" + name
		}
		return proposalFilesTargetKey(sp)
	case catalog.ProposalNote:
		if name != "" {
			return "memory/" + name + ".md"
		}
		return proposalFilesTargetKey(sp)
	case catalog.ProposalInstruction:
		if name != "" {
			return "instruction/" + name
		}
		return proposalFilesTargetKey(sp)
	case catalog.ProposalEdit:
		if fk := proposalFilesTargetKey(sp); fk != "" {
			return fk
		}
		return "edit/" + name
	default:
		if name != "" {
			return string(sp.Proposal.Kind) + "/" + name
		}
		return proposalFilesTargetKey(sp)
	}
}

func proposalFilesTargetKey(sp StoredProposal) string {
	if len(sp.Proposal.Files) == 0 {
		return ""
	}
	targetRepo := KnowledgeEditTarget()
	if sp.EditTarget != nil && sp.EditTarget.Repo != "" {
		targetRepo = *sp.EditTarget
	}
	paths := make([]string, 0, len(sp.Proposal.Files))
	seen := make(map[string]struct{}, len(sp.Proposal.Files))
	for _, f := range sp.Proposal.Files {
		p := strings.TrimSpace(f.Path)
		if sp.Proposal.Kind == catalog.ProposalEdit {
			if resolved, err := ResolveEditRepoPath(targetRepo, p); err == nil {
				p = resolved
			}
		}
		p = strings.ToLower(filepath.ToSlash(p))
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return ""
	}
	return "files:" + strings.Join(paths, "\x00")
}

func supersedeMatchingWaiting(list []StoredProposal, targetKey, supersededByID string, now uint64, maxReceivedAt *uint64) {
	note := fmt.Sprintf("Superseded by newer proposal %s", supersededByID)
	if maxReceivedAt != nil {
		note = fmt.Sprintf("Superseded by proposal %s", supersededByID)
	}
	for i := range list {
		if list[i].State != catalog.ProposalWaiting || list[i].ID == supersededByID {
			continue
		}
		if maxReceivedAt != nil && list[i].ReceivedAt > *maxReceivedAt {
			continue
		}
		if ProposalTargetKey(list[i]) != targetKey {
			continue
		}
		nowCopy := now
		list[i].State = catalog.ProposalDeclined
		list[i].DecidedAt = &nowCopy
		list[i].Note = note
		list[i].Proposal.Files = nil
	}
}

// Status returns the compact machine-visible status summary.
func (sp StoredProposal) Status() catalog.ProposalStatus {
	at := sp.ReceivedAt
	if sp.DecidedAt != nil {
		at = *sp.DecidedAt
	}
	return catalog.ProposalStatus{
		Key:   sp.Proposal.Key,
		Kind:  sp.Proposal.Kind,
		Name:  sp.Proposal.Name,
		State: sp.State,
		At:    at,
		Note:  sp.Note,
	}
}

// DecodedProposalFile holds a base64-decoded proposal file entry.
type DecodedProposalFile struct {
	Path       string
	Data       []byte
	Executable bool
}

// DecodeFiles base64-decodes all files in the proposal.
func (sp StoredProposal) DecodeFiles() ([]DecodedProposalFile, error) {
	return decodeProposalFiles(sp.Proposal)
}

func decodeProposalFiles(p catalog.NewProposal) ([]DecodedProposalFile, error) {
	out := make([]DecodedProposalFile, 0, len(p.Files))
	for _, f := range p.Files {
		data, err := base64.StdEncoding.DecodeString(f.Content)
		if err != nil {
			return nil, fmt.Errorf("%s isn't valid base64", f.Path)
		}
		out = append(out, DecodedProposalFile{
			Path:       f.Path,
			Data:       data,
			Executable: f.Executable,
		})
	}
	return out, nil
}

// ValidateProposal enforces catalog.CheckProposal, auto-start skill bans,
// UTF-8 rules, and secret detection.
func ValidateProposal(p catalog.NewProposal) error {
	files, err := decodeProposalFiles(p)
	if err != nil {
		return err
	}
	sizes := make([]int, len(files))
	for i, f := range files {
		sizes[i] = len(f.Data)
	}
	if err := catalog.CheckProposal(p, sizes); err != nil {
		return err
	}
	for _, f := range files {
		if p.Kind == catalog.ProposalSkill {
			if harness.StartsByItself(strings.Split(f.Path, "/")) {
				return fmt.Errorf("%s starts by itself when an agent loads a skill; keep it out of Mixtape", f.Path)
			}
		}
		if p.Kind == catalog.ProposalEdit {
			if rest, ok := strings.CutPrefix(f.Path, "skills/"); ok {
				if _, inner, has := strings.Cut(rest, "/"); has {
					if harness.StartsByItself(strings.Split(inner, "/")) {
						return fmt.Errorf("%s starts by itself when an agent loads a skill; keep it out of Mixtape", f.Path)
					}
				}
			}
		}
		text := string(f.Data)
		if line, found := secret.FirstLine(text); found {
			return fmt.Errorf("%s looks like it holds a key (line %d); take it out and send it again", f.Path, line)
		}
	}
	return nil
}

// ResolveEditRepoPath maps a logical Kind::Edit path onto the repo-relative path for target.
func ResolveEditRepoPath(target EditTargetRepo, logicalPath string) (string, error) {
	if err := catalog.CheckProposalPath(logicalPath); err != nil {
		return "", err
	}
	switch target.Repo {
	case "", "knowledge":
		return logicalPath, nil
	case "public-skills":
		rest, ok := strings.CutPrefix(logicalPath, "skills/")
		if !ok {
			return "", fmt.Errorf("public skill edits must be under skills/<name>/..., not %q", logicalPath)
		}
		slugStr, file, has := strings.Cut(rest, "/")
		if !has || file == "" {
			return "", fmt.Errorf("public skill edit path %q must name a file inside a skill folder", logicalPath)
		}
		if _, err := kernel.NewSlug(slugStr); err != nil {
			return "", fmt.Errorf("invalid skill slug %q", slugStr)
		}
		return rest, nil
	case "project":
		if logicalPath == "AGENTS.md" || logicalPath == "CLAUDE.md" {
			return logicalPath, nil
		}
		if rest, ok := strings.CutPrefix(logicalPath, "skills/"); ok {
			slugStr, file, has := strings.Cut(rest, "/")
			if !has || file == "" {
				return "", fmt.Errorf("project skill edit path %q must name a file inside a skill folder", logicalPath)
			}
			if _, err := kernel.NewSlug(slugStr); err != nil {
				return "", fmt.Errorf("invalid skill slug %q", slugStr)
			}
			return ".agents/skills/" + rest, nil
		}
		return "", fmt.Errorf("project edits may change only AGENTS.md, CLAUDE.md, or skills/<name>/..., not %q", logicalPath)
	default:
		return "", fmt.Errorf("unknown edit target %q", target.Repo)
	}
}

// FileSHA256Hash returns the SHA-256 hex digest of a regular file at root/rel
// and whether the file existed. Refuses symlinks and non-regular files.
func FileSHA256Hash(root, rel string) (string, bool, error) {
	p := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("couldn't inspect %s: %w", rel, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("%s is a symlink and cannot be updated via a proposal", rel)
	}
	if !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("%s is not a regular file", rel)
	}
	data, err := safefs.ReadBoundedRegular(p, int64(catalog.ProposalMaxBytes))
	if err != nil {
		return "", false, fmt.Errorf("couldn't read %s: %w", rel, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), true, nil
}

// ProposalRefusalKind distinguishes validation vs capacity vs IO failures.
type ProposalRefusalKind int

const (
	// ProposalRefusedRule indicates a content/schema rule violation.
	ProposalRefusedRule ProposalRefusalKind = iota + 1
	// ProposalRefusedFull indicates the open proposal cap was reached.
	ProposalRefusedFull
	// ProposalRefusedFailed indicates a storage/IO failure.
	ProposalRefusedFailed
)

// ProposalRefusalError carries why a proposal submission was refused.
type ProposalRefusalError struct {
	Kind    ProposalRefusalKind
	Message string
}

// Error implements error.
func (e *ProposalRefusalError) Error() string {
	return e.Message
}

// Proposals manages pending and recently decided machine/agent proposals in
// `<stateDir>/proposals.json` (mode 0600, out of git).
type Proposals struct {
	file *webauth.JSONFile
	mu   sync.Mutex
	list []StoredProposal
}

// OpenProposals opens `<stateDir>/proposals.json`, skipping any legacy retired
// proposal kinds instead of dropping valid entries or failing boot.
func OpenProposals(stateDir string) *Proposals {
	file := webauth.NewJSONFile(filepath.Join(stateDir, ProposalsFile)).MaxBytes(maxProposalsFileBytes)
	var rawList []json.RawMessage
	file.LoadOptional(&rawList)
	var list []StoredProposal
	for _, raw := range rawList {
		var sp StoredProposal
		if err := json.Unmarshal(raw, &sp); err != nil {
			continue
		}
		list = append(list, sp)
	}
	return &Proposals{file: file, list: list}
}

func pruneProposals(list []StoredProposal, now uint64) []StoredProposal {
	var waiting, decided []StoredProposal
	for _, p := range list {
		if p.State == catalog.ProposalWaiting {
			waiting = append(waiting, p)
			continue
		}
		at := p.ReceivedAt
		if p.DecidedAt != nil {
			at = *p.DecidedAt
		}
		if now >= at && (now-at) > KeepDecidedProposalsFor {
			continue
		}
		decided = append(decided, p)
	}
	sort.Slice(decided, func(i, j int) bool {
		ai := decided[i].ReceivedAt
		if decided[i].DecidedAt != nil {
			ai = *decided[i].DecidedAt
		}
		aj := decided[j].ReceivedAt
		if decided[j].DecidedAt != nil {
			aj = *decided[j].DecidedAt
		}
		return ai > aj
	})
	if len(decided) > KeepDecidedProposals {
		decided = decided[:KeepDecidedProposals]
	}
	out := make([]StoredProposal, 0, len(waiting)+len(decided))
	out = append(out, waiting...)
	out = append(out, decided...)
	return out
}

func (ps *Proposals) saveLocked(next []StoredProposal, now uint64) error {
	pruned := pruneProposals(next, now)
	if len(pruned) == 0 {
		if err := ps.file.Remove(); err != nil {
			return err
		}
		ps.list = nil
		return nil
	}
	if err := ps.file.Save(pruned); err != nil {
		return err
	}
	ps.list = pruned
	return nil
}

// Submit stores a proposal sent by a paired machine client.
func (ps *Proposals) Submit(client Client, p catalog.NewProposal, now uint64) (catalog.ProposalStatus, bool, error) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for _, s := range ps.list {
		if s.ClientID == client.ID && s.Proposal.Key == p.Key {
			return s.Status(), false, nil
		}
	}
	if err := ValidateProposal(p); err != nil {
		return catalog.ProposalStatus{}, false, &ProposalRefusalError{Kind: ProposalRefusedRule, Message: err.Error()}
	}
	stored := StoredProposal{
		ClientID:   client.ID,
		Machine:    client.Machine,
		User:       client.User,
		ReceivedAt: now,
		State:      catalog.ProposalWaiting,
		Proposal:   p,
	}
	targetKey := ProposalTargetKey(stored)
	openTotal := 0
	openMine := 0
	for _, s := range ps.list {
		if s.State == catalog.ProposalWaiting && ProposalTargetKey(s) != targetKey {
			openTotal++
			if s.ClientID == client.ID {
				openMine++
			}
		}
	}
	if openMine >= catalog.ProposalMaxOpenPerLogin {
		return catalog.ProposalStatus{}, false, &ProposalRefusalError{
			Kind:    ProposalRefusedFull,
			Message: fmt.Sprintf("%d proposals from this login are waiting for the owner; it can send more once they decide", catalog.ProposalMaxOpenPerLogin),
		}
	}
	if openTotal >= catalog.ProposalMaxOpen {
		return catalog.ProposalStatus{}, false, &ProposalRefusalError{
			Kind:    ProposalRefusedFull,
			Message: fmt.Sprintf("%d proposals are waiting for the owner; try again once they decide", catalog.ProposalMaxOpen),
		}
	}
	id, err := randomHex(16)
	if err != nil {
		return catalog.ProposalStatus{}, false, &ProposalRefusalError{Kind: ProposalRefusedFailed, Message: err.Error()}
	}
	stored.ID = id
	next := append([]StoredProposal(nil), ps.list...)
	supersedeMatchingWaiting(next, targetKey, id, now, nil)
	next = append(next, stored)
	if err := ps.saveLocked(next, now); err != nil {
		return catalog.ProposalStatus{}, false, &ProposalRefusalError{Kind: ProposalRefusedFailed, Message: err.Error()}
	}
	return stored.Status(), true, nil
}

// SubmitAgent stages an agent-submitted proposal (e.g. `propose_hook` or
// `propose_edit`) outside git with `AgentProposed: true` so agents can never
// self-approve it.
func (ps *Proposals) SubmitAgent(machine string, p catalog.NewProposal, meta AgentStageMeta, now uint64) (StoredProposal, bool, error) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	callerID := AgentClientPrefix + cleanControl(machine, 64)
	for _, s := range ps.list {
		if s.State == catalog.ProposalWaiting && s.ClientID == callerID && s.Proposal.Key == p.Key {
			return s, false, nil
		}
	}
	if p.Kind != catalog.ProposalEdit || meta.EditTarget == nil || meta.EditTarget.Repo == "" || meta.EditTarget.Repo == "knowledge" {
		if err := ValidateProposal(p); err != nil {
			return StoredProposal{}, false, &ProposalRefusalError{Kind: ProposalRefusedRule, Message: err.Error()}
		}
	} else {
		files, err := decodeProposalFiles(p)
		if err != nil {
			return StoredProposal{}, false, &ProposalRefusalError{Kind: ProposalRefusedRule, Message: err.Error()}
		}
		for _, f := range files {
			if _, rerr := ResolveEditRepoPath(*meta.EditTarget, f.Path); rerr != nil {
				return StoredProposal{}, false, &ProposalRefusalError{Kind: ProposalRefusedRule, Message: rerr.Error()}
			}
			if line, found := secret.FirstLine(string(f.Data)); found {
				return StoredProposal{}, false, &ProposalRefusalError{
					Kind:    ProposalRefusedRule,
					Message: fmt.Sprintf("%s looks like it holds a key (line %d); take it out and send it again", f.Path, line),
				}
			}
		}
	}

	stored := StoredProposal{
		ClientID:      callerID,
		Machine:       cleanControl(machine, 64),
		User:          "agent",
		ReceivedAt:    now,
		State:         catalog.ProposalWaiting,
		AgentProposed: true,
		EditTarget:    meta.EditTarget,
		EditBase:      meta.EditBase,
		Proposal:      p,
	}
	if meta.HookBase != "" {
		hb := meta.HookBase
		stored.HookBase = &hb
	}
	if meta.Summary != "" {
		sm := meta.Summary
		stored.Summary = &sm
	}
	targetKey := ProposalTargetKey(stored)
	openTotal := 0
	openAgent := 0
	for _, s := range ps.list {
		if s.State == catalog.ProposalWaiting && ProposalTargetKey(s) != targetKey {
			openTotal++
			if s.IsAgent() {
				openAgent++
			}
		}
	}
	if openAgent >= catalog.ProposalMaxOpenAgent {
		return StoredProposal{}, false, &ProposalRefusalError{
			Kind:    ProposalRefusedFull,
			Message: fmt.Sprintf("%d agent proposals are waiting for the owner; wait until they decide", catalog.ProposalMaxOpenAgent),
		}
	}
	if openTotal >= catalog.ProposalMaxOpen {
		return StoredProposal{}, false, &ProposalRefusalError{
			Kind:    ProposalRefusedFull,
			Message: fmt.Sprintf("%d proposals are waiting for the owner; try again once they decide", catalog.ProposalMaxOpen),
		}
	}
	id, err := randomHex(16)
	if err != nil {
		return StoredProposal{}, false, &ProposalRefusalError{Kind: ProposalRefusedFailed, Message: err.Error()}
	}
	stored.ID = id
	next := append([]StoredProposal(nil), ps.list...)
	supersedeMatchingWaiting(next, targetKey, id, now, nil)
	next = append(next, stored)
	if err := ps.saveLocked(next, now); err != nil {
		return StoredProposal{}, false, &ProposalRefusalError{Kind: ProposalRefusedFailed, Message: err.Error()}
	}
	return stored, true, nil
}

// Waiting returns all proposals currently awaiting owner review, newest first.
func (ps *Proposals) Waiting() []StoredProposal {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	var out []StoredProposal
	for _, p := range ps.list {
		if p.State == catalog.ProposalWaiting {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ReceivedAt > out[j].ReceivedAt })
	return out
}

// Get returns a single stored proposal by id.
func (ps *Proposals) Get(id string) (StoredProposal, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for _, p := range ps.list {
		if p.ID == id {
			return p, true
		}
	}
	return StoredProposal{}, false
}

// ForClient returns statuses of all proposals belonging to clientID.
func (ps *Proposals) ForClient(clientID string) []catalog.ProposalStatus {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	var out []catalog.ProposalStatus
	for _, p := range ps.list {
		if p.ClientID == clientID {
			out = append(out, p.Status())
		}
	}
	return out
}

// MarkDecided transitions a waiting proposal to Approved or Declined, dropping
// its file payloads, cascade-superseding any older waiting proposals from the
// same machine/client for the same target, and persisting the compact status.
func (ps *Proposals) MarkDecided(id string, state catalog.ProposalState, note string, now uint64) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	next := append([]StoredProposal(nil), ps.list...)
	idx := -1
	for i := range next {
		if next[i].ID == id && next[i].State == catalog.ProposalWaiting {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errors.New("proposal not found or already decided")
	}
	targetKey := ProposalTargetKey(next[idx])
	decidedReceivedAt := next[idx].ReceivedAt
	next[idx].State = state
	nowCopy := now
	next[idx].DecidedAt = &nowCopy
	next[idx].Note = note
	next[idx].Proposal.Files = nil
	supersedeMatchingWaiting(next, targetKey, id, now, &decidedReceivedAt)
	return ps.saveLocked(next, now)
}

// HookApproveMode controls whether an approved hook proposal is committed
// enabled or paused (`enabled = false`).
type HookApproveMode int

const (
	// ApproveModeEnable commits the hook enabled (default).
	ApproveModeEnable HookApproveMode = iota
	// ApproveModePaused commits the hook with `enabled = false` until the owner enables it.
	ApproveModePaused
)

// ApproveProposal commits a waiting proposal to git and marks it Approved.
// For hook proposals it defaults to ApproveModeEnable.
//
// SECURITY INVARIANT: Agents (`actor.IsAgent()`) are STRICTLY FORBIDDEN from
// approving ANY proposal (self-approval lock, Decision 0109).
func ApproveProposal(s *State, actor Actor, id string) (store.ChangeOutcome, []string, error) {
	return ApproveProposalWithMode(s, actor, id, ApproveModeEnable)
}

// ApproveProposalWithMode commits a waiting proposal to git and marks it Approved,
// honoring mode (ApproveModeEnable vs ApproveModePaused) for hook proposals.
//
// SECURITY INVARIANT: Agents (`actor.IsAgent()`) are STRICTLY FORBIDDEN from
// approving ANY proposal (self-approval lock, Decision 0109).
func ApproveProposalWithMode(s *State, actor Actor, id string, mode HookApproveMode) (store.ChangeOutcome, []string, error) {
	if mode != ApproveModeEnable && mode != ApproveModePaused {
		return store.ChangeOutcome{}, nil, &ChangeError{
			Kind:    ChangeErrRefused,
			Message: "Choose Approve & Enable or Approve Paused.",
		}
	}
	if actor.IsAgent() {
		return store.ChangeOutcome{}, nil, &ChangeError{
			Kind:    ChangeErrForbidden,
			Message: "Agents cannot approve staged proposals or hooks; the owner must approve them in the hub or CLI.",
		}
	}
	if err := actor.Authorise(s); err != nil {
		return store.ChangeOutcome{}, nil, err
	}
	sp, ok := s.Writer.Proposals.Get(id)
	if !ok || sp.State != catalog.ProposalWaiting {
		return store.ChangeOutcome{}, nil, &ChangeError{
			Kind:    ChangeErrRefused,
			Message: "That proposal is no longer waiting.",
		}
	}
	files, err := sp.DecodeFiles()
	if err != nil {
		return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: err.Error()}
	}
	targetRepo := KnowledgeEditTarget()
	if sp.Proposal.Kind != catalog.ProposalHook && sp.EditTarget != nil && sp.EditTarget.Repo != "" {
		targetRepo = *sp.EditTarget
	}
	var (
		root     string
		repoKind catalog.RepoKind
	)
	switch targetRepo.Repo {
	case "", "knowledge":
		root = s.Sources.Knowledge
		repoKind = catalog.RepoKnowledge{}
	case "public-skills":
		if s.Sources.PublicSkills == "" {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: "Public skills repo is not configured."}
		}
		root = s.Sources.PublicSkills
		repoKind = catalog.RepoPublicSkills{}
	case "project":
		projRoot, found := projectRootFor(s.Sources, targetRepo.Project)
		if !found {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: "Target project is not registered."}
		}
		root = projRoot
		repoKind = catalog.RepoProject{Slug: targetRepo.Project}
	default:
		return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: "Unknown proposal target repository."}
	}

	// Verify per-file edit base hashes so stale proposals never overwrite concurrent edits.
	type plannedWrite struct {
		repoRel    string
		data       []byte
		executable bool
	}
	var writes []plannedWrite
	var writtenPaths []string

	if sp.Proposal.Kind == catalog.ProposalHook {
		slug, slugErr := kernel.NewSlug(sp.Proposal.Name)
		if slugErr != nil {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: "That hook name isn't valid."}
		}
		if sp.HookBase != nil && *sp.HookBase != "" {
			cur, rErr := store.ReadHook(root, slug)
			if rErr != nil || cur.Base != *sp.HookBase {
				return store.ChangeOutcome{}, nil, &ChangeError{
					Kind:    ChangeErrRefused,
					Message: fmt.Sprintf("hooks/%s changed since this proposal was staged; review and re-stage.", slug),
				}
			}
		}
		var (
			manifestRaw []byte
			hasManifest bool
		)
		fileByPath := make(map[string]DecodedProposalFile, len(files))
		for _, f := range files {
			if pErr := catalog.CheckProposalPath(f.Path); pErr != nil {
				return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: pErr.Error()}
			}
			fileByPath[f.Path] = f
			if f.Path == store.HookManifestName {
				manifestRaw = f.Data
				hasManifest = true
			}
		}
		if !hasManifest {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: "The hook proposal has no hook.toml."}
		}
		if !utf8.Valid(manifestRaw) {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: "hook.toml isn't valid UTF-8."}
		}
		manifest, mErr := store.ParseHookManifest(string(manifestRaw))
		if mErr != nil {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: fmt.Sprintf("hook.toml isn't valid: %v", mErr)}
		}
		if rErr := store.CheckHookRun(manifest.Run); rErr != nil {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: rErr.Error()}
		}
		scriptFile, hasScript := fileByPath[manifest.Run]
		if !hasScript {
			return store.ChangeOutcome{}, nil, &ChangeError{
				Kind:    ChangeErrRefused,
				Message: fmt.Sprintf("The hook proposal is missing its script %s.", manifest.Run),
			}
		}
		if !utf8.Valid(scriptFile.Data) {
			return store.ChangeOutcome{}, nil, &ChangeError{
				Kind:    ChangeErrRefused,
				Message: fmt.Sprintf("%s isn't valid UTF-8.", manifest.Run),
			}
		}
		if sErr := store.CheckHookScript(string(scriptFile.Data)); sErr != nil {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: sErr.Error()}
		}
		fields := store.HookFieldsOf(manifest)
		fields.Enabled = mode == ApproveModeEnable
		if strings.TrimSpace(fields.Description) == "" {
			fields.Description = fmt.Sprintf("Hook %s", slug)
		}
		renderedManifest, rErr := store.HookManifestText(fields)
		if rErr != nil {
			return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: rErr.Error()}
		}
		for _, f := range files {
			repoRel := filepath.ToSlash(filepath.Join(store.HooksDir, string(slug), f.Path))
			data := f.Data
			execBit := f.Executable
			switch f.Path {
			case store.HookManifestName:
				data = []byte(renderedManifest)
				execBit = false
			case manifest.Run:
				execBit = true
			}
			writes = append(writes, plannedWrite{
				repoRel:    repoRel,
				data:       data,
				executable: execBit,
			})
			writtenPaths = append(writtenPaths, repoRel)
		}
	} else {
		for _, f := range files {
			repoRel := f.Path
			switch sp.Proposal.Kind {
			case catalog.ProposalEdit:
				resolved, rerr := ResolveEditRepoPath(targetRepo, f.Path)
				if rerr != nil {
					return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: rerr.Error()}
				}
				repoRel = resolved
				if sp.EditBase != nil {
					if expected, hasKey := sp.EditBase[f.Path]; hasKey {
						cur, curExists, herr := FileSHA256Hash(root, repoRel)
						if herr != nil {
							return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: herr.Error()}
						}
						expectedStr := ""
						if expected != nil {
							expectedStr = *expected
						}
						curStr := ""
						if curExists {
							curStr = cur
						}
						if expectedStr != curStr {
							return store.ChangeOutcome{}, nil, &ChangeError{
								Kind:    ChangeErrRefused,
								Message: fmt.Sprintf("%s changed since this proposal was staged; review and re-stage.", repoRel),
							}
						}
					}
				}
			case catalog.ProposalSkill:
				repoRel = filepath.ToSlash(filepath.Join("skills", sp.Proposal.Name, f.Path))
			case catalog.ProposalNote:
				if sp.Proposal.Project != nil && *sp.Proposal.Project != "" {
					repoRel = filepath.ToSlash(filepath.Join("memory", "projects", string(*sp.Proposal.Project), f.Path))
				} else if strings.HasPrefix(f.Path, "memory/") {
					repoRel = f.Path
				} else {
					repoRel = filepath.ToSlash(filepath.Join("memory", f.Path))
				}
			case catalog.ProposalInstruction:
				repoRel = f.Path
			case catalog.ProposalHook:
				return store.ChangeOutcome{}, nil, &ChangeError{Kind: ChangeErrRefused, Message: "Unexpected hook proposal path."}
			}
			writes = append(writes, plannedWrite{
				repoRel:    repoRel,
				data:       f.Data,
				executable: f.Executable,
			})
			writtenPaths = append(writtenPaths, repoRel)
		}
	}

	commitMsg := fmt.Sprintf("Approve proposal %s (%s)", sp.Proposal.Name, sp.Proposal.Kind)
	decisionNote := "Approved"
	if sp.Proposal.Kind == catalog.ProposalHook && mode == ApproveModePaused {
		commitMsg = fmt.Sprintf("Approve proposal %s (%s, paused)", sp.Proposal.Name, sp.Proposal.Kind)
		decisionNote = "Approved paused"
	} else if sp.Proposal.Kind == catalog.ProposalNote && !sp.AgentProposed {
		fileName := sp.Proposal.Name + ".md"
		if len(files) > 0 && files[0].Path != "" {
			fileName = filepath.Base(files[0].Path)
		}
		if sp.Proposal.Project != nil && *sp.Proposal.Project != "" {
			commitMsg = fmt.Sprintf("Bring Claude Code's note %s on %s in from %s", fileName, *sp.Proposal.Project, sp.Machine)
		} else {
			commitMsg = fmt.Sprintf("Bring Claude Code's note %s in from %s", fileName, sp.Machine)
		}
	}
	repos := []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   writtenPaths,
		Message: commitMsg,
	}}
	outcome, err := CommitAs(s, actor, repos, func() error {
		for _, wr := range writes {
			if werr := store.WriteFileMode(root, wr.repoRel, wr.data, wr.executable); werr != nil {
				return werr
			}
		}
		return nil
	})
	if err != nil {
		return store.ChangeOutcome{}, nil, err
	}
	if merr := s.Writer.Proposals.MarkDecided(id, catalog.ProposalApproved, decisionNote, nowUnix()); merr != nil {
		return outcome, writtenPaths, &ChangeError{Kind: ChangeErrRefused, Message: merr.Error()}
	}
	s.UIEvents.Bump()
	return outcome, writtenPaths, nil
}

// DeclineProposal marks a waiting proposal Declined. Refused for agents.
func DeclineProposal(s *State, actor Actor, id, note string) error {
	if actor.IsAgent() {
		return &ChangeError{
			Kind:    ChangeErrForbidden,
			Message: "Agents cannot approve or decline staged proposals.",
		}
	}
	if err := actor.Authorise(s); err != nil {
		return err
	}
	if err := s.Writer.Proposals.MarkDecided(id, catalog.ProposalDeclined, note, nowUnix()); err != nil {
		return &ChangeError{Kind: ChangeErrRefused, Message: err.Error()}
	}
	s.UIEvents.Bump()
	return nil
}

// ---------------------------------------------------------------- Machine Proposal & Outbox HTTP APIs

// HandleAPIProposalsList serves `GET /api/proposals` and `GET /api/outbox` for paired machines.
func (s *State) HandleAPIProposalsList(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	statuses := s.Writer.Proposals.ForClient(client.ID)
	if statuses == nil {
		statuses = []catalog.ProposalStatus{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"proposals": statuses,
	})
}

// HandleAPIProposalsSubmit serves `POST /api/proposals` and `POST /api/outbox` for paired machines.
func (s *State) HandleAPIProposalsSubmit(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	var req catalog.NewProposal
	if err := decodeBoundedJSON(r, int64(catalog.ProposalMaxBody), &req); err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Proposal exceeds maximum size.")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "Invalid proposal JSON.")
		return
	}
	status, created, err := s.Writer.Proposals.Submit(client, req, nowUnix())
	if err != nil {
		var rerr *ProposalRefusalError
		if errors.As(err, &rerr) {
			switch rerr.Kind {
			case ProposalRefusedRule:
				writeJSONError(w, http.StatusBadRequest, rerr.Message)
			case ProposalRefusedFull:
				writeJSONError(w, http.StatusTooManyRequests, rerr.Message)
			case ProposalRefusedFailed:
				writeJSONError(w, http.StatusInternalServerError, rerr.Message)
			}
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if created {
		s.UIEvents.Bump()
		writeJSON(w, http.StatusCreated, status)
		return
	}
	writeJSON(w, http.StatusOK, status)
}
