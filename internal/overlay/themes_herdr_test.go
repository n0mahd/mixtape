//go:build unix

package overlay

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionGuardLifecycleOwnershipAndSymlinkRefusal(t *testing.T) {
	tmp := t.TempDir()
	paths := NewPaths(tmp)

	guard, err := PublishSessionWithPID(paths, 47391, NewSecretToken("tok_abc"), 12345)
	if err != nil {
		t.Fatalf("PublishSessionWithPID: %v", err)
	}
	runDirInfo, err := os.Lstat(filepath.Dir(guard.Path()))
	if err != nil || runDirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("run dir mode = %o, err = %v", runDirInfo.Mode().Perm(), err)
	}
	fileInfo, err := os.Lstat(guard.Path())
	if err != nil || fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("session file mode = %o, err = %v", fileInfo.Mode().Perm(), err)
	}

	parsed, err := ReadSession(paths)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Version != 1 || parsed.Port != 47391 || parsed.PID != 12345 || parsed.Token.Expose() != "tok_abc" {
		t.Fatalf("unexpected parsed session: %+v", parsed)
	}
	if strings.Contains(parsed.String(), "tok_abc") || strings.Contains(guard.String(), "tok_abc") {
		t.Fatal("session String() leaked token")
	}

	// Simulate restarting replacement process taking over: old guard must NOT clobber it.
	newGuard, err := PublishSessionWithPID(paths, 47392, NewSecretToken("tok_new"), 99999)
	if err != nil {
		t.Fatal(err)
	}
	if guard.Cleanup() {
		t.Fatal("old guard must not remove replacement session")
	}
	active, err := ReadSession(paths)
	if err != nil || active.PID != 99999 || active.Token.Expose() != "tok_new" {
		t.Fatalf("replacement session clobbered: %+v, err=%v", active, err)
	}
	if !newGuard.Cleanup() {
		t.Fatal("active owner cleanup should remove session file")
	}
	if _, statErr := os.Stat(SessionPath(paths)); !os.IsNotExist(statErr) {
		t.Fatalf("expected session file deleted, got %v", statErr)
	}

	// Symlink at <state_dir>/run refused.
	tmp2 := t.TempDir()
	paths2 := NewPaths(tmp2)
	outside := filepath.Join(tmp2, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths2.StateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(paths2.StateDir(), "run")); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishSession(paths2, 47391, NewSecretToken("tok")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink refusal, got %v", err)
	}
}

