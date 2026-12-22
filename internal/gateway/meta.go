//go:build unix

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultMetaProtocol = "2025-03-26"
	maxDescribePaths    = 20
	maxBatchCalls       = 10
)

// HandleMeta handles one Streamable HTTP request to `/gateway/all`.
func (g *Gateway) HandleMeta(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	token, ok := BearerToken(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Send this machine's Mixtape gateway token as a Bearer token.\n")
		return
	}
	who, authed := g.Tokens.Authenticate(token)
	if !authed {
		g.noteFull(NewCallRef(), "unknown", MetaServer, "", VerdictDenied, "unknown or revoked token", durationMsPtr(time.Since(started)), uint16Ptr(http.StatusUnauthorized))
		writePlain(w, http.StatusUnauthorized, "That gateway token is unknown or was revoked.\n")
		return
	}

	body, err := readRequestBody(r)
	if err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}

	if r.Method == http.MethodGet && len(body) == 0 {
		w.Header().Set("Allow", "POST, DELETE")
		writePlain(w, http.StatusMethodNotAllowed, "Send JSON-RPC requests with POST.\n")
		return
	}
	if r.Method == http.MethodDelete && len(body) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, DELETE")
		writePlain(w, http.StatusMethodNotAllowed, "Send POST with a JSON-RPC message, or DELETE without a body.\n")
		return
	}

	msg, rpcErr := ReadRPC(body)
	if rpcErr != nil {
		writePlain(w, http.StatusBadRequest, rpcErr.Error())
		return
	}
	if !HeadersAgree(r.Header, msg) {
		writePlain(w, http.StatusBadRequest, "Mcp-Method or Mcp-Name doesn't match the message.\n")
		return
	}
	if !msg.IsRequest() {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	answer := g.dispatchMeta(r.Context(), g.HubOrigin(), who.Machine, msg)
	writeJSON(w, http.StatusOK, answer)
}

func (g *Gateway) dispatchMeta(ctx context.Context, hubOrigin, machine string, msg *RPCMessage) map[string]any {
	params, okParams := msg.Parsed["params"].(map[string]any)
	if !okParams {
		params = nil
	}
	switch msg.Method {
	case "initialize":
		proto := defaultMetaProtocol
		if params != nil {
			if reqProto, ok := params["protocolVersion"].(string); ok {
				trimmed := strings.TrimSpace(reqProto)
				if trimmed != "" && len(trimmed) <= 32 && isASCII(trimmed) {
					proto = trimmed
				}
			}
		}
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result": map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo": map[string]any{
					"name":    "mixtape-gateway-all",
					"version": GatewayVersion,
				},
				"instructions": "Unified Mixtape MCP gateway. Call `search` to discover tools across your hub's servers, `describe` to inspect schemas, `call` to run one or more `<server>.<tool>` paths, and `resume` after owner approval.",
			},
		}
	case "server/discover":
		return RPCError(msg.ID, ErrCodeMethodNotFound, "Use initialize.")
	case "ping":
		return map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}}
	case "tools/list":
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{"tools": metaToolSchemas()},
		}
	case "tools/call":
		var args map[string]any
		if params != nil {
			if a, okArgs := params["arguments"].(map[string]any); okArgs {
				args = a
			}
		}
		if args == nil {
			args = map[string]any{}
		}
		var out any
		var err error
		switch msg.Tool {
		case "search":
			out, err = g.runMetaSearch(ctx, machine, args)
		case "describe":
			out, err = g.runMetaDescribe(ctx, machine, args)
		case "call":
			out, err = g.runMetaCall(ctx, hubOrigin, machine, args)
		case "resume":
			out, err = g.runMetaResume(ctx, hubOrigin, machine, args)
		default:
			return RPCError(
				msg.ID,
				ErrCodeInvalidParams,
				fmt.Sprintf("Unknown meta-tool %q; use search, describe, call, or resume.", CleanText(msg.Tool, 64)),
			)
		}
		if err != nil {
			return map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"content": []any{map[string]any{"type": "text", "text": err.Error()}},
					"isError": true,
				},
			}
		}
		pretty, mErr := json.MarshalIndent(out, "", "  ")
		if mErr != nil {
			pretty = []byte("{}")
		}
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result": map[string]any{
				"content":           []any{map[string]any{"type": "text", "text": string(pretty)}},
				"structuredContent": out,
				"isError":           false,
			},
		}
	default:
		return RPCError(msg.ID, ErrCodeMethodNotFound, "Unsupported method on /gateway/all.")
	}
}

