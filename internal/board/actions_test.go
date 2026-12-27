//go:build unix

package board

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
)

func makeExecFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // G306: test helper executable script inside t.TempDir().
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho ok\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func makeRegularFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func isolateHostT3Bins(t *testing.T) {
	t.Helper()
	origSys := defaultSystemT3Bins
	origBundles := defaultPlatformAppBundlesFn
	defaultSystemT3Bins = nil
	defaultPlatformAppBundlesFn = func(string) []string { return nil }
	t.Cleanup(func() {
		defaultSystemT3Bins = origSys
		defaultPlatformAppBundlesFn = origBundles
	})
}

func TestFindT3BinaryPrecedence(t *testing.T) {
	t.Run("tier1_explicit_t3_bin_beats_all_discovered_tiers", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		explicitBin := filepath.Join(home, "override", "t3")
		vServer := filepath.Join(t3Dir, "runtime", "versions", "0.10.0", "t3")
		makeExecFile(t, explicitBin)
		makeExecFile(t, vServer)
		makeRegularFile(t, filepath.Join(t3Dir, "userdata", "server-runtime.json"), `{"serverVersion":"0.10.0"}`, 0o600)

		got, err := resolveT3Binary(ActionRunnerConfig{Home: home, T3Bin: explicitBin})
		if err != nil {
			t.Fatalf("resolveT3Binary failed: %v", err)
		}
		if got != explicitBin {
			t.Fatalf("got %q, want explicit T3Bin %q", got, explicitBin)
		}
	})

	t.Run("tier2_server_runtime_beats_all_lower_tiers", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		pathDir := filepath.Join(home, "custom-path")
		sysBin := filepath.Join(home, "sys", "t3")
		appBundle := filepath.Join(home, "app", "t3")

		vServer := filepath.Join(t3Dir, "runtime", "versions", "0.10.0", "t3")
		vActive := filepath.Join(t3Dir, "runtime", "versions", "0.11.0", "t3")
		vNewest := filepath.Join(t3Dir, "runtime", "versions", "0.12.0", "t3")
		launcher := filepath.Join(home, "launchers", "t3")
		localBin := filepath.Join(home, ".local", "bin", "t3")
		pathBin := filepath.Join(pathDir, "t3")
		bunBin := filepath.Join(home, ".bun", "bin", "t3")
		desktopShim := filepath.Join(t3Dir, "bin", "t3")

		for _, p := range []string{vServer, vActive, vNewest, launcher, localBin, pathBin, sysBin, bunBin, desktopShim, appBundle} {
			makeExecFile(t, p)
		}
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "versions", "0.12.0", ".install-complete"), "", 0o600)
		makeRegularFile(t, filepath.Join(t3Dir, "userdata", "server-runtime.json"), `{"serverVersion":"0.10.0"}`, 0o600)
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "service-state.json"), `{"activeVersion":"0.11.0"}`, 0o600)
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "launchers"), launcher+"\n", 0o600)

		t.Setenv("PATH", pathDir)
		got := findT3BinaryWith(home, "", []string{sysBin}, []string{appBundle})
		if got != vServer {
			t.Fatalf("got %q, want server-runtime binary %q", got, vServer)
		}
	})

	t.Run("tier3_service_state_beats_newest_versions_and_below", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		vActive := filepath.Join(t3Dir, "runtime", "versions", "0.11.0", "t3")
		vNewest := filepath.Join(t3Dir, "runtime", "versions", "0.12.0", "t3")
		localBin := filepath.Join(home, ".local", "bin", "t3")
		desktopShim := filepath.Join(t3Dir, "bin", "t3")

		for _, p := range []string{vActive, vNewest, localBin, desktopShim} {
			makeExecFile(t, p)
		}
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "versions", "0.12.0", ".install-complete"), "", 0o600)
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "service-state.json"), `{"activeVersion":"0.11.0"}`, 0o600)

		t.Setenv("PATH", "")
		got := findT3BinaryWith(home, "", nil, nil)
		if got != vActive {
			t.Fatalf("got %q, want service-state binary %q", got, vActive)
		}
	})

	t.Run("tier4_newest_version_prefers_install_complete_then_modtime_then_name", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		vIncompleteNew := filepath.Join(t3Dir, "runtime", "versions", "0.99.0", "t3")
		vCompleteOld := filepath.Join(t3Dir, "runtime", "versions", "0.10.0", "t3")
		vCompleteA := filepath.Join(t3Dir, "runtime", "versions", "0.12.0", "t3")
		vCompleteB := filepath.Join(t3Dir, "runtime", "versions", "0.12.1", "t3")

		for _, p := range []string{vIncompleteNew, vCompleteOld, vCompleteA, vCompleteB} {
			makeExecFile(t, p)
		}
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "versions", "0.10.0", ".install-complete"), "", 0o600)
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "versions", "0.12.0", ".install-complete"), "", 0o600)
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "versions", "0.12.1", ".install-complete"), "", 0o600)

		now := time.Now().Truncate(time.Second)
		if err := os.Chtimes(vCompleteOld, now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		// Tie modtime between 0.12.0 and 0.12.1; 0.12.1 must win by version name desc.
		tieTime := now.Add(-1 * time.Hour)
		if err := os.Chtimes(vCompleteA, tieTime, tieTime); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(vCompleteB, tieTime, tieTime); err != nil {
			t.Fatal(err)
		}
		// Incomplete 0.99.0 is newer, but complete versions must be preferred.
		if err := os.Chtimes(vIncompleteNew, now, now); err != nil {
			t.Fatal(err)
		}

		t.Setenv("PATH", "")
		got := findT3BinaryWith(home, "", nil, nil)
		if got != vCompleteB {
			t.Fatalf("got %q, want newest complete version %q", got, vCompleteB)
		}

		// If 0.12.0 has a strictly newer modtime than 0.12.1, modtime wins.
		newerTime := now.Add(-10 * time.Minute)
		if err := os.Chtimes(vCompleteA, newerTime, newerTime); err != nil {
			t.Fatal(err)
		}
		got = findT3BinaryWith(home, "", nil, nil)
		if got != vCompleteA {
			t.Fatalf("got %q, want newer modtime complete version %q", got, vCompleteA)
		}
	})

	t.Run("tier5_launchers_beats_local_bin_and_skips_desktop_shim_for_native", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		launcher := filepath.Join(home, "custom-launcher", "t3")
		localBin := filepath.Join(home, ".local", "bin", "t3")
		desktopShim := filepath.Join(t3Dir, "bin", "t3")

		for _, p := range []string{launcher, localBin, desktopShim} {
			makeExecFile(t, p)
		}
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "launchers"), "\n  \n"+desktopShim+"\n"+launcher+"\n", 0o600)

		t.Setenv("PATH", "")
		got := findT3BinaryWith(home, "", nil, nil)
		if got != launcher {
			t.Fatalf("got %q, want launcher %q", got, launcher)
		}
	})

	t.Run("tier6_local_bin_beats_path_and_desktop_shim", func(t *testing.T) {
		home := t.TempDir()
		pathDir := filepath.Join(home, "path-bin")
		localBin := filepath.Join(home, ".local", "bin", "t3")
		pathBin := filepath.Join(pathDir, "t3")
		desktopShim := filepath.Join(home, ".t3", "bin", "t3")

		for _, p := range []string{localBin, pathBin, desktopShim} {
			makeExecFile(t, p)
		}
		t.Setenv("PATH", pathDir)
		got := findT3BinaryWith(home, "", nil, nil)
		if got != localBin {
			t.Fatalf("got %q, want ~/.local/bin/t3 %q", got, localBin)
		}
	})

	t.Run("tier7_path_skips_desktop_shim_and_extra_bin_dirs_beat_desktop_shim", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		desktopShim := filepath.Join(t3Dir, "bin", "t3")
		sysBin := filepath.Join(home, "homebrew", "bin", "t3")
		bunBin := filepath.Join(home, ".bun", "bin", "t3")
		voltaBin := filepath.Join(home, ".volta", "bin", "t3")

		for _, p := range []string{desktopShim, sysBin, bunBin, voltaBin} {
			makeExecFile(t, p)
		}
		// Even when ~/.t3/bin is first on PATH (as in systemd/launchd), native system/user bins win.
		t.Setenv("PATH", filepath.Join(t3Dir, "bin"))
		got := findT3BinaryWith(home, "", []string{sysBin}, nil)
		if got != sysBin {
			t.Fatalf("got %q, want system bin %q", got, sysBin)
		}

		// Without system bin, user tool bin dir (.bun/bin/t3) still beats desktop shim.
		got = findT3BinaryWith(home, "", nil, nil)
		if got != bunBin {
			t.Fatalf("got %q, want bun bin %q", got, bunBin)
		}

		// Remove bun bin -> falls through to volta bin before desktop shim.
		if err := os.Remove(bunBin); err != nil {
			t.Fatal(err)
		}
		got = findT3BinaryWith(home, "", nil, nil)
		if got != voltaBin {
			t.Fatalf("got %q, want volta bin %q", got, voltaBin)
		}
	})

	t.Run("tier8_desktop_shim_works_out_of_the_box_and_beats_app_bundle", func(t *testing.T) {
		home := t.TempDir()
		desktopShim := filepath.Join(home, ".t3", "bin", "t3")
		appBundle := filepath.Join(home, "app", "t3")
		makeExecFile(t, desktopShim)
		makeExecFile(t, appBundle)

		t.Setenv("PATH", "")
		got := findT3BinaryWith(home, "", nil, []string{appBundle})
		if got != desktopShim {
			t.Fatalf("got %q, want desktop shim %q", got, desktopShim)
		}
	})

	t.Run("tier9_platform_app_bundle_fallback_and_candidates", func(t *testing.T) {
		home := t.TempDir()
		appBundle := filepath.Join(home, "bundle", "t3")
		makeExecFile(t, appBundle)

		t.Setenv("PATH", "")
		got := findT3BinaryWith(home, "", nil, []string{appBundle})
		if got != appBundle {
			t.Fatalf("got %q, want app bundle %q", got, appBundle)
		}

		darwinCands := platformAppBundleCandidates("darwin", "/Users/alice")
		if len(darwinCands) != 4 ||
			darwinCands[0] != "/Applications/T3 Code.app/Contents/Resources/bin/t3" ||
			darwinCands[3] != "/Users/alice/Applications/T3 Code (Nightly).app/Contents/Resources/bin/t3" {
			t.Fatalf("unexpected darwin app bundle candidates: %v", darwinCands)
		}
		linuxCands := platformAppBundleCandidates("linux", "/home/alice")
		if len(linuxCands) != 2 ||
			linuxCands[0] != "/opt/T3 Code/resources/bin/t3" ||
			linuxCands[1] != "/opt/T3 Code (Nightly)/resources/bin/t3" {
			t.Fatalf("unexpected linux app bundle candidates: %v", linuxCands)
		}
	})

	t.Run("custom_base_dir_precedes_default_t3_dir", func(t *testing.T) {
		home := t.TempDir()
		customBase := filepath.Join(home, "custom-t3")
		customBin := filepath.Join(customBase, "runtime", "versions", "0.20.0", "t3")
		defaultBin := filepath.Join(home, ".t3", "runtime", "versions", "0.19.0", "t3")
		makeExecFile(t, customBin)
		makeExecFile(t, defaultBin)
		makeRegularFile(t, filepath.Join(customBase, "userdata", "server-runtime.json"), `{"serverVersion":"0.20.0"}`, 0o600)
		makeRegularFile(t, filepath.Join(home, ".t3", "userdata", "server-runtime.json"), `{"serverVersion":"0.19.0"}`, 0o600)

		t.Setenv("PATH", "")
		got := findT3BinaryWith(home, customBase, nil, nil)
		if got != customBin {
			t.Fatalf("got %q, want custom baseDir binary %q", got, customBin)
		}
		// Deduplication when baseDir == ~/.t3.
		dirs := candidateT3Dirs(home, filepath.Join(home, ".t3"))
		if len(dirs) != 1 {
			t.Fatalf("expected deduplicated t3 dirs, got %v", dirs)
		}
	})
}

