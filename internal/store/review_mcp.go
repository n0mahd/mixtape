package store

import (
	"fmt"
	"sort"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// MCPChange describes one added, changed, or removed MCP server in mcp.toml during a
// pre-send update review.
type MCPChange struct {
	Name    string
	Action  string // "added", "changed", "removed"
	Kind    string // "local", "hub", "remote", "unparsed"
	Summary string
	Diff    []DiffLine
}

// ReviewMCPChanges compares oldMCP and newMCP contents of mcp.toml and returns
// structured per-server diffs, masking any secret-looking values.
func ReviewMCPChanges(oldMCP, newMCP string) []MCPChange {
	oldParsed := ParseMCP(oldMCP)
	newParsed := ParseMCP(newMCP)

	oldSummaries := indexMCPSummaries(oldParsed)
	newSummaries := indexMCPSummaries(newParsed)

	allNames := make(map[string]struct{})
	for k := range oldSummaries {
		allNames[k] = struct{}{}
	}
	for k := range newSummaries {
		allNames[k] = struct{}{}
	}

	var out []MCPChange
	if oldParsed.GatewayMode != newParsed.GatewayMode {
		out = append(out, MCPChange{
			Name:    "gateway",
			Action:  "changed",
			Kind:    "gateway",
			Summary: fmt.Sprintf("Gateway mode changed from %s to %s", oldParsed.GatewayMode, newParsed.GatewayMode),
		})
	}

	for _, name := range sortedKeys(allNames) {
		oldEntry, hasOld := oldSummaries[name]
		newEntry, hasNew := newSummaries[name]
		switch {
		case !hasOld && hasNew:
			out = append(out, MCPChange{
				Name:    name,
				Action:  "added",
				Kind:    newEntry.kind,
				Summary: newEntry.summary,
				Diff:    LineDiff("", newEntry.canonical),
			})
		case hasOld && !hasNew:
			out = append(out, MCPChange{
				Name:    name,
				Action:  "removed",
				Kind:    oldEntry.kind,
				Summary: oldEntry.summary,
				Diff:    LineDiff(oldEntry.canonical, ""),
			})
		case oldEntry.canonical != newEntry.canonical:
			out = append(out, MCPChange{
				Name:    name,
				Action:  "changed",
				Kind:    newEntry.kind,
				Summary: newEntry.summary,
				Diff:    LineDiff(oldEntry.canonical, newEntry.canonical),
			})
		}
	}

	for _, unp := range newParsed.Unparsed {
		name := unp.Server
		if name == "" {
			name = "mcp.toml"
		}
		out = append(out, MCPChange{
			Name:    name,
			Action:  "changed",
			Kind:    "unparsed",
			Summary: Escaped(unp.Reason),
		})
	}
	return out
}

type mcpSummary struct {
	kind      string
	summary   string
	canonical string
}

func indexMCPSummaries(list MCPList) map[string]mcpSummary {
	out := make(map[string]mcpSummary)
	for _, s := range list.Servers {
		maskedArgs := secret.MaskArgs(s.Args)
		cmd := strings.TrimSpace(s.Command + " " + strings.Join(maskedArgs, " "))
		var b strings.Builder
		b.WriteString("kind = local\n")
		b.WriteString("command = " + Escaped(s.Command) + "\n")
		if len(maskedArgs) > 0 {
			b.WriteString("args = " + Escaped(strings.Join(maskedArgs, " ")) + "\n")
		}
		envKeys := sortedKeysStringMap(s.Env)
		for _, k := range envKeys {
			v := s.Env[k]
			if secret.InEnv(k, v) || secret.LooksLikeSecret(v) {
				v = secret.Hidden
			}
			b.WriteString("env." + k + " = " + Escaped(v) + "\n")
		}
		out[s.Name.String()] = mcpSummary{
			kind:      "local",
			summary:   "Runs " + Quoted(cmd),
			canonical: b.String(),
		}
	}
	for _, g := range list.Gateway {
		var b strings.Builder
		var kindStr, summary string
		switch kv := g.Kind.(type) {
		case catalog.GatewayHub:
			kindStr = "hub"
			maskedArgs := secret.MaskArgs(kv.Args)
			cmd := strings.TrimSpace(kv.Command + " " + strings.Join(maskedArgs, " "))
			summary = "Hub server " + Quoted(cmd)
			b.WriteString("kind = hub\n")
			b.WriteString("command = " + Escaped(kv.Command) + "\n")
			if len(maskedArgs) > 0 {
				b.WriteString("args = " + Escaped(strings.Join(maskedArgs, " ")) + "\n")
			}
			if kv.Network {
				b.WriteString("network = true\n")
			}
			envKeys := make([]string, 0, len(kv.Env))
			for k := range kv.Env {
				envKeys = append(envKeys, k)
			}
			sort.Strings(envKeys)
			for _, k := range envKeys {
				switch ev := kv.Env[k].(type) {
				case catalog.EnvPlain:
					b.WriteString("env." + k + " = " + Escaped(ev.Value) + "\n")
				case catalog.EnvSecret:
					b.WriteString("env." + k + " = {secret:" + ev.KeyName + "}\n")
				}
			}
		case catalog.GatewayRemote:
			kindStr = "remote"
			redacted := catalog.RedactMCPURL(kv.URL)
			shownURL := kv.URL
			if redacted.URL != nil {
				shownURL = *redacted.URL
			}
			summary = "Remote " + Quoted(shownURL)
			b.WriteString("kind = remote\n")
			b.WriteString("url = " + Escaped(shownURL) + "\n")
			if kv.Key != nil {
				b.WriteString("key = " + *kv.Key + "\n")
			}
			if kv.OAuth != nil {
				b.WriteString("auth = oauth\n")
			}
		}
		out[g.Name.String()] = mcpSummary{
			kind:      kindStr,
			summary:   summary,
			canonical: b.String(),
		}
	}
	return out
}

func sortedKeysStringMap(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