func (g *Gateway) ensureCatalogWarm(ctx context.Context, machine, onlyServer string) {
	servers := g.Servers()
	names := make([]string, 0, len(servers))
	for name, s := range servers {
		if s == nil || !s.AllowsMachine(machine) {
			continue
		}
		if onlyServer != "" && name != onlyServer {
			continue
		}
		if _, cached := g.Catalog.Snapshot(name); !cached {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		g.ProbeServer(probeCtx, name)
		cancel()
	}
}

func (g *Gateway) runMetaSearch(ctx context.Context, machine string, args map[string]any) (any, error) {
	serverFilter := strings.TrimSpace(strField(args, "server"))
	query := strings.ToLower(strings.TrimSpace(strField(args, "query")))
	effectFilter := strings.TrimSpace(strField(args, "effect"))

	limit := 20
	if n, ok := jsonUint64(args["limit"]); ok {
		if n < 1 {
			limit = 1
		} else if n > 50 {
			limit = 50
		} else {
			// Bounds checked to [1, 50].
			limit = int(n)
		}
	}
	offset := 0
	if n, ok := jsonUint64(args["offset"]); ok {
		const maxInt = uint64(^uint(0) >> 1)
		if n > maxInt {
			offset = int(maxInt)
		} else {
			// Bounds checked against maxInt.
			offset = int(n)
		}
	}

	g.ensureCatalogWarm(ctx, machine, serverFilter)

	servers := g.Servers()
	cached := g.Catalog.All()
	terms := strings.Fields(query)

	serverNames := make([]string, 0, len(servers))
	for name := range servers {
		serverNames = append(serverNames, name)
	}
	slices.Sort(serverNames)

	matched := make([]ToolInfo, 0)
	for _, name := range serverNames {
		s := servers[name]
		if s == nil || !s.AllowsMachine(machine) {
			continue
		}
		if serverFilter != "" && name != serverFilter {
			continue
		}
		entry, ok := cached[name]
		if !ok {
			continue
		}
		for _, tool := range entry.Tools {
			if !s.AllowsTool(tool.Name) {
				continue
			}
			if effectFilter != "" && tool.Effect.Slug() != effectFilter {
				continue
			}
			if len(terms) > 0 {
				hay := strings.ToLower(fmt.Sprintf(
					"%s %s %s %s",
					tool.Server,
					tool.Name,
					tool.Description,
					strings.Join(tool.ParamNames(), " "),
				))
				allMatch := true
				for _, t := range terms {
					if !strings.Contains(hay, t) {
						allMatch = false
						break
					}
				}
				if !allMatch {
					continue
				}
			}
			matched = append(matched, tool)
		}
	}

	total := len(matched)
	start := min(offset, total)
	end := min(start+limit, total)
	page := matched[start:end]

	items := make([]map[string]any, 0, len(page))
	for _, t := range page {
		reqApproval := false
		if s := servers[t.Server]; s != nil {
			reqApproval = s.RequiresApproval(t.Name, t.Effect.IsDestructive())
		}
		params := t.ParamNames()
		if params == nil {
			params = []string{}
		}
		items = append(items, map[string]any{
			"path":              t.Path(),
			"server":            t.Server,
			"tool":              t.Name,
			"effect":            t.Effect.Slug(),
			"requires_approval": reqApproval,
			"description":       takeRunes(t.Description, 200),
			"params":            params,
		})
	}
	var nextOffset any
	if offset+len(items) < total {
		nextOffset = offset + len(items)
	}
	return map[string]any{
		"total":       total,
		"items":       items,
		"next_offset": nextOffset,
	}, nil
}

func (g *Gateway) runMetaDescribe(ctx context.Context, machine string, args map[string]any) (any, error) {
	paths, ok := args["paths"].([]any)
	if !ok {
		return nil, errors.New("`paths` must be an array of 1 to 20 `<server>.<tool>` strings")
	}
	if len(paths) == 0 || len(paths) > maxDescribePaths {
		return nil, fmt.Errorf("`paths` must hold 1 to %d entries", maxDescribePaths)
	}

	servers := g.Servers()
	probed := make(map[string]struct{})
	for _, raw := range paths {
		p, isStr := raw.(string)
		if !isStr {
			continue
		}
		sv, _, hasDot := strings.Cut(p, ".")
		if !hasDot {
			continue
		}
		s := servers[sv]
		if s == nil || !s.AllowsMachine(machine) {
			continue
		}
		if _, cached := g.Catalog.Snapshot(sv); cached {
			continue
		}
		if _, done := probed[sv]; done {
			continue
		}
		probed[sv] = struct{}{}
		probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		g.ProbeServer(probeCtx, sv)
		cancel()
	}

	cached := g.Catalog.All()
	found := make([]map[string]any, 0)
	missing := make([]string, 0)

	for _, raw := range paths {
		p, isStr := raw.(string)
		if !isStr {
			continue
		}
		sv, toolName, hasDot := strings.Cut(p, ".")
		if !hasDot {
			missing = append(missing, p)
			continue
		}
		s := servers[sv]
		if s == nil || !s.AllowsMachine(machine) || !s.AllowsTool(toolName) {
			missing = append(missing, p)
			continue
		}
		entry, hasEntry := cached[sv]
		if !hasEntry {
			missing = append(missing, p)
			continue
		}
		var matchedTool *ToolInfo
		for i := range entry.Tools {
			if entry.Tools[i].Name == toolName {
				matchedTool = &entry.Tools[i]
				break
			}
		}
		if matchedTool == nil {
			missing = append(missing, p)
			continue
		}
		found = append(found, map[string]any{
			"path":              matchedTool.Path(),
			"server":            matchedTool.Server,
			"tool":              matchedTool.Name,
			"description":       matchedTool.Description,
			"effect":            matchedTool.Effect.Slug(),
			"requires_approval": s.RequiresApproval(matchedTool.Name, matchedTool.Effect.IsDestructive()),
			"inputSchema":       matchedTool.InputSchema,
		})
	}
	return map[string]any{"tools": found, "missing": missing}, nil
}

type metaCallItem struct {
	path      string
	arguments any
}

func parseMetaCallItem(v any) (metaCallItem, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		return metaCallItem{}, errors.New("each call needs a `path` such as `linear.list_issues`")
	}
	path := strings.TrimSpace(strField(obj, "path"))
	if path == "" {
		return metaCallItem{}, errors.New("each call needs a `path` such as `linear.list_issues`")
	}
	var arguments any
	if a, exists := obj["arguments"]; exists && a != nil {
		arguments = a
	} else if inp, exists := obj["input"]; exists && inp != nil {
		arguments = inp
	} else {
		arguments = map[string]any{}
	}
	return metaCallItem{path: path, arguments: arguments}, nil
}

