package hubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// BuiltinMCPBodyLimit caps `/gateway/mixtape` and `/mcp` JSON-RPC request bodies (12 MiB).
	BuiltinMCPBodyLimit int64 = 12 << 20

	defaultMCPProtocolVersion  = "2025-03-26"
	maxMCPInstructionsBytes    = 12 * 1024
	maxGlobalInstructionsBytes = 7 * 1024
	mcpResourceNotFoundCode    = -32002

	baseMCPGuidance     = "Built-in Mixtape hub MCP server. Use `read_skill` (or MCP prompts / `mixtape://skills/<name>`) to load skills, `read_instruction` (or `mixtape://instructions/global`) for instructions, and `read_memory` / `upsert_memory` (or `mixtape://memory/<name>`) for persistent memory notes. Write tools commit to git on the hub with Mixtape-Change: mcp; while background sync is on, changes reach paired machines automatically."
	readOnlyMCPGuidance = "Built-in Mixtape hub MCP server (read-only access via `mixtape:read`). Use `read_skill` (or MCP prompts / `mixtape://skills/<name>`) to load skills, `read_instruction` (or `mixtape://instructions/global`) for instructions, and `read_memory` (or `mixtape://memory/<name>`) for persistent memory notes. Write tools are disabled for this connection."
)

// ToolOutcome is the internal result of executing one Core MCP tool.
type ToolOutcome struct {
	OK          bool
	Unknown     bool
	Value       any
	AuditReason string
	Message     string
}

func toolOK(v any) ToolOutcome {
	return ToolOutcome{OK: true, Value: v}
}

func toolErr(auditReason, message string) ToolOutcome {
	return ToolOutcome{OK: false, AuditReason: auditReason, Message: message}
}

func toolUnknown() ToolOutcome {
	return ToolOutcome{Unknown: true}
}

func noteMCPAudit(gw *gateway.Gateway, machine, tool, refused string) {
	if gw == nil || gw.Log == nil {
		return
	}
	verdict := gateway.VerdictAllowed
	if refused != "" {
		verdict = gateway.VerdictDenied
	}
	gw.Log.Record(gateway.LogEntry{
		At:      nowUnix(),
		Machine: gateway.CleanText(machine, 64),
		Server:  gateway.BuiltinServer,
		Tool:    gateway.CleanText(tool, 128),
		Allowed: refused == "",
		Reason:  refused,
		Times:   1,
		CallRef: gateway.NewCallRef(),
		Verdict: &verdict,
	})
}

// HandleCoreMCP handles `/gateway/mixtape` authenticated with a paired machine's
// gateway token (`Authorization: Bearer atg_...`).
func (s *State) HandleCoreMCP(w http.ResponseWriter, r *http.Request) {
	if s.Gateway == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	webauth.MarkNoCompress(w)
	tok, ok := gateway.BearerToken(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Send this machine's Mixtape gateway token as a Bearer token.\n")
		return
	}
	rec, authed := s.Gateway.Tokens.Authenticate(tok)
	if !authed {
		noteMCPAudit(s.Gateway, "unknown", "", "unknown or revoked token")
		writePlain(w, http.StatusUnauthorized, "That gateway token is unknown or was revoked.\n")
		return
	}
	body, err := readBoundedBody(r, BuiltinMCPBodyLimit)
	if err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "That request is too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "Could not read request body.\n")
		return
	}
	s.HandleCoreMCPAuthenticated(w, r, rec.Machine, true, body)
}