func TestFindT3BinarySecurityHardening(t *testing.T) {
	t.Run("rejects_version_path_traversal_and_invalid_chars", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		evilBin := filepath.Join(t3Dir, "runtime", "t3")
		makeExecFile(t, evilBin)

		badVersions := []string{
			"..",
			"../t3",
			"../..",
			"a/b",
			`a\b`,
			".hidden",
			"1.0..2",
			"1.0\x00evil",
			"1.0 bad",
		}
		for _, v := range badVersions {
			if isValidRuntimeVersion(v) {
				t.Fatalf("expected version %q to be rejected", v)
			}
			makeRegularFile(t, filepath.Join(t3Dir, "userdata", "server-runtime.json"), `{"serverVersion":"`+strings.ReplaceAll(v, `\`, `\\`)+`"}`, 0o600)
			makeRegularFile(t, filepath.Join(t3Dir, "runtime", "service-state.json"), `{"activeVersion":"`+strings.ReplaceAll(v, `\`, `\\`)+`"}`, 0o600)
			t.Setenv("PATH", "")
			if got := findT3BinaryWith(home, "", nil, nil); got != "" {
				t.Fatalf("version %q unexpectedly resolved to %q", v, got)
			}
		}
	})

	t.Run("rejects_symlinked_metadata_and_version_dirs", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		realBin := filepath.Join(t3Dir, "runtime", "versions", "0.15.0", "t3")
		makeExecFile(t, realBin)

		// Symlinked server-runtime.json must be refused.
		outsideJSON := filepath.Join(home, "outside-server-runtime.json")
		makeRegularFile(t, outsideJSON, `{"serverVersion":"0.15.0"}`, 0o600)
		if err := os.MkdirAll(filepath.Join(t3Dir, "userdata"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideJSON, filepath.Join(t3Dir, "userdata", "server-runtime.json")); err != nil {
			t.Fatal(err)
		}
		if got := findServerRuntimeBinary(t3Dir); got != "" {
			t.Fatalf("expected symlinked server-runtime.json to be refused, got %q", got)
		}

		// Symlinked service-state.json must be refused.
		outsideState := filepath.Join(home, "outside-service-state.json")
		makeRegularFile(t, outsideState, `{"activeVersion":"0.15.0"}`, 0o600)
		if err := os.Symlink(outsideState, filepath.Join(t3Dir, "runtime", "service-state.json")); err != nil {
			t.Fatal(err)
		}
		if got := findActiveRuntimeBinary(t3Dir); got != "" {
			t.Fatalf("expected symlinked service-state.json to be refused, got %q", got)
		}

		// Symlinked runtime/launchers must be refused.
		outsideLaunchers := filepath.Join(home, "outside-launchers")
		makeRegularFile(t, outsideLaunchers, realBin+"\n", 0o600)
		if err := os.Symlink(outsideLaunchers, filepath.Join(t3Dir, "runtime", "launchers")); err != nil {
			t.Fatal(err)
		}
		if got := findLaunchersBinary(t3Dir, home, ""); got != "" {
			t.Fatalf("expected symlinked runtime/launchers to be refused, got %q", got)
		}

		// Symlinked version directory must be refused.
		outsideVerDir := filepath.Join(home, "outside-ver")
		makeExecFile(t, filepath.Join(outsideVerDir, "t3"))
		if err := os.Symlink(outsideVerDir, filepath.Join(t3Dir, "runtime", "versions", "0.99.9")); err != nil {
			t.Fatal(err)
		}
		if got := runtimeVersionBinary(t3Dir, "0.99.9"); got != "" {
			t.Fatalf("expected symlinked version dir to be refused, got %q", got)
		}
	})

	t.Run("accepts_legitimate_symlinked_local_bin_t3", func(t *testing.T) {
		home := t.TempDir()
		targetBin := filepath.Join(home, "opt", "t3-real")
		makeExecFile(t, targetBin)
		localBin := filepath.Join(home, ".local", "bin", "t3")
		if err := os.MkdirAll(filepath.Dir(localBin), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(targetBin, localBin); err != nil {
			t.Fatal(err)
		}

		t.Setenv("PATH", "")
		got := findT3BinaryWith(home, "", nil, nil)
		if got != localBin {
			t.Fatalf("got %q, want legitimate symlinked ~/.local/bin/t3 %q", got, localBin)
		}
	})

	t.Run("rejects_relative_and_control_char_home_dir", func(t *testing.T) {
		for _, badHome := range []string{"", ".", "./home", "relative/home", "/home/a\x00b", "/home/a\nb", "/home/a\tb"} {
			if isCleanHomeDir(badHome) {
				t.Fatalf("expected isCleanHomeDir(%q) == false", badHome)
			}
			if dirs := candidateT3Dirs(badHome, ""); len(dirs) != 0 {
				t.Fatalf("candidateT3Dirs(%q) = %v, want empty", badHome, dirs)
			}
		}
		if !isCleanHomeDir("/home/tester") {
			t.Fatal("expected absolute clean home dir to be accepted")
		}

		// Ensure relative home="." never injects .local/bin or .t3/bin into PATH or discovery.
		env := augmentSubprocessEnv([]string{"PATH=/usr/bin"}, ".")
		var gotPath string
		for _, entry := range env {
			if v, ok := strings.CutPrefix(entry, "PATH="); ok {
				gotPath = v
			}
		}
		parts := filepath.SplitList(gotPath)
		for _, forbidden := range []string{".local/bin", ".t3/bin", "./.local/bin", "./.t3/bin"} {
			if slices.Contains(parts, forbidden) {
				t.Fatalf("relative home injected %q into PATH: %v", forbidden, parts)
			}
		}

		tmp := t.TempDir()
		makeExecFile(t, filepath.Join(tmp, ".local", "bin", "t3"))
		makeExecFile(t, filepath.Join(tmp, ".t3", "bin", "t3"))
		t.Chdir(tmp)
		t.Setenv("PATH", "")
		if got := findT3BinaryWith(".", "", nil, nil); got != "" {
			t.Fatalf("relative home=\".\" unexpectedly discovered %q", got)
		}
	})

	t.Run("rejects_oversized_metadata_file", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")
		makeExecFile(t, filepath.Join(t3Dir, "runtime", "versions", "0.15.0", "t3"))
		huge := `{"serverVersion":"0.15.0","pad":"` + strings.Repeat("a", int(maxT3MetadataBytes)+1024) + `"}`
		makeRegularFile(t, filepath.Join(t3Dir, "userdata", "server-runtime.json"), huge, 0o600)
		if got := findServerRuntimeBinary(t3Dir); got != "" {
			t.Fatalf("expected oversized server-runtime.json to be refused, got %q", got)
		}
	})

	t.Run("rejects_unsafe_launchers_non_executable_and_directories", func(t *testing.T) {
		home := t.TempDir()
		t3Dir := filepath.Join(home, ".t3")

		// Non-executable file and directory named t3.
		nonExec := filepath.Join(home, "non-exec", "t3")
		makeRegularFile(t, nonExec, "#!/bin/sh\n", 0o600)
		dirNamedT3 := filepath.Join(home, "dir-t3", "t3")
		if err := os.MkdirAll(dirNamedT3, 0o700); err != nil {
			t.Fatal(err)
		}
		validLauncher := filepath.Join(home, "valid", "t3")
		makeExecFile(t, validLauncher)

		launchersContent := strings.Join([]string{
			"relative/path/t3",
			filepath.Join(home, "valid", "..", "valid", "t3"),
			validLauncher + "\x00extra",
			validLauncher + "\x1b[31m",
			nonExec,
			dirNamedT3,
			validLauncher,
		}, "\n") + "\n"
		makeRegularFile(t, filepath.Join(t3Dir, "runtime", "launchers"), launchersContent, 0o600)

		t.Setenv("PATH", "")
		got := findT3BinaryWith(home, "", nil, nil)
		if got != validLauncher {
			t.Fatalf("got %q, want valid launcher %q", got, validLauncher)
		}

		// Non-executable ~/.local/bin/t3 and directory ~/.t3/bin/t3 are rejected.
		home2 := t.TempDir()
		makeRegularFile(t, filepath.Join(home2, ".local", "bin", "t3"), "#!/bin/sh\n", 0o600)
		if err := os.MkdirAll(filepath.Join(home2, ".t3", "bin", "t3"), 0o750); err != nil {
			t.Fatal(err)
		}
		if got2 := findT3BinaryWith(home2, "", nil, nil); got2 != "" {
			t.Fatalf("expected non-exec and dir candidates to be rejected, got %q", got2)
		}
	})
}

func TestAugmentSubprocessEnvAndExecutionPATH(t *testing.T) {
	home := "/home/tester"
	base := []string{"FOO=bar", "PATH=/usr/local/bin:/usr/bin/"}
	origCopy := slices.Clone(base)

	got := augmentSubprocessEnv(base, home)
	if !slices.Equal(base, origCopy) {
		t.Fatalf("augmentSubprocessEnv mutated input slice: got %v, want %v", base, origCopy)
	}

	var gotPath string
	for _, entry := range got {
		if v, ok := strings.CutPrefix(entry, "PATH="); ok {
			gotPath = v
		}
	}
	parts := filepath.SplitList(gotPath)
	wantOrder := []string{
		"/usr/local/bin",
		"/usr/bin/",
		"/home/tester/.local/bin",
		"/home/tester/.t3/bin",
		"/opt/homebrew/bin",
		"/bin",
	}
	if !slices.Equal(parts, wantOrder) {
		t.Fatalf("augmented PATH mismatch:\ngot:  %v\nwant: %v", parts, wantOrder)
	}

	// Missing PATH entry gets added cleanly.
	noPath := augmentSubprocessEnv([]string{"HOME=/home/tester"}, home)
	var addedPath string
	for _, entry := range noPath {
		if v, ok := strings.CutPrefix(entry, "PATH="); ok {
			addedPath = v
		}
	}
	wantAdded := []string{
		"/home/tester/.local/bin",
		"/home/tester/.t3/bin",
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
	}
	if !slices.Equal(filepath.SplitList(addedPath), wantAdded) {
		t.Fatalf("missing PATH augmentation mismatch:\ngot:  %v\nwant: %v", filepath.SplitList(addedPath), wantAdded)
	}

	extractSinglePath := func(t *testing.T, env []string) string {
		t.Helper()
		var vals []string
		for _, entry := range env {
			if v, ok := strings.CutPrefix(entry, "PATH="); ok {
				vals = append(vals, v)
			}
		}
		if len(vals) != 1 {
			t.Fatalf("expected exactly 1 PATH= entry, got %d (%v) in env %v", len(vals), vals, env)
		}
		return vals[0]
	}

	// Empty PATH="" yields only canonical absolute entries with zero empty segments.
	emptyPathEnv := augmentSubprocessEnv([]string{"FOO=1", "PATH="}, home)
	emptyPathVal := extractSinglePath(t, emptyPathEnv)
	if strings.HasPrefix(emptyPathVal, ":") || strings.HasSuffix(emptyPathVal, ":") || strings.Contains(emptyPathVal, "::") {
		t.Fatalf("empty PATH produced unsafe colon padding: %q", emptyPathVal)
	}
	if !slices.Equal(filepath.SplitList(emptyPathVal), wantAdded) {
		t.Fatalf("empty PATH mismatch:\ngot:  %v\nwant: %v", filepath.SplitList(emptyPathVal), wantAdded)
	}

	// Colon-padded and double-colon PATH strips all empty (POSIX CWD) segments.
	paddedEnv := augmentSubprocessEnv([]string{"PATH=:/usr/bin::/bin:"}, home)
	paddedVal := extractSinglePath(t, paddedEnv)
	if strings.HasPrefix(paddedVal, ":") || strings.HasSuffix(paddedVal, ":") || strings.Contains(paddedVal, "::") {
		t.Fatalf("colon-padded PATH retained empty segments: %q", paddedVal)
	}
	paddedParts := filepath.SplitList(paddedVal)
	for _, seg := range paddedParts {
		if seg == "" {
			t.Fatalf("colon-padded PATH retained empty segment in %v", paddedParts)
		}
	}
	wantPadded := []string{
		"/usr/bin",
		"/bin",
		"/home/tester/.local/bin",
		"/home/tester/.t3/bin",
		"/opt/homebrew/bin",
		"/usr/local/bin",
	}
	if !slices.Equal(paddedParts, wantPadded) {
		t.Fatalf("colon-padded PATH mismatch:\ngot:  %v\nwant: %v", paddedParts, wantPadded)
	}

	// Duplicate PATH= entries collapse to a single PATH= using the cleaned last value and preserving other vars.
	dupEnv := augmentSubprocessEnv([]string{"PATH=/bad:", "FOO=1", "PATH=/usr/bin"}, home)
	if !slices.Contains(dupEnv, "FOO=1") {
		t.Fatalf("duplicate PATH augmentation dropped FOO=1: %v", dupEnv)
	}
	dupPathVal := extractSinglePath(t, dupEnv)
	wantDup := []string{
		"/usr/bin",
		"/home/tester/.local/bin",
		"/home/tester/.t3/bin",
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/bin",
	}
	if !slices.Equal(filepath.SplitList(dupPathVal), wantDup) {
		t.Fatalf("duplicate PATH mismatch:\ngot:  %v\nwant: %v", filepath.SplitList(dupPathVal), wantDup)
	}

	// End-to-end ExecuteBoardAction passes augmented PATH to child without mutating parent PATH.
	tmp := t.TempDir()
	pathLog := filepath.Join(tmp, "child-path.txt")
	fakeT3 := filepath.Join(tmp, "fake-t3")
	script := "#!/bin/sh\nprintf '%s' \"$PATH\" > " + pathLog + "\necho '{\"message\":\"ok\"}'\n"
	//nolint:gosec // G306: test helper executable script inside t.TempDir().
	if err := os.WriteFile(fakeT3, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin")
	res, err := ExecuteBoardAction(context.Background(), ActionRunnerConfig{
		Home:  tmp,
		T3Bin: fakeT3,
	}, "act-path", coreboard.Action{
		Value: coreboard.ActionResumeWorkflow{RunID: "run-1"},
	})
	if err != nil || !res.OK {
		t.Fatalf("ExecuteBoardAction failed: res=%+v err=%v", res, err)
	}
	if os.Getenv("PATH") != "/usr/bin" {
		t.Fatalf("parent PATH was mutated to %q", os.Getenv("PATH"))
	}
	//nolint:gosec // G304: test reads temp file inside t.TempDir().
	childPathBytes, err := os.ReadFile(pathLog)
	if err != nil {
		t.Fatal(err)
	}
	childParts := filepath.SplitList(string(childPathBytes))
	for _, reqDir := range []string{
		filepath.Join(tmp, ".local", "bin"),
		filepath.Join(tmp, ".t3", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
	} {
		if !slices.Contains(childParts, reqDir) {
			t.Fatalf("expected child PATH %v to contain %q", childParts, reqDir)
		}
	}
}

func TestEffectiveActionTimeoutDesktopShimHeadroom(t *testing.T) {
	home := "/home/tester"
	cfg := DefaultActionRunnerConfig(home)
	if cfg.Timeout != 0 {
		t.Fatalf("DefaultActionRunnerConfig should leave Timeout unset (0) for auto headroom, got %v", cfg.Timeout)
	}

	nativeBin := filepath.Join(home, ".t3", "runtime", "versions", "0.12.0", "t3")
	if got := effectiveActionTimeout(cfg, nativeBin); got != DefaultActionTimeout {
		t.Fatalf("native binary timeout = %v, want %v", got, DefaultActionTimeout)
	}

	shimBin := filepath.Join(home, ".t3", "bin", "t3")
	if !isDesktopShimPath(shimBin) {
		t.Fatalf("expected %q to be detected as desktop shim", shimBin)
	}
	if got := effectiveActionTimeout(cfg, shimBin); got != DesktopShimActionTimeout {
		t.Fatalf("desktop shim timeout = %v, want %v", got, DesktopShimActionTimeout)
	}

	customCfg := ActionRunnerConfig{Home: home, BaseDir: "/custom/t3-nightly"}
	customShim := "/custom/t3-nightly/bin/t3"
	if got := effectiveActionTimeout(customCfg, customShim); got != DesktopShimActionTimeout {
		t.Fatalf("custom baseDir shim timeout = %v, want %v", got, DesktopShimActionTimeout)
	}

	explicitCfg := ActionRunnerConfig{Home: home, Timeout: 5 * time.Second}
	if got := effectiveActionTimeout(explicitCfg, shimBin); got != 5*time.Second {
		t.Fatalf("explicit timeout override = %v, want 5s", got)
	}
}

func TestResolveT3BinaryMachineNamedUnavailableError(t *testing.T) {
	isolateHostT3Bins(t)
	t.Setenv("PATH", "")
	tmp := t.TempDir()

	// Named machine error.
	_, err := ExecuteBoardAction(context.Background(), ActionRunnerConfig{
		Home:        tmp,
		MachineName: "work-laptop",
	}, "act-1", coreboard.Action{
		Value: coreboard.ActionResumeWorkflow{RunID: "run-1"},
	})
	var actErr *ActionError
	if !errors.As(err, &actErr) || actErr.Kind != ActionErrUnavailable {
		t.Fatalf("expected ActionErrUnavailable, got %v", err)
	}
	wantNamed := "Couldn't find T3 Code's CLI on work-laptop. Open T3 Code once on work-laptop (or install the t3 CLI) and try again."
	if actErr.Message != wantNamed {
		t.Fatalf("named error mismatch:\ngot:  %q\nwant: %q", actErr.Message, wantNamed)
	}

	// Unnamed machine error.
	_, err = ExecuteBoardAction(context.Background(), ActionRunnerConfig{
		Home: tmp,
	}, "act-2", coreboard.Action{
		Value: coreboard.ActionResumeWorkflow{RunID: "run-1"},
	})
	if !errors.As(err, &actErr) || actErr.Kind != ActionErrUnavailable {
		t.Fatalf("expected ActionErrUnavailable, got %v", err)
	}
	wantUnnamed := "Couldn't find T3 Code's CLI on this machine. Open T3 Code once (or install the t3 CLI) and try again."
	if actErr.Message != wantUnnamed {
		t.Fatalf("unnamed error mismatch:\ngot:  %q\nwant: %q", actErr.Message, wantUnnamed)
	}
}