func (g *Gateway) runMetaCall(ctx context.Context, hubOrigin, machine string, args map[string]any) (any, error) {
	var list []metaCallItem
	isArrayBatch := false

	if rawCalls, exists := args["calls"]; exists && rawCalls != nil {
		switch c := rawCalls.(type) {
		case []any:
			isArrayBatch = true
			if len(c) == 0 || len(c) > maxBatchCalls {
				return nil, fmt.Errorf("`calls` must hold 1 to %d entries", maxBatchCalls)
			}
			list = make([]metaCallItem, 0, len(c))
			for _, item := range c {
				parsed, err := parseMetaCallItem(item)
				if err != nil {
					return nil, err
				}
				list = append(list, parsed)
			}
		case map[string]any:
			parsed, err := parseMetaCallItem(c)
			if err != nil {
				return nil, err
			}
			list = []metaCallItem{parsed}
		default:
			return nil, errors.New("pass `{ path: \"server.tool\", arguments: {...} }` or `{ calls: [...] }`")
		}
	} else if _, hasPath := args["path"]; hasPath {
		parsed, err := parseMetaCallItem(args)
		if err != nil {
			return nil, err
		}
		list = []metaCallItem{parsed}
	} else {
		return nil, errors.New("pass `{ path: \"server.tool\", arguments: {...} }` or `{ calls: [...] }`")
	}

	results := make([]map[string]any, len(list))
	var wg sync.WaitGroup
	for i, item := range list {
		wg.Add(1)
		go func(idx int, ci metaCallItem) {
			defer wg.Done()
			sv, tool, hasDot := strings.Cut(ci.path, ".")
			if !hasDot {
				results[idx] = map[string]any{
					"path":  ci.path,
					"ok":    false,
					"error": "Path must be `<server>.<tool>`.",
				}
				return
			}
			val, err := g.InvokeToolForMachine(ctx, machine, sv, tool, ci.arguments, hubOrigin, false)
			if err != nil {
				results[idx] = map[string]any{
					"path":  ci.path,
					"ok":    false,
					"error": err.Error(),
				}
				return
			}
			results[idx] = map[string]any{
				"path":   ci.path,
				"ok":     true,
				"result": val,
			}
		}(i, item)
	}
	wg.Wait()

	if !isArrayBatch {
		if len(results) == 0 {
			return nil, errors.New("no tool call specified")
		}
		return results[0], nil
	}
	return map[string]any{"results": results}, nil
}

