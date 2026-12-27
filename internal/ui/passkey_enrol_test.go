package ui_test

import (
	"path/filepath"
	"testing"
	"time"

	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/ui"
)

func TestSettingsPasskeysIncludesDesktopEnrolAction(t *testing.T) {
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if closeErr := repo.Close(); closeErr != nil {
		t.Fatalf("close repo: %v", closeErr)
	}

	const hubOrigin = "https://hub.example.test"
	stateDir := filepath.Join(root, "state")
	wr, err := hubapi.OpenWriter(hubOrigin, stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"laptop"}, wr)
	t.Cleanup(st.Close)

	snap := &hubapi.Snapshot{Catalog: sampleCatalog()}
	scr, err := ui.BuildHubScreen(ui.HubSource{
		State:    st,
		Snapshot: snap,
		NowUnix:  1700000000,
	}, "/settings", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/settings): %v", err)
	}

	var passkeysSec *coreui.Section
	for i := range scr.Sections {
		if scr.Sections[i].ID == "passkeys" {
			passkeysSec = &scr.Sections[i]
			break
		}
	}
	if passkeysSec == nil {
		t.Fatal("settings screen missing passkeys section")
	}

	var (
		hasDesktopEnrol bool
		hasBrowserAdd   bool
		hasSignOutAll   bool
	)
	for _, a := range passkeysSec.Actions {
		switch a.ID {
		case "desktop_passkey_enrol":
			hasDesktopEnrol = true
			if a.Label != "Enroll this device" {
				t.Errorf("desktop_passkey_enrol label = %q, want %q", a.Label, "Enroll this device")
			}
			if a.Kind != coreui.ActionMutate || a.Tone != coreui.ActionTonePrimary || !a.RequiresEditUnlock {
				t.Errorf("desktop_passkey_enrol = %+v, want mutate/primary/RequiresEditUnlock", a)
			}
		case "add-passkey":
			hasBrowserAdd = true
			if a.Label != "Add passkey in browser" {
				t.Errorf("add-passkey label = %q, want %q", a.Label, "Add passkey in browser")
			}
			if a.Kind != coreui.ActionOpenExternal || a.Target != hubOrigin+"/settings#passkeys" {
				t.Errorf("add-passkey = %+v, want ActionOpenExternal -> %s/settings#passkeys", a, hubOrigin)
			}
		case "signout_everywhere":
			hasSignOutAll = true
		}
	}

	if !hasDesktopEnrol {
		t.Fatalf("passkeys section missing desktop_passkey_enrol action: %+v", passkeysSec.Actions)
	}
	if !hasBrowserAdd {
		t.Fatalf("passkeys section missing add-passkey action: %+v", passkeysSec.Actions)
	}
	if !hasSignOutAll {
		t.Fatalf("passkeys section missing signout_everywhere action: %+v", passkeysSec.Actions)
	}
}
