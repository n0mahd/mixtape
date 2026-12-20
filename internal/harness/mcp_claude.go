package harness

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Claude Code plugin MCP constants.
const (
	ClaudePluginName        = "mixtape-mcp"
	ClaudePluginDir         = ".claude/skills/mixtape-mcp"
	claudePluginDescription = "MCP servers from Mixtape"
)

// ClaudePluginFiles lists the relative paths inside ClaudePluginDir in write order.
var ClaudePluginFiles = []string{".claude-plugin/plugin.json", ".mcp.json"}

// ClaudePluginKind classifies the outcome of RenderClaudePlugin.
type ClaudePluginKind int

const (
	// ClaudePluginUnchanged means the plugin files already match.
	ClaudePluginUnchanged ClaudePluginKind = iota
	// ClaudePluginWrite means one or both plugin files should be written.
	ClaudePluginWrite
	// ClaudePluginRemove means the plugin directory should be removed.
	ClaudePluginRemove
)

// ClaudePlugin is the planned state for Claude Code's Mixtape MCP plugin directory.
type ClaudePlugin struct {
	Kind     ClaudePluginKind
	Manifest []byte
	Servers  []byte
}

func parseJSONObjectOpt(data []byte) *OrderedObject {
	if len(data) == 0 {
		return nil
	}
	val, err := ParseStrictJSON(data)
	if err != nil {
		return nil
	}
	obj, ok := val.AsObject()
	if !ok {
		return nil
	}
	return obj
}

// IsMixtapePlugin reports whether manifest bytes are Mixtape's own plugin.json.
func IsMixtapePlugin(manifest []byte) bool {
	obj := parseJSONObjectOpt(manifest)
	if obj == nil {
		return false
	}
	name, okN := obj.Get("name").AsString()
	desc, okD := obj.Get("description").AsString()
	return okN && okD && name == ClaudePluginName && desc == claudePluginDescription
}

func claudePluginVersion(manifest []byte) uint64 {
	obj := parseJSONObjectOpt(manifest)
	if obj == nil {
		return 0
	}
	ver, ok := obj.Get("version").AsString()
	if !ok {
		return 0
	}
	major, _, _ := strings.Cut(ver, ".")
	n, err := strconv.ParseUint(major, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// RenderClaudePlugin computes the desired Claude Code plugin files for servers.
func RenderClaudePlugin(manifest, current []byte, servers []MCPEntry) (ClaudePlugin, error) {
	if len(servers) == 0 {
		if manifest == nil && current == nil {
			return ClaudePlugin{Kind: ClaudePluginUnchanged}, nil
		}
		return ClaudePlugin{Kind: ClaudePluginRemove}, nil
	}
	list := NewOrderedObject()
	for _, s := range servers {
		list.Set(s.Name.String(), mcpStdioObject(s, true))
	}
	root := NewOrderedObject()
	root.Set("mcpServers", JSONObjectVal(list))
	wanted := JSONObjectVal(root).EncodePrettyBytes()
	serversChange := current == nil || !bytes.Equal(current, wanted)

	version := claudePluginVersion(manifest)
	if version < 1 {
		version = 1
	}
	if serversChange && manifest != nil && version < math.MaxUint64 {
		version++
	}
	manifestObj := NewOrderedObject()
	manifestObj.Set("name", JSONStringVal(ClaudePluginName))
	manifestObj.Set("description", JSONStringVal(claudePluginDescription))
	manifestObj.Set("version", JSONStringVal(fmt.Sprintf("%d.0.0", version)))
	wantedManifest := JSONObjectVal(manifestObj).EncodePrettyBytes()
	manifestChange := manifest == nil || !bytes.Equal(manifest, wantedManifest)

	if serversChange || manifestChange {
		var outManifest, outServers []byte
		if manifestChange {
			outManifest = wantedManifest
		}
		if serversChange {
			outServers = wanted
		}
		return ClaudePlugin{
			Kind:     ClaudePluginWrite,
			Manifest: outManifest,
			Servers:  outServers,
		}, nil
	}
	return ClaudePlugin{Kind: ClaudePluginUnchanged}, nil
}

func claudePluginServers(data []byte) []string {
	obj := parseJSONObjectOpt(data)
	if obj == nil {
		return nil
	}
	servers, ok := obj.Get("mcpServers").AsObject()
	if !ok {
		return nil
	}
	return servers.Keys()
}

// ClaudeUserServers returns the set of top-level user-scope mcpServers names in ~/.claude.json.
func ClaudeUserServers(claudeJSON []byte) map[string]struct{} {
	out := make(map[string]struct{})
	for _, name := range claudePluginServers(claudeJSON) {
		out[name] = struct{}{}
	}
	return out
}