// HandleCoreMCPAuthenticated processes an already-authenticated Streamable HTTP
// MCP JSON-RPC 2.0 request for either `/gateway/mixtape` (`canWrite = true`) or
// `/mcp` (OAuth 2.1 bearer token, `canWrite` governed by granted scope).
func (s *State) HandleCoreMCPAuthenticated(w http.ResponseWriter, r *http.Request, machine string, canWrite bool, body []byte) {
	webauth.MarkNoCompress(w)
	switch r.Method {
	case http.MethodGet:
		if len(body) == 0 {
			w.Header().Set("Allow", "POST, DELETE")
			writePlain(w, http.StatusMethodNotAllowed, "Send JSON-RPC requests with POST.\n")
			return
		}
	case http.MethodDelete:
		if len(body) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if r.Method != http.MethodPost {
		noteMCPAudit(s.Gateway, machine, "", "method not allowed")
		w.Header().Set("Allow", "POST, DELETE")
		writePlain(w, http.StatusMethodNotAllowed, "Send POST with a JSON-RPC message, or DELETE without a body.\n")
		return
	}

	msg, err := gateway.ReadRPC(body)
	if err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	if !gateway.HeadersAgree(r.Header, msg) {
		noteMCPAudit(s.Gateway, machine, msg.Tool, "headers disagree with the body")
		writePlain(w, http.StatusBadRequest, "Mcp-Method or Mcp-Name doesn't match the message.\n")
		return
	}
	if !msg.IsRequest() {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	answer := s.handleMCPRequest(r.Context(), machine, canWrite, msg)
	writeJSONNoCompress(w, http.StatusOK, answer)
}

func (s *State) handleMCPRequest(ctx context.Context, machine string, canWrite bool, msg *gateway.RPCMessage) map[string]any {
	params, ok := msg.Parsed["params"].(map[string]any)
	if !ok {
		params = nil
	}
	switch msg.Method {
	case "initialize":
		proto := defaultMCPProtocolVersion
		if p, ok := params["protocolVersion"].(string); ok {
			trimmed := strings.TrimSpace(p)
			if trimmed != "" && len(trimmed) <= 32 && isASCIIPrint(trimmed) {
				proto = trimmed
			}
		}
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result": map[string]any{
				"protocolVersion": proto,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"prompts":   map[string]any{},
					"resources": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    gateway.BuiltinServer,
					"version": "1.0.0",
				},
				"instructions": s.buildMCPInstructions(canWrite),
			},
		}
	case "ping":
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{},
		}
	case "tools/list":
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result": map[string]any{
				"tools": CoreMCPToolsForScope(s.ArtifactsActive() != nil, s.SubagentsEnabled(), canWrite),
			},
		}
	case "tools/call":
		return s.handleMCPToolCall(ctx, machine, canWrite, msg, params)
	case "prompts/list":
		return s.handleMCPPromptsList(machine, msg.ID)
	case "prompts/get":
		return s.handleMCPPromptsGet(machine, msg.ID, params)
	case "resources/list":
		return s.handleMCPResourcesList(machine, msg.ID)
	case "resources/read":
		return s.handleMCPResourcesRead(machine, msg.ID, params)
	default:
		noteMCPAudit(s.Gateway, machine, msg.Method, "method not found")
		return gateway.RPCError(msg.ID, gateway.ErrCodeMethodNotFound, fmt.Sprintf("Method %q is not supported.", gateway.CleanText(msg.Method, 128)))
	}
}

func isASCIIPrint(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func (s *State) handleMCPToolCall(ctx context.Context, machine string, canWrite bool, msg *gateway.RPCMessage, params map[string]any) map[string]any {
	toolName := msg.Tool
	rawArgs := params["arguments"]
	var args map[string]any
	if rawArgs == nil {
		args = map[string]any{}
	} else {
		var ok bool
		args, ok = rawArgs.(map[string]any)
		if !ok {
			noteMCPAudit(s.Gateway, machine, toolName, "invalid arguments")
			return gateway.RPCError(msg.ID, gateway.ErrCodeInvalidParams, "`params.arguments` must be a JSON object.")
		}
	}
	if !canWrite && !IsReadOnlyTool(toolName) {
		if IsWriteTool(toolName) {
			noteMCPAudit(s.Gateway, machine, toolName, "read-only scope")
			return map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"content": []map[string]any{{
						"type": "text",
						"text": "This connection only has read-only access (mixtape:read). Reconnect and allow Read & write access to modify Mixtape.",
					}},
					"isError": true,
				},
			}
		}
		noteMCPAudit(s.Gateway, machine, toolName, "unknown tool")
		return gateway.RPCError(msg.ID, gateway.ErrCodeInvalidParams, fmt.Sprintf("Unknown tool %q.", gateway.CleanText(toolName, 128)))
	}

	outcome := s.DispatchCoreMCPTool(ctx, machine, toolName, args)
	if outcome.Unknown {
		noteMCPAudit(s.Gateway, machine, toolName, "unknown tool")
		return gateway.RPCError(msg.ID, gateway.ErrCodeInvalidParams, fmt.Sprintf("Unknown tool %q.", gateway.CleanText(toolName, 128)))
	}
	if !outcome.OK {
		noteMCPAudit(s.Gateway, machine, toolName, outcome.AuditReason)
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result": map[string]any{
				"content": []map[string]any{{
					"type": "text",
					"text": outcome.Message,
				}},
				"isError": true,
			},
		}
	}
	noteMCPAudit(s.Gateway, machine, toolName, "")
	pretty, mErr := json.MarshalIndent(outcome.Value, "", "  ")
	if mErr != nil {
		pretty = []byte("{}")
	}
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      msg.ID,
		"result": map[string]any{
			"content": []map[string]any{{
				"type": "text",
				"text": string(pretty),
			}},
			"isError": false,
		},
	}
}

