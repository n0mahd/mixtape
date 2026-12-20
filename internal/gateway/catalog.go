//go:build unix

package gateway

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
)

// ToolEffect classifies a tool's side effects from MCP tool annotations.
type ToolEffect string

const (
	// EffectReadOnly indicates readOnlyHint=true.
	EffectReadOnly ToolEffect = "read_only"
	// EffectMutates indicates readOnlyHint=false and not destructiveHint=true.
	EffectMutates ToolEffect = "mutates"
	// EffectDestructive indicates destructiveHint=true and not readOnlyHint=true.
	EffectDestructive ToolEffect = "destructive"
	// EffectUnknown indicates no conclusive side-effect annotations.
	EffectUnknown ToolEffect = "unknown"
)

// Slug returns the snake_case name of the effect.
func (e ToolEffect) Slug() string {
	return string(e)
}

// Label returns the human-readable badge text for the effect.
func (e ToolEffect) Label() string {
	switch e {
	case EffectReadOnly:
		return "Reads only"
	case EffectMutates:
		return "Makes changes"
	case EffectDestructive:
		return "Can delete"
	case EffectUnknown:
		return ""
	}
	return ""
}

// IsDestructive reports whether the tool is annotated as destructive.
func (e ToolEffect) IsDestructive() bool {
	return e == EffectDestructive
}

// ToolEffectFromJSON derives a ToolEffect from a decoded MCP tool JSON object.
func ToolEffectFromJSON(tool map[string]any) ToolEffect {
	ann, ok := tool["annotations"].(map[string]any)
	if !ok {
		return EffectUnknown
	}
	readOnly, hasRO := ann["readOnlyHint"].(bool)
	destructive, hasDest := ann["destructiveHint"].(bool)
	if hasRO && readOnly {
		return EffectReadOnly
	}
	if hasDest && destructive {
		return EffectDestructive
	}
	if hasRO && !readOnly {
		return EffectMutates
	}
	return EffectUnknown
}

