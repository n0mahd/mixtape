//go:build unix

package app

import (
	"os"
	"path/filepath"
	"sort"
)

// DetectedAgent matches mixtape_core::status::DetectedAgent JSON wire format.
type DetectedAgent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Marker string `json:"marker"`
	Host   bool   `json:"host"`
}

var harnessMarkers = []DetectedAgent{
	{ID: "claude-code", Name: "Claude Code", Marker: ".claude"},
	{ID: "codex", Name: "Codex", Marker: ".codex"},
	{ID: "open-code", Name: "OpenCode", Marker: ".config/opencode"},
	{ID: "pi", Name: "Pi", Marker: ".pi/agent"},
	{ID: "antigravity", Name: "Antigravity", Marker: ".gemini/antigravity"},
	{ID: "amp", Name: "Amp", Marker: ".config/amp"},
	{ID: "muse", Name: "Muse", Marker: ".muse"},
	{ID: "grok-build", Name: "Grok Build", Marker: ".grok"},
	{ID: "cursor", Name: "Cursor", Marker: ".cursor"},
	{ID: "gemini-cli", Name: "Gemini CLI", Marker: ".gemini"},
	{ID: "copilot-cli", Name: "Copilot CLI", Marker: ".copilot"},
	{ID: "kiro", Name: "Kiro", Marker: ".kiro"},
	{ID: "t3-code", Name: "T3 Code", Marker: ".t3", Host: true},
}

// DetectAgents returns every harness whose marker directory exists under home (agents first).
func DetectAgents(home string) []DetectedAgent {
	found := make([]DetectedAgent, 0)
	for _, m := range harnessMarkers {
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(m.Marker))); err == nil {
			found = append(found, m)
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		return !found[i].Host && found[j].Host
	})
	return found
}
