//go:build unix

package app

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/n0mahd/mixtape/internal/harness"
)

// DetectedAgent matches mixtape_core::status::DetectedAgent JSON wire format.
type DetectedAgent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Marker string `json:"marker"`
	Host   bool   `json:"host"`
}

// DetectAgents returns every harness whose marker directory exists under home (agents first),
// derived directly from the canonical internal/harness layouts.
func DetectAgents(home string) []DetectedAgent {
	layouts := harness.Layouts()
	found := make([]DetectedAgent, 0, len(layouts))
	for _, l := range layouts {
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(l.Marker))); err == nil {
			found = append(found, DetectedAgent{
				ID:     l.Kind.ID(),
				Name:   l.Kind.DisplayName(),
				Marker: l.Marker,
				Host:   l.Kind.IsHost(),
			})
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		return !found[i].Host && found[j].Host
	})
	return found
}