// ToolInfo holds one discovered MCP tool definition.
type ToolInfo struct {
	Server      string     `json:"server"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	InputSchema any        `json:"input_schema"`
	Effect      ToolEffect `json:"effect"`
}

// Path returns the `<server>.<tool>` identifier used by /gateway/all.
func (t ToolInfo) Path() string {
	return t.Server + "." + t.Name
}

// ParamNames returns sorted parameter names from inputSchema.properties,
// appending `*` to required parameters.
func (t ToolInfo) ParamNames() []string {
	schema, ok := t.InputSchema.(map[string]any)
	if !ok {
		return nil
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}
	reqSet := make(map[string]struct{})
	if reqArr, ok := schema["required"].([]any); ok {
		for _, item := range reqArr {
			if name, isStr := item.(string); isStr {
				reqSet[name] = struct{}{}
			}
		}
	}
	names := make([]string, 0, len(props))
	for k := range props {
		if _, req := reqSet[k]; req {
			names = append(names, k+"*")
		} else {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return names
}

// HealthStatus represents the most recent observed health of a gateway server.
type HealthStatus string

const (
	// HealthUnknown means the server has not been probed yet.
	HealthUnknown HealthStatus = "unknown"
	// HealthHealthy means initialize + tools/list succeeded.
	HealthHealthy HealthStatus = "healthy"
	// HealthAuthFailed means the upstream rejected credentials (HTTP 401/403).
	HealthAuthFailed HealthStatus = "auth_failed"
	// HealthMissingKey means the referenced keystore secret is not set.
	HealthMissingKey HealthStatus = "missing_key"
	// HealthOAuthNeeded means OAuth2 sign-in or reconnection is needed.
	HealthOAuthNeeded HealthStatus = "oauth_needed"
	// HealthUnreachable means the server could not be contacted or timed out.
	HealthUnreachable HealthStatus = "unreachable"
)

// Slug returns the snake_case health status identifier.
func (h HealthStatus) Slug() string {
	return string(h)
}

// Label returns the human-readable status label.
func (h HealthStatus) Label() string {
	switch h {
	case HealthUnknown:
		return "Not checked"
	case HealthHealthy:
		return "Healthy"
	case HealthAuthFailed:
		return "Auth failed"
	case HealthMissingKey:
		return "Secret missing"
	case HealthOAuthNeeded:
		return "Sign in needed"
	case HealthUnreachable:
		return "Unreachable"
	}
	return "Not checked"
}

// ServerHealth records the last probe or passive observation for a server.
type ServerHealth struct {
	Status    HealthStatus `json:"status"`
	CheckedAt uint64       `json:"checked_at"`
	ToolCount int          `json:"tool_count"`
	Error     string       `json:"error,omitempty"`
}

// CachedServer holds one server's cached health and discovered tools.
type CachedServer struct {
	Health ServerHealth
	Tools  []ToolInfo
}

// CatalogCache caches discovered MCP tools and health status per server.
type CatalogCache struct {
	mu      sync.RWMutex
	servers map[string]CachedServer
}

// NewCatalogCache creates an empty CatalogCache.
func NewCatalogCache() *CatalogCache {
	return &CatalogCache{
		servers: make(map[string]CachedServer),
	}
}

// RecordFromBody extracts tools from a JSON or SSE tools/list response body.
func (c *CatalogCache) RecordFromBody(server string, body []byte, sse bool, allowed func(string) bool) int {
	val, ok := ExtractJSONFromBody(body, sse)
	if !ok {
		return 0
	}
	return c.RecordFromValue(server, val, allowed)
}

// RecordFromValue extracts tools from a decoded JSON-RPC tools/list object.
func (c *CatalogCache) RecordFromValue(server string, msg map[string]any, allowed func(string) bool) int {
	result, ok := msg["result"].(map[string]any)
	if !ok {
		return 0
	}
	arr, ok := result["tools"].([]any)
	if !ok {
		return 0
	}
	tools := make([]ToolInfo, 0, len(arr))
	for _, raw := range arr {
		tObj, isObj := raw.(map[string]any)
		if !isObj {
			continue
		}
		name, isStr := tObj["name"].(string)
		if !isStr || !allowed(name) {
			continue
		}
		desc, okDesc := tObj["description"].(string)
		if !okDesc {
			desc = ""
		}
		inputSchema := tObj["inputSchema"]
		if inputSchema == nil {
			inputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tools = append(tools, ToolInfo{
			Server:      server,
			Name:        name,
			Description: desc,
			InputSchema: inputSchema,
			Effect:      ToolEffectFromJSON(tObj),
		})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.servers == nil {
		c.servers = make(map[string]CachedServer)
	}
	c.servers[server] = CachedServer{
		Tools: tools,
		Health: ServerHealth{
			Status:    HealthHealthy,
			CheckedAt: nowUnix(),
			ToolCount: len(tools),
		},
	}
	return len(tools)
}

// RecordHealth updates a server's health status while preserving cached tools.
func (c *CatalogCache) RecordHealth(server string, status HealthStatus, errMsg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.servers == nil {
		c.servers = make(map[string]CachedServer)
	}
	entry := c.servers[server]
	entry.Health = ServerHealth{
		Status:    status,
		CheckedAt: nowUnix(),
		ToolCount: len(entry.Tools),
		Error:     errMsg,
	}
	c.servers[server] = entry
}

// Prune removes cached entries for servers no longer in activeServers.
func (c *CatalogCache) Prune(activeServers map[string]struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.servers {
		if _, ok := activeServers[k]; !ok {
			delete(c.servers, k)
		}
	}
}

// Snapshot returns a copy of one server's cached catalog entry.
func (c *CatalogCache) Snapshot(server string) (CachedServer, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.servers[server]
	if !ok {
		return CachedServer{}, false
	}
	entry.Tools = slices.Clone(entry.Tools)
	return entry, true
}

// All returns a snapshot map of all cached servers.
func (c *CatalogCache) All() map[string]CachedServer {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]CachedServer, len(c.servers))
	maps.Copy(out, c.servers)
	for k, v := range out {
		v.Tools = slices.Clone(v.Tools)
		out[k] = v
	}
	return out
}

// ToolEffect looks up the cached side-effect annotation for server/tool.
func (c *CatalogCache) ToolEffect(server, tool string) ToolEffect {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.servers[server]
	if !ok {
		return EffectUnknown
	}
	for _, t := range entry.Tools {
		if t.Name == tool {
			return t.Effect
		}
	}
	return EffectUnknown
}

// ExtractJSONFromBody parses the first JSON-RPC result or error object from a
// plain JSON or SSE payload.
func ExtractJSONFromBody(body []byte, sse bool) (map[string]any, bool) {
	if !sse {
		var v map[string]any
		if err := json.Unmarshal(body, &v); err != nil || v == nil {
			return nil, false
		}
		return v, true
	}
	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	for _, event := range strings.Split(text, "\n\n") {
		var dataLines []string
		for _, line := range strings.Split(event, "\n") {
			if d, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimPrefix(d, " "))
			}
		}
		if len(dataLines) == 0 {
			continue
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(strings.Join(dataLines, "\n")), &v); err == nil && v != nil {
			_, hasRes := v["result"]
			_, hasErr := v["error"]
			if hasRes || hasErr {
				return v, true
			}
		}
	}
	return nil, false
}
