//go:build unix

package overlay

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// HerdrOverlayModName is the installed mod directory name under <herdr_app_home>/mods/.
const HerdrOverlayModName = "mixtape-overlay"

// HerdrOverlayFiles lists all 4 managed files inside <herdr_app_home>/mods/mixtape-overlay/.
var HerdrOverlayFiles = []NamedAsset{
	{Name: "mod.json", Content: HerdrOverlayModJSON},
	{Name: "main.js", Content: HerdrOverlayMainJS},
	{Name: "overlay-core.js", Content: OverlayCoreJS},
	{Name: "mark.svg", Content: HerdrModMarkSVG},
}

// HerdrOverlayStatus is the read-only JSON snapshot emitted by `mxtp herdr-overlay status --json`.
type HerdrOverlayStatus struct {
	HerdrDetected    bool                         `json:"herdr_detected"`
	Enabled          bool                         `json:"enabled"`
	ModInstalled     bool                         `json:"mod_installed"`
	Service          catalog.OverlayServiceStatus `json:"service"`
	ServiceInstalled bool                         `json:"service_installed"`
	Listening        bool                         `json:"listening"`
	SessionPresent   bool                         `json:"session_present"`
	Port             uint16                       `json:"port"`
	URL              string                       `json:"url"`
	LookIntegrated   bool                         `json:"look_integrated"`
}

// EnableHerdrOutcome reports what EnableHerdrWith installed and updated.
type EnableHerdrOutcome struct {
	Port         uint16
	URL          string
	FilesWritten []string
	LookUpdated  bool
}

// DisableHerdrOutcome reports what DisableHerdrWith removed and whether the shared service was kept.
type DisableHerdrOutcome struct {
	FilesRemoved      []string
	LookUpdated       bool
	KeptSharedService bool
}

func herdrOverlayModDir(env ThemeEnv) string {
	return filepath.Join(env.HerdrAppHome, "mods", HerdrOverlayModName)
}

// IsHerdrModInstalled reports whether all mods/mixtape-overlay/ files exist as regular non-symlink files.
func IsHerdrModInstalled(env ThemeEnv) bool {
	anchor := safetyAnchor(env.Home, env.HerdrAppHome)
	dir := herdrOverlayModDir(env)
	for _, f := range HerdrOverlayFiles {
		if !isRegularNonSymlinkFile(anchor, filepath.Join(dir, f.Name)) {
			return false
		}
	}
	return true
}

// IsHerdrOverlayEnabled reports whether Herdr Desktop overlay is currently enabled for paths.
func IsHerdrOverlayEnabled(paths Paths) bool {
	return IsHerdrModInstalled(ThemeEnvFromPaths(paths))
}

// CollectHerdrStatus gathers read-only Herdr Desktop overlay status for paths.
func CollectHerdrStatus(ctx context.Context, paths Paths) HerdrOverlayStatus {
	return CollectHerdrStatusWithEnv(ctx, paths, ThemeEnvFromPaths(paths))
}

// CollectHerdrStatusWithEnv gathers read-only Herdr Desktop overlay status using an explicit ThemeEnv.
func CollectHerdrStatusWithEnv(ctx context.Context, paths Paths, env ThemeEnv) HerdrOverlayStatus {
	t3Cfg, err := LoadT3Config(paths.Config)
	if err != nil {
		t3Cfg = DefaultT3Config()
	}
	port := t3Cfg.OverlayPort
	modInstalled := IsHerdrModInstalled(env)
	serviceInstalled, svcStatus := probeOverlayService(ctx, paths.Home)
	listening := isLoopbackListening(ctx, port)
	_, sessErr := ReadSession(paths)

	return HerdrOverlayStatus{
		HerdrDetected:    isHerdrDetected(env),
		Enabled:          modInstalled,
		ModInstalled:     modInstalled,
		Service:          svcStatus,
		ServiceInstalled: serviceInstalled,
		Listening:        listening,
		SessionPresent:   sessErr == nil,
		Port:             port,
		URL:              LoopbackURL(port),
		LookIntegrated:   HerdrLookHasMixtapePanel(env),
	}
}