// ---------------------------------------------------------------- Enriched Context (Instructions, Prompts, Resources)

func enabledGlobalSkills(cat *catalog.StoreCatalog) []catalog.Skill {
	byName := map[string]catalog.Skill{}
	for _, sk := range cat.Skills {
		if !sk.Home.Scope().IsGlobal() || sk.Skipped != nil {
			continue
		}
		pl := cat.Placements.Of(sk.Home, sk.Name)
		if !pl.Global() {
			continue
		}
		anyAgent := false
		for _, hk := range kernel.AgentHarnesses() {
			if pl.Wants(hk) {
				anyAgent = true
				break
			}
		}
		if !anyAgent {
			continue
		}
		name := string(sk.Name)
		if existing, exists := byName[name]; exists && existing.Home.Kind == catalog.SkillHomePrivate {
			continue
		}
		byName[name] = sk
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]catalog.Skill, 0, len(names))
	for _, n := range names {
		out = append(out, byName[n])
	}
	return out
}

func validMemoryResourceName(name string) bool {
	if name == "" || len(name) > 128 || strings.HasPrefix(name, ".") || strings.Contains(name, "..") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '/' || c == '\\' || c == '?' || c == '#' || c == '%' || c <= 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func truncateUTF8Bytes(text string, maxBytes int, suffix string) string {
	if len(text) <= maxBytes {
		return text
	}
	keep := maxBytes - len(suffix)
	if keep < 0 {
		keep = 0
	}
	if keep > len(text) {
		keep = len(text)
	}
	for keep > 0 && (text[keep]&0xC0) == 0x80 {
		keep--
	}
	return text[:keep] + suffix
}

func (s *State) buildMCPInstructions(canWrite bool) string {
	base := baseMCPGuidance
	if !canWrite {
		base = readOnlyMCPGuidance
	}
	cat, err := s.Catalog()
	if err != nil {
		return base
	}
	var b strings.Builder
	b.WriteString(base)

	for _, inst := range cat.Instructions {
		if inst.Scope.IsGlobal() && inst.FileName == "AGENTS.md" {
			raw := strings.TrimSpace(string(inst.Body.Raw()))
			if raw != "" {
				b.WriteString("\n\n## Global Instructions\n\n")
				if len(secret.Lines(raw)) == 0 {
					b.WriteString(truncateUTF8Bytes(raw, maxGlobalInstructionsBytes, "\n… (truncated; read `mixtape://instructions/global` for full text)"))
				} else {
					b.WriteString("(Omitted from initialize instructions because a secret-shaped line was detected; inspect in the hub.)")
				}
			}
			break
		}
	}

	skills := enabledGlobalSkills(cat)
	if len(skills) > 0 {
		b.WriteString("\n\n## Available Global Skills\n")
		for _, sk := range skills {
			b.WriteString("\n- `")
			b.WriteString(string(sk.Name))
			b.WriteByte('`')
			desc := strings.Join(strings.Fields(sk.Description), " ")
			if desc != "" && len(secret.Lines(desc)) == 0 {
				b.WriteString(": ")
				b.WriteString(truncateUTF8Bytes(desc, 160, "…"))
			}
		}
	}

	var notes []catalog.MemoryPage
	for _, m := range cat.Memory {
		if m.InStore() && validMemoryResourceName(m.Name) && len(secret.Lines(m.Name)) == 0 {
			notes = append(notes, m)
		}
	}
	sort.Slice(notes, func(i, j int) bool { return notes[i].Name < notes[j].Name })
	if len(notes) > 0 {
		b.WriteString("\n\n## Memory Notes\n")
		for _, m := range notes {
			b.WriteString("\n- `")
			b.WriteString(strings.ReplaceAll(m.Name, "`", "'"))
			b.WriteByte('`')
			desc := strings.Join(strings.Fields(m.Description), " ")
			if desc != "" && len(secret.Lines(desc)) == 0 {
				b.WriteString(": ")
				b.WriteString(truncateUTF8Bytes(desc, 160, "…"))
			}
		}
	}
	return truncateUTF8Bytes(b.String(), maxMCPInstructionsBytes, "\n… (truncated; use `list_skills` / `list_memory` for full index)")
}

func (s *State) handleMCPPromptsList(machine string, id any) map[string]any {
	cat, err := s.Catalog()
	if err != nil {
		noteMCPAudit(s.Gateway, machine, "prompts/list", "snapshot failed")
		return gateway.RPCError(id, gateway.ErrCodeInternal, "Couldn't read the Mixtape store.")
	}
	skills := enabledGlobalSkills(cat)
	prompts := make([]map[string]any, 0, len(skills))
	for _, sk := range skills {
		prompts = append(prompts, map[string]any{
			"name":        string(sk.Name),
			"description": sk.Description,
		})
	}
	noteMCPAudit(s.Gateway, machine, "prompts/list", "")
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  map[string]any{"prompts": prompts},
	}
}

