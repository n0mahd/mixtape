package tray

import "testing"

func TestStateDedupSkipsNoOpAndDetectsEveryFieldChange(t *testing.T) {
	var d stateDedup
	base := MenuState{
		StatusText:        "Synced · Update 42",
		Tooltip:           "Mixtape — Synced · Update 42 — dev-box — hub.example.ts.net",
		HomeEnabled:       true,
		ReloadEnabled:     true,
		HubBrowserEnabled: true,
		SyncEnabled:       true,
		SyncLabel:         "Sync now",
		UpdatesLabel:      "Check for updates…",
	}

	if !d.shouldUpdate(base) {
		t.Fatal("first shouldUpdate must return true")
	}
	if d.shouldUpdate(base) {
		t.Fatal("duplicate shouldUpdate with identical MenuState must return false")
	}

	cases := []struct {
		name   string
		mutate func(*MenuState)
	}{
		{"StatusText", func(s *MenuState) { s.StatusText = "Needs attention" }},
		{"Tooltip", func(s *MenuState) { s.Tooltip = "Mixtape — Needs attention" }},
		{"HomeEnabled", func(s *MenuState) { s.HomeEnabled = false }},
		{"ReloadEnabled", func(s *MenuState) { s.ReloadEnabled = false }},
		{"HubBrowserEnabled", func(s *MenuState) { s.HubBrowserEnabled = false }},
		{"SyncEnabled", func(s *MenuState) { s.SyncEnabled = false }},
		{"SyncLabel", func(s *MenuState) { s.SyncLabel = "Syncing…" }},
		{"UpdatesLabel", func(s *MenuState) { s.UpdatesLabel = "Update available (v0.3.0)" }},
	}

	cur := base
	for _, tc := range cases {
		next := cur
		tc.mutate(&next)
		if !d.shouldUpdate(next) {
			t.Fatalf("changing %s must trigger update", tc.name)
		}
		if d.shouldUpdate(next) {
			t.Fatalf("repeating state after changing %s must be deduplicated", tc.name)
		}
		cur = next
	}
}
