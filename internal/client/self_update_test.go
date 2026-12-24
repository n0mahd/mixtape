package client

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/n0mahd/mixtape/internal/overlay"
)

func TestSettleUpdateRefreshesInstalledHerdrOverlayWithoutTouchingForeignConfigs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HERDR_APP_HOME", "")
	t.Setenv("MIXTAPE_SKIP_SERVICE_RESTART", "1")

	layout := NewUpdateLayout(home)
	if err := os.MkdirAll(filepath.Dir(layout.State), 0o700); err != nil {
		t.Fatal(err)
	}

	// Pre-populate Herdr overlay mod files with stale content + foreign keys.json + T3 desktop-settings.json.
	herdrHome := filepath.Join(home, ".config", "herdr-app")
	modDir := filepath.Join(herdrHome, "mods", overlay.HerdrOverlayModName)
	if err := os.MkdirAll(modDir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, f := range overlay.HerdrOverlayFiles {
		if err := os.WriteFile(filepath.Join(modDir, f.Name), []byte("stale-"+f.Name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keysPath := filepath.Join(herdrHome, "keys.json")
	keysOrig := `{"custom_key":"keep-me"}`
	if err := os.WriteFile(keysPath, []byte(keysOrig), 0o600); err != nil {
		t.Fatal(err)
	}
	t3Dir := filepath.Join(home, ".t3", "userdata")
	if err := os.MkdirAll(t3Dir, 0o750); err != nil {
		t.Fatal(err)
	}
	t3SettingsPath := filepath.Join(t3Dir, "desktop-settings.json")
	t3Orig := `{"customFrontend":"http://127.0.0.1:47391"}`
	if err := os.WriteFile(t3SettingsPath, []byte(t3Orig), 0o600); err != nil {
		t.Fatal(err)
	}

	settledCalled := false
	settleUpdate(layout, UpdateState{
		FromSHA256:   "aaaa",
		TargetSHA256: "bbbb",
		Status:       UpdatePending,
	}, func() {
		settledCalled = true
	})

	if !settledCalled {
		t.Fatalf("expected onSettled callback to run")
	}
	for _, f := range overlay.HerdrOverlayFiles {
		got, err := os.ReadFile(filepath.Join(modDir, f.Name)) // #nosec G304 -- test temp dir path
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		if string(got) != f.Content {
			t.Errorf("expected %s to be refreshed to latest embedded content", f.Name)
		}
	}
	gotKeys, err := os.ReadFile(keysPath) // #nosec G304 -- test temp dir path
	if err != nil || string(gotKeys) != keysOrig {
		t.Fatalf("keys.json must remain untouched, got %q (%v)", string(gotKeys), err)
	}
	gotT3, err := os.ReadFile(t3SettingsPath) // #nosec G304 -- test temp dir path
	if err != nil || string(gotT3) != t3Orig {
		t.Fatalf("desktop-settings.json must remain untouched, got %q (%v)", string(gotT3), err)
	}
}