func writeHerdrOverlayModFiles(env ThemeEnv) ([]string, error) {
	anchor := safetyAnchor(env.Home, env.HerdrAppHome)
	modsDir := filepath.Join(env.HerdrAppHome, "mods")
	targetDir := herdrOverlayModDir(env)

	for _, dir := range []string{env.HerdrAppHome, modsDir, targetDir} {
		if _, chkErr := rejectSymlinksAlong(anchor, dir, true); chkErr != nil {
			return nil, chkErr
		}
	}
	for _, f := range HerdrOverlayFiles {
		if _, chkErr := rejectSymlinksAlong(anchor, filepath.Join(targetDir, f.Name), false); chkErr != nil {
			return nil, chkErr
		}
	}

	if mkErr := os.MkdirAll(targetDir, 0o750); mkErr != nil {
		return nil, fmt.Errorf("couldn't create %s: %w", targetDir, mkErr)
	}

	filesWritten := make([]string, 0, len(HerdrOverlayFiles))
	for _, f := range HerdrOverlayFiles {
		dest := filepath.Join(targetDir, f.Name)
		if _, chkErr := rejectSymlinksAlong(anchor, dest, false); chkErr != nil {
			return nil, chkErr
		}
		if writeErr := safefs.WriteAtomicPath(dest, []byte(f.Content), 0o644); writeErr != nil {
			return nil, fmt.Errorf("couldn't write %s: %w", dest, writeErr)
		}
		filesWritten = append(filesWritten, dest)
	}
	return filesWritten, nil
}

// RefreshHerdrOverlayIfInstalled rewrites the installed Herdr overlay mod files
// (`mod.json`, `main.js`, `overlay-core.js`, `mark.svg`) when Herdr overlay is
// already enabled for paths, without touching `keys.json` or T3 Code settings.
func RefreshHerdrOverlayIfInstalled(paths Paths) (bool, error) {
	return RefreshHerdrOverlayIfInstalledWithEnv(ThemeEnvFromPaths(paths))
}

// RefreshHerdrOverlayIfInstalledWithEnv is the ThemeEnv-parameterized form of
// RefreshHerdrOverlayIfInstalled (used in tests and self-update settle hooks).
func RefreshHerdrOverlayIfInstalledWithEnv(env ThemeEnv) (bool, error) {
	if !IsHerdrModInstalled(env) {
		return false, nil
	}
	if _, err := writeHerdrOverlayModFiles(env); err != nil {
		return false, err
	}
	return true, nil
}

// EnableHerdrWith installs mods/mixtape-overlay/, wires the Mixtape panel into Mixtape Look
// if installed, ensures the persistent ML-DSA-44 overlay keypair exists, and invokes
// ensureService without touching keys.json or ~/.t3/userdata/desktop-settings.json.
func EnableHerdrWith(
	paths Paths,
	env ThemeEnv,
	explicitPort *uint16,
	ensureService func(home string, restartIfActive bool) error,
) (EnableHerdrOutcome, error) {
	if _, err := os.Lstat(paths.Config); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return EnableHerdrOutcome{}, errors.New("pair this machine with Mixtape first (mxtp pair) before turning on the Herdr Desktop overlay")
		}
		return EnableHerdrOutcome{}, fmt.Errorf("can't inspect %s: %w", paths.Config, err)
	}

	prevCfg, err := LoadT3Config(paths.Config)
	if err != nil {
		return EnableHerdrOutcome{}, err
	}
	portChanged := explicitPort != nil && *explicitPort != prevCfg.OverlayPort
	port := prevCfg.OverlayPort
	if explicitPort != nil {
		updated, updErr := UpdateT3Config(paths.Config, func(c *T3Config) {
			c.OverlayPort = *explicitPort
		})
		if updErr != nil {
			return EnableHerdrOutcome{}, updErr
		}
		port = updated.OverlayPort
	}

	filesWritten, err := writeHerdrOverlayModFiles(env)
	if err != nil {
		return EnableHerdrOutcome{}, err
	}

	lookUpdated, err := SyncHerdrLookMixtapePanel(env, true)
	if err != nil {
		return EnableHerdrOutcome{}, err
	}

	id, err := LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		return EnableHerdrOutcome{}, err
	}
	id.Zero()

	if ensureService == nil {
		ensureService = func(home string, restartIfActive bool) error {
			return EnsureSharedServiceRunning(context.Background(), home, restartIfActive)
		}
	}
	if err := ensureService(paths.Home, portChanged); err != nil {
		return EnableHerdrOutcome{}, err
	}

	return EnableHerdrOutcome{
		Port:         port,
		URL:          LoopbackURL(port),
		FilesWritten: filesWritten,
		LookUpdated:  lookUpdated,
	}, nil
}