func (s *State) handleMCPPromptsGet(machine string, id any, params map[string]any) map[string]any {
	rawName, ok := params["name"].(string)
	if !ok {
		noteMCPAudit(s.Gateway, machine, "prompts/get", "invalid input")
		return gateway.RPCError(id, gateway.ErrCodeInvalidParams, "`params.name` must be a string.")
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(rawName))
	if err != nil {
		noteMCPAudit(s.Gateway, machine, "prompts/get", "invalid input")
		return gateway.RPCError(id, gateway.ErrCodeInvalidParams, "Prompt name must be a valid skill slug.")
	}
	cat, err := s.Catalog()
	if err != nil {
		noteMCPAudit(s.Gateway, machine, "prompts/get", "snapshot failed")
		return gateway.RPCError(id, gateway.ErrCodeInternal, "Couldn't read the Mixtape store.")
	}
	var found *catalog.Skill
	for _, sk := range enabledGlobalSkills(cat) {
		if sk.Name == slug {
			cp := sk
			found = &cp
			break
		}
	}
	if found == nil {
		noteMCPAudit(s.Gateway, machine, "prompts/get", "not found")
		return gateway.RPCError(id, gateway.ErrCodeInvalidParams, fmt.Sprintf("Unknown prompt %q.", string(slug)))
	}
	root, folder, lok := store.LocateSkillFolder(s.Sources, found.Home, string(slug))
	if !lok {
		noteMCPAudit(s.Gateway, machine, "prompts/get", "not found")
		return gateway.RPCError(id, gateway.ErrCodeInvalidParams, "Skill folder is missing.")
	}
	opened, rerr := store.ReadSkillFileText(root, folder, "SKILL.md")
	if rerr != nil {
		noteMCPAudit(s.Gateway, machine, "prompts/get", "read error")
		return gateway.RPCError(id, gateway.ErrCodeInternal, "Couldn't read the skill prompt.")
	}
	noteMCPAudit(s.Gateway, machine, "prompts/get", "")
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"description": found.Description,
			"messages": []map[string]any{{
				"role": "user",
				"content": map[string]any{
					"type": "text",
					"text": opened.Text,
				},
			}},
		},
	}
}

func (s *State) handleMCPResourcesList(machine string, id any) map[string]any {
	cat, err := s.Catalog()
	if err != nil {
		noteMCPAudit(s.Gateway, machine, "resources/list", "snapshot failed")
		return gateway.RPCError(id, gateway.ErrCodeInternal, "Couldn't read the Mixtape store.")
	}
	resources := make([]map[string]any, 0)
	for _, inst := range cat.Instructions {
		if inst.Scope.IsGlobal() && inst.FileName == "AGENTS.md" {
			resources = append(resources, map[string]any{
				"uri":         "mixtape://instructions/global",
				"name":        "Global Instructions",
				"description": "Owner's global AGENTS.md instructions",
				"mimeType":    "text/markdown",
			})
			break
		}
	}
	for _, sk := range enabledGlobalSkills(cat) {
		resources = append(resources, map[string]any{
			"uri":         "mixtape://skills/" + string(sk.Name),
			"name":        string(sk.Name),
			"description": sk.Description,
			"mimeType":    "text/markdown",
		})
	}
	var notes []catalog.MemoryPage
	for _, m := range cat.Memory {
		if m.InStore() && validMemoryResourceName(m.Name) {
			notes = append(notes, m)
		}
	}
	sort.Slice(notes, func(i, j int) bool { return notes[i].Name < notes[j].Name })
	for _, m := range notes {
		resources = append(resources, map[string]any{
			"uri":         "mixtape://memory/" + m.Name,
			"name":        m.Name,
			"description": m.Description,
			"mimeType":    "text/markdown",
		})
	}
	noteMCPAudit(s.Gateway, machine, "resources/list", "")
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  map[string]any{"resources": resources},
	}
}