func (g *Gateway) runMetaResume(ctx context.Context, hubOrigin, machine string, args map[string]any) (any, error) {
	reqID := strings.TrimSpace(strField(args, "request_id"))
	if reqID == "" {
		reqID = strings.TrimSpace(strField(args, "requestId"))
	}
	if reqID == "" {
		return nil, errors.New("pass `request_id` (an `apr_...` ID from a paused approval)")
	}
	return g.ResumeApproval(ctx, machine, reqID, hubOrigin)
}

func strField(m map[string]any, key string) string {
	v, ok := m[key].(string)
	if !ok {
		return ""
	}
	return v
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func metaToolSchemas() []map[string]any {
	return []map[string]any{
		{
			"name":        "search",
			"description": "Search available MCP tools across all Mixtape gateway servers authorized for this machine.",
			"annotations": map[string]any{"readOnlyHint": true},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":  map[string]any{"type": "string", "description": "Keywords matching server, tool name, description, or parameters."},
					"server": map[string]any{"type": "string", "description": "Limit results to one server slug."},
					"effect": map[string]any{"type": "string", "enum": []string{"read_only", "mutates", "destructive", "unknown"}},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
					"offset": map[string]any{"type": "integer", "minimum": 0},
				},
			},
		},
		{
			"name":        "describe",
			"description": "Fetch full descriptions and JSON input schemas for 1 to 20 `<server>.<tool>` paths.",
			"annotations": map[string]any{"readOnlyHint": true},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"paths": map[string]any{
						"type":     "array",
						"items":    map[string]any{"type": "string"},
						"minItems": 1,
						"maxItems": 20,
					},
				},
				"required": []string{"paths"},
			},
		},
		{
			"name":        "call",
			"description": "Invoke one `<server>.<tool>` or an array of independent calls concurrently through Mixtape's gateway.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string", "description": "Single tool path `<server>.<tool>`."},
					"arguments": map[string]any{"type": "object", "description": "Arguments for a single tool call."},
					"calls":     map[string]any{"description": "One `{ path, arguments }` object or an array of up to 10 calls to run concurrently."},
				},
			},
		},
		{
			"name":        "resume",
			"description": "Execute a tool call that paused for owner approval (`apr_...`) once approved on the hub.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"request_id": map[string]any{"type": "string", "description": "Approval ID (`apr_...`) returned when the call paused."},
				},
				"required": []string{"request_id"},
			},
		},
	}
}