// DisableHerdrWith removes mods/mixtape-overlay/ (including Herdr-generated typing files),
// updates Mixtape Look if present, and stops the shared local overlay service ONLY if T3 Code
// overlay is not enabled in client.toml.
func DisableHerdrWith(
	paths Paths,
	env ThemeEnv,
	stopService func(home string) error,
) (DisableHerdrOutcome, error) {
	anchor := safetyAnchor(env.Home, env.HerdrAppHome)
	modsDir := filepath.Join(env.HerdrAppHome, "mods")
	targetDir := herdrOverlayModDir(env)

	for _, dir := range []string{env.HerdrAppHome, modsDir, targetDir} {
		if _, chkErr := rejectSymlinksAlong(anchor, dir, true); chkErr != nil {
			return DisableHerdrOutcome{}, chkErr
		}
	}

	managed := make([]string, 0, len(HerdrOverlayFiles)+2)
	for _, f := range HerdrOverlayFiles {
		managed = append(managed, filepath.Join(targetDir, f.Name))
	}
	// Herdr 0.1.21 auto-generates these editor-typing files inside loaded mod folders.
	managed = append(managed,
		filepath.Join(targetDir, "gpui-kit.d.ts"),
		filepath.Join(targetDir, "jsconfig.json"),
	)
	for _, p := range managed {
		if _, chkErr := rejectSymlinksAlong(anchor, p, false); chkErr != nil {
			return DisableHerdrOutcome{}, chkErr
		}
	}

	// Update Mixtape Look FIRST so a live Herdr never sees a layout referencing a deleted mod.
	lookUpdated, err := SyncHerdrLookMixtapePanel(env, false)
	if err != nil {
		return DisableHerdrOutcome{}, err
	}

	var filesRemoved []string
	for _, p := range managed {
		exists, chkErr := rejectSymlinksAlong(anchor, p, false)
		if chkErr != nil {
			return DisableHerdrOutcome{}, chkErr
		}
		if exists {
			if rmErr := os.Remove(p); rmErr != nil {
				return DisableHerdrOutcome{}, fmt.Errorf("couldn't remove %s: %w", p, rmErr)
			}
			filesRemoved = append(filesRemoved, p)
		}
	}
	if exists, chkErr := rejectSymlinksAlong(anchor, targetDir, true); chkErr == nil && exists {
		if rmErr := os.Remove(targetDir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			_ = rmErr
		}
	}

	t3Cfg, cfgErr := LoadT3Config(paths.Config)
	keptShared := cfgErr == nil && t3Cfg.Overlay
	if !keptShared {
		if stopService == nil {
			stopService = func(home string) error {
				return StopAndRemoveService(context.Background(), home)
			}
		}
		if stopErr := stopService(paths.Home); stopErr != nil {
			return DisableHerdrOutcome{}, stopErr
		}
	}

	return DisableHerdrOutcome{
		FilesRemoved:      filesRemoved,
		LookUpdated:       lookUpdated,
		KeptSharedService: keptShared,
	}, nil
}