func TestT3DesktopSettingsAndServiceTemplates(t *testing.T) {
	tmp := t.TempDir()
	settingsPath := filepath.Join(tmp, T3DesktopSettingsRel)
	backupPath := filepath.Join(tmp, T3DesktopSettingsBackupRel)
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	orig := "{\n  \"theme\": \"mixtape-dark\",\n  \"autoUpdate\": true\n}\n"
	if err := os.WriteFile(settingsPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := ConfigureT3Desktop(tmp, 47391, "PK_ONE")
	if err != nil || out.AlreadyConfigured || !out.BackupCreated {
		t.Fatalf("ConfigureT3Desktop = (%+v, %v)", out, err)
	}
	//nolint:gosec // G304: test reads temp file inside t.TempDir().
	bk, err := os.ReadFile(backupPath)
	if err != nil || string(bk) != orig {
		t.Fatalf("backup mismatch: %q err=%v", string(bk), err)
	}
	if !IsT3DesktopConfigured(tmp, 47391, "PK_ONE") {
		t.Fatal("expected IsT3DesktopConfigured true")
	}

	// Second call is idempotent no-op.
	out2, err := ConfigureT3Desktop(tmp, 47391, "PK_ONE")
	if err != nil || !out2.AlreadyConfigured {
		t.Fatalf("expected AlreadyConfigured, got (%+v, %v)", out2, err)
	}

	// Remove Mixtape customFrontend while keeping all other keys.
	unconf, err := UnconfigureT3Desktop(tmp, 47391, "PK_ONE")
	if err != nil || unconf.Kind != UnconfigureRemoved {
		t.Fatalf("UnconfigureT3Desktop = (%+v, %v)", unconf, err)
	}
	//nolint:gosec // G304: test reads temp file inside t.TempDir().
	afterRaw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var afterMap map[string]any
	if unmarshalErr := json.Unmarshal(afterRaw, &afterMap); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if _, hasCF := afterMap["customFrontend"]; hasCF || afterMap["theme"] != "mixtape-dark" {
		t.Fatalf("unexpected settings after unconfigure: %+v", afterMap)
	}

	// Third-party customFrontend is preserved verbatim.
	thirdParty := "{\"theme\":\"mixtape-light\",\"customFrontend\":{\"server\":\"http://127.0.0.1:5173\",\"publicKey\":\"OTHER\"}}\n"
	if writeErr := os.WriteFile(settingsPath, []byte(thirdParty), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	kept, err := UnconfigureT3Desktop(tmp, 47391, "PK_ONE")
	if err != nil || kept.Kind != UnconfigurePreservedOther || kept.OtherServer != "http://127.0.0.1:5173" {
		t.Fatalf("expected PreservedOther, got (%+v, %v)", kept, err)
	}

	// Service templates & XML escaping.
	unit := RenderSystemdUnit()
	if !strings.Contains(unit, `ExecStart="%h/.local/bin/mxtp" t3-overlay`) || !strings.Contains(unit, "ProtectSystem=strict") {
		t.Fatalf("unexpected systemd unit:\n%s", unit)
	}
	plist, err := RenderLaunchdPlist("/Users/a&b<c>")
	if err != nil || !strings.Contains(plist, "/Users/a&amp;b&lt;c&gt;/.local/bin/mxtp") {
		t.Fatalf("unexpected launchd plist: err=%v\n%s", err, plist)
	}
}

func TestThemesAndHerdrOverlayCoexistence(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	paths := NewPaths(tmp)
	env := IsolatedThemeEnv(tmp)

	// Write paired config.
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Config, []byte("hub = \"https://hub.example.ts.net\"\nmachine = \"devbox\"\n\n[t3]\noverlay = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. T3 Theme apply backs up a custom mixtape.json to replaced/ and cleans legacy split themes.
	t3ThemesDir := filepath.Join(tmp, ".t3", "userdata", "themes")
	if err := os.MkdirAll(t3ThemesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	customTheme := `{"name":"Custom Mixtape","appearance":"dark","canvas":"#000000","accent":"#ffffff","colors":{"text":"#ffffff"}}`
	if err := os.WriteFile(filepath.Join(t3ThemesDir, "mixtape.json"), []byte(customTheme), 0o600); err != nil {
		t.Fatal(err)
	}

	t3Out, err := ApplyApp(ctx, env, ThemeAppT3, ApplyOptions{Mode: ThemeModeAuto})
	if err != nil {
		t.Fatalf("ApplyApp(T3): %v", err)
	}
	if len(t3Out.FilesWritten) != 1 || !t3Out.SettingsUpdated {
		t.Fatalf("unexpected T3 apply outcome: %+v", t3Out)
	}
	// Verify backup created under paths.Replaced.
	foundBackup := false
	if walkErr := filepath.WalkDir(paths.Replaced, func(p string, d os.DirEntry, wErr error) error {
		if wErr == nil && !d.IsDir() && strings.HasSuffix(p, "mixtape.json") {
			foundBackup = true
		}
		return nil
	}); walkErr != nil {
		t.Fatal(walkErr)
	}
	if !foundBackup {
		t.Fatal("expected custom mixtape.json to be backed up under replaced/")
	}

	stThemes := CollectThemeStatus(env)
	if !stThemes.T3.Installed || !stThemes.T3.Active || stThemes.T3.Mode == nil || *stThemes.T3.Mode != "auto" {
		t.Fatalf("unexpected T3 theme status: %+v", stThemes.T3)
	}

	// 2. Apply Herdr Desktop Look BEFORE Herdr Overlay -> layout omits dangling mixtape panel.
	herdrApply, err := ApplyApp(ctx, env, ThemeAppHerdrDesktop, ApplyOptions{Mode: ThemeModeDark})
	if err != nil {
		t.Fatalf("ApplyApp(Herdr): %v", err)
	}
	if len(herdrApply.FilesWritten) != len(HerdrThemes)+len(HerdrLookFiles) {
		t.Fatalf("expected %d files written, got %d", len(HerdrThemes)+len(HerdrLookFiles), len(herdrApply.FilesWritten))
	}
	if HerdrLookHasMixtapePanel(env) {
		t.Fatal("layout must omit mixtape panel before herdr-overlay is enabled")
	}

	// 3. Enable Herdr Overlay -> wires Mixtape panel into Mixtape Look, never touches keys.json or desktop-settings.json.
	serviceStarted := 0
	enOut, err := EnableHerdrWith(paths, env, nil, func(_ string, restart bool) error {
		if restart {
			t.Fatal("unexpected restart when port unchanged")
		}
		serviceStarted++
		return nil
	})
	if err != nil {
		t.Fatalf("EnableHerdrWith: %v", err)
	}
	if serviceStarted != 1 || len(enOut.FilesWritten) != 4 || !enOut.LookUpdated {
		t.Fatalf("unexpected EnableHerdrWith outcome: %+v", enOut)
	}
	if !HerdrLookHasMixtapePanel(env) {
		t.Fatal("expected Mixtape Look panel wired after enabling Herdr overlay")
	}
	if _, statErr := os.Stat(filepath.Join(env.HerdrAppHome, "keys.json")); !os.IsNotExist(statErr) {
		t.Fatal("EnableHerdrWith must never create keys.json")
	}
	if _, statErr := os.Stat(filepath.Join(tmp, T3DesktopSettingsRel)); !os.IsNotExist(statErr) {
		t.Fatal("EnableHerdrWith must never touch desktop-settings.json")
	}

	// 4. Shared daemon coexistence: disabling T3 keeps shared service while Herdr is enabled;
	// disabling Herdr afterward stops the shared service and strips the panel from Mixtape Look.
	t3Stopped := 0
	t3Dis, err := DisableT3OverlayWith(paths, func(string) error {
		t3Stopped++
		return nil
	})
	if err != nil {
		t.Fatalf("DisableT3OverlayWith: %v", err)
	}
	if !t3Dis.KeptSharedService || t3Stopped != 0 {
		t.Fatalf("expected shared service kept while Herdr enabled: %+v stopped=%d", t3Dis, t3Stopped)
	}

	herdrStopped := 0
	herdrDis, err := DisableHerdrWith(paths, env, func(string) error {
		herdrStopped++
		return nil
	})
	if err != nil {
		t.Fatalf("DisableHerdrWith: %v", err)
	}
	if herdrDis.KeptSharedService || herdrStopped != 1 || !herdrDis.LookUpdated {
		t.Fatalf("expected shared service stopped and Look unwired: %+v stopped=%d", herdrDis, herdrStopped)
	}
	if HerdrLookHasMixtapePanel(env) {
		t.Fatal("expected Mixtape Look panel unwired after disabling Herdr overlay")
	}

	// 5. Remove both app themes cleanly.
	if _, rmErr := RemoveApp(ctx, env, ThemeAppHerdrDesktop); rmErr != nil {
		t.Fatalf("RemoveApp(Herdr): %v", rmErr)
	}
	if _, rmErr := RemoveApp(ctx, env, ThemeAppT3); rmErr != nil {
		t.Fatalf("RemoveApp(T3): %v", rmErr)
	}
	stAfter := CollectThemeStatus(env)
	if stAfter.HerdrDesktop.Installed || stAfter.T3.Installed {
		t.Fatalf("expected both themes uninstalled after remove: %+v", stAfter)
	}
}
