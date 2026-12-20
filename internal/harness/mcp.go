package harness

import (
	"slices"
	"strings"
)

// GatewayRef describes how an agent reaches a hub-proxied MCP server without embedding tokens.
type GatewayRef struct {
	URL         string
	TokenFile   string
	AuthFile    string
	HeadersFile string
}

// MCPEntry is one MCP server resolved for this machine.
type MCPEntry struct {
	Name    Slug
	Command string
	Args    []string
	Env     map[string]string
	Gateway *GatewayRef
}

// GatewayMCPEntry constructs a gateway-served MCPEntry.
func GatewayMCPEntry(name Slug, gateway GatewayRef) MCPEntry {
	g := gateway
	return MCPEntry{
		Name:    name,
		Gateway: &g,
	}
}

// BuiltinMixtapeMCPEntry constructs the built-in Core Mixtape MCP server entry.
func BuiltinMixtapeMCPEntry(gateway GatewayRef) MCPEntry {
	return GatewayMCPEntry(MustSlug(BuiltinServer), gateway)
}

// ReadsTokenFile reports whether kind can read a gateway token from a file on disk.
func ReadsTokenFile(kind Kind) bool {
	return kind == HarnessClaudeCode || kind == HarnessOpenCode || kind == HarnessPi
}

func shellWord(p string) string {
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// MCPRender is the outcome of rendering one harness's MCP configuration file.
type MCPRender struct {
	Change   Change
	HandMade []string
}

// Known maps server names to sets of fingerprints previously written by Mixtape.
type Known map[string]map[string]struct{}

// Fingerprint computes a canonical JSON string fingerprint for an MCPEntry.
func Fingerprint(s MCPEntry) string {
	if s.Gateway != nil {
		arr := JSONArrayVal([]*JSONValue{
			JSONStringVal("gateway"),
			JSONStringVal(s.Gateway.URL),
		})
		return arr.EncodeCompact()
	}
	args := make([]*JSONValue, len(s.Args))
	for i, a := range s.Args {
		args[i] = JSONStringVal(a)
	}
	envObj := sortedStringMapToJSON(s.Env)
	arr := JSONArrayVal([]*JSONValue{
		JSONStringVal(s.Command),
		JSONArrayVal(args),
		JSONObjectVal(envObj),
	})
	return arr.EncodeCompact()
}

func sortedStringMapToJSON(m map[string]string) *OrderedObject {
	obj := NewOrderedObject()
	if len(m) == 0 {
		return obj
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		obj.Set(k, JSONStringVal(m[k]))
	}
	return obj
}

// MCPConfig returns the home-relative MCP config path (or plugin dir for Claude Code) for kind.
func MCPConfig(kind Kind) (string, bool) {
	switch kind {
	case HarnessClaudeCode:
		return ClaudePluginDir, true
	case HarnessClaudeDesktop:
		return ClaudeDesktopMCPConfig, true
	case HarnessCodex:
		return ".codex/config.toml", true
	case HarnessOpenCode:
		return ".config/opencode/opencode.jsonc", true
	case HarnessPi:
		return ".pi/agent/mcp.json", true
	case HarnessAntigravity:
		return ".gemini/config/mcp_config.json", true
	case HarnessT3:
		return ".t3/userdata/settings.json", true
	case HarnessAmp, HarnessMuse, HarnessGrok, HarnessCursor, HarnessGemini, HarnessCopilot, HarnessKiro, HarnessHerdr:
		return "", false
	}
	return "", false
}

// RenderMCP renders one harness's MCP config file without client-side Known fingerprints.
func RenderMCP(kind Kind, current []byte, servers []MCPEntry, leave map[string]struct{}) (MCPRender, error) {
	return RenderMCPKnown(kind, current, servers, leave, nil)
}

// RenderMCPKnown renders one harness's MCP config file using known fingerprints for
// markerless or rewritten configs (Codex, T3 Code, Claude Desktop).
func RenderMCPKnown(kind Kind, current []byte, servers []MCPEntry, leave map[string]struct{}, known Known) (MCPRender, error) {
	switch kind {
	case HarnessClaudeDesktop:
		return renderClaudeDesktopMCP(current, servers, leave, known)
	case HarnessCodex:
		return renderCodexMCP(current, servers, leave, known)
	case HarnessOpenCode:
		return renderOpenCodeMCP(current, servers, leave)
	case HarnessPi, HarnessAntigravity:
		return renderJSONMCP(current, servers, leave)
	case HarnessT3:
		return renderT3MCP(current, servers, leave, known)
	case HarnessClaudeCode, HarnessAmp, HarnessMuse, HarnessGrok, HarnessCursor, HarnessGemini, HarnessCopilot, HarnessKiro, HarnessHerdr:
		return MCPRender{Change: Unchanged()}, nil
	}
	return MCPRender{Change: Unchanged()}, nil
}

// ManagedServers returns the names of Mixtape-managed servers in kind's MCP config bytes.
func ManagedServers(kind Kind, data []byte) []string {
	return ManagedServersKnown(kind, data, nil)
}

// ManagedServersKnown returns the names of Mixtape-managed servers using known fingerprints.
func ManagedServersKnown(kind Kind, data []byte, known Known) []string {
	switch kind {
	case HarnessClaudeCode:
		return claudePluginServers(data)
	case HarnessClaudeDesktop:
		return managedClaudeDesktopMCP(data, known)
	case HarnessCodex:
		return managedCodexMCPKnown(data, known)
	case HarnessOpenCode:
		return managedOpenCodeMCP(data)
	case HarnessPi, HarnessAntigravity:
		return managedJSONMCP(data)
	case HarnessT3:
		return managedT3MCP(data, known)
	case HarnessAmp, HarnessMuse, HarnessGrok, HarnessCursor, HarnessGemini, HarnessCopilot, HarnessKiro, HarnessHerdr:
		return nil
	}
	return nil
}

// OpenCodeServers returns all server names under "mcp" in an OpenCode JSON/JSONC file.
func OpenCodeServers(data []byte) []string {
	return allOpenCodeMCP(data)
}

func mcpStdioObject(s MCPEntry, withType bool) *JSONValue {
	if s.Gateway != nil {
		o := NewOrderedObject()
		if withType {
			o.Set("type", JSONStringVal("http"))
			o.Set("url", JSONStringVal(s.Gateway.URL))
			o.Set("headersHelper", JSONStringVal("cat "+shellWord(s.Gateway.HeadersFile)))
		} else {
			o.Set("url", JSONStringVal(s.Gateway.URL))
			hdrs := NewOrderedObject()
			hdrs.Set("Authorization", JSONStringVal("!cat "+shellWord(s.Gateway.AuthFile)))
			o.Set("headers", JSONObjectVal(hdrs))
		}
		return JSONObjectVal(o)
	}
	o := NewOrderedObject()
	if withType {
		o.Set("type", JSONStringVal("stdio"))
	}
	o.Set("command", JSONStringVal(s.Command))
	args := make([]*JSONValue, len(s.Args))
	for i, a := range s.Args {
		args[i] = JSONStringVal(a)
	}
	o.Set("args", JSONArrayVal(args))
	if len(s.Env) > 0 {
		o.Set("env", JSONObjectVal(sortedStringMapToJSON(s.Env)))
	}
	return JSONObjectVal(o)
}
