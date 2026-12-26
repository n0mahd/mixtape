//go:build linux

package tray

import "testing"

func TestLinuxTrayUpdateDeduplicatesNoOpCalls(t *testing.T) {
	menu := &dbusMenuService{
		state:    DefaultMenuState(),
		revision: 1,
	}
	lt := &linuxTray{
		active: false,
		menu:   menu,
	}

	st := MenuState{
		StatusText:        "Synced · Update 12",
		Tooltip:           "Mixtape — Synced · Update 12",
		HomeEnabled:       true,
		ReloadEnabled:     true,
		HubBrowserEnabled: true,
		SyncEnabled:       true,
		SyncLabel:         "Sync now",
		UpdatesLabel:      "Check for updates…",
	}

	lt.Update(st)
	rev1, _ := menu.buildMenuRoot()
	if rev1 != 2 {
		t.Fatalf("first Update revision = %d, want 2", rev1)
	}

	// Repeating the identical MenuState must be a complete no-op.
	lt.Update(st)
	lt.Update(st)
	rev2, _ := menu.buildMenuRoot()
	if rev2 != 2 {
		t.Fatalf("repeated identical Update bumped revision to %d, want 2", rev2)
	}

	// Changing ReloadEnabled alone must propagate.
	st.ReloadEnabled = false
	lt.Update(st)
	rev3, _ := menu.buildMenuRoot()
	if rev3 != 3 {
		t.Fatalf("ReloadEnabled change revision = %d, want 3", rev3)
	}
}