func (s *State) handleMCPResourcesRead(machine string, id any, params map[string]any) map[string]any {
	uri, ok := params["uri"].(string)
	if !ok {
		noteMCPAudit(s.Gateway, machine, "resources/read", "invalid input")
		return gateway.RPCError(id, gateway.ErrCodeInvalidParams, "`params.uri` must be a string.")
	}
	rest, hasPrefix := strings.CutPrefix(uri, "mixtape://")
	if !hasPrefix || rest == "" || strings.HasSuffix(rest, "/") || strings.Count(rest, "/") != 1 || strings.Contains(rest, "..") || strings.ContainsAny(rest, `\?#%`) {
		noteMCPAudit(s.Gateway, machine, "resources/read", "invalid input")
		return gateway.RPCError(id, gateway.ErrCodeInvalidParams, "Invalid mixtape:// resource URI.")
	}
	cat, err := s.Catalog()
	if err != nil {
		noteMCPAudit(s.Gateway, machine, "resources/read", "snapshot failed")
		return gateway.RPCError(id, gateway.ErrCodeInternal, "Couldn't read the Mixtape store.")
	}
	var text string
	switch {
	case rest == "instructions/global":
		found := false
		for _, inst := range cat.Instructions {
			if inst.Scope.IsGlobal() && inst.FileName == "AGENTS.md" {
				text = string(inst.Body.Raw())
				found = true
				break
			}
		}
		if !found {
			noteMCPAudit(s.Gateway, machine, "resources/read", "not found")
			return gateway.RPCError(id, mcpResourceNotFoundCode, "Global instructions not found.")
		}
	case strings.HasPrefix(rest, "skills/"):
		slugStr := strings.TrimPrefix(rest, "skills/")
		slug, serr := kernel.NewSlug(slugStr)
		if serr != nil {
			noteMCPAudit(s.Gateway, machine, "resources/read", "invalid input")
			return gateway.RPCError(id, gateway.ErrCodeInvalidParams, "Invalid skill slug in resource URI.")
		}
		var found *catalog.Skill
		for _, sk := range enabledGlobalSkills(cat) {
			if sk.Name == slug {
				cp := sk
				found = &cp
				break
			}
		}
		if found == nil {
			noteMCPAudit(s.Gateway, machine, "resources/read", "not found")
			return gateway.RPCError(id, mcpResourceNotFoundCode, "Skill resource not found.")
		}
		root, folder, lok := store.LocateSkillFolder(s.Sources, found.Home, string(slug))
		if !lok {
			noteMCPAudit(s.Gateway, machine, "resources/read", "not found")
			return gateway.RPCError(id, mcpResourceNotFoundCode, "Skill folder is missing.")
		}
		opened, rerr := store.ReadSkillFileText(root, folder, "SKILL.md")
		if rerr != nil {
			noteMCPAudit(s.Gateway, machine, "resources/read", "read error")
			return gateway.RPCError(id, gateway.ErrCodeInternal, "Couldn't read the skill resource.")
		}
		text = opened.Text
	case strings.HasPrefix(rest, "memory/"):
		name := strings.TrimPrefix(rest, "memory/")
		if !validMemoryResourceName(name) {
			noteMCPAudit(s.Gateway, machine, "resources/read", "invalid input")
			return gateway.RPCError(id, gateway.ErrCodeInvalidParams, "Invalid memory name in resource URI.")
		}
		var page *catalog.MemoryPage
		for _, m := range cat.Memory {
			if m.InStore() && m.Name == name {
				cp := m
				page = &cp
				break
			}
		}
		if page == nil {
			noteMCPAudit(s.Gateway, machine, "resources/read", "not found")
			return gateway.RPCError(id, mcpResourceNotFoundCode, "Memory resource not found.")
		}
		raw, rerr := store.ReadSkillViewFile(s.Sources.Knowledge, ".", page.File, 1<<20)
		if rerr != nil {
			noteMCPAudit(s.Gateway, machine, "resources/read", "read error")
			return gateway.RPCError(id, gateway.ErrCodeInternal, "Couldn't read the memory resource.")
		}
		text = string(raw)
	default:
		noteMCPAudit(s.Gateway, machine, "resources/read", "not found")
		return gateway.RPCError(id, mcpResourceNotFoundCode, "Unknown Mixtape resource URI.")
	}

	noteMCPAudit(s.Gateway, machine, "resources/read", "")
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"contents": []map[string]any{{
				"uri":      uri,
				"mimeType": "text/markdown",
				"text":     text,
			}},
		},
	}
}
