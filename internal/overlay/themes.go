//go:build unix

package overlay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Theme slugs and layout constants matching crates/mixtape-client/src/themes.rs and builtin_t3.rs.
const (
	HerdrLightSlug         = "mixtape-light"
	HerdrDarkSlug          = "mixtape-dark"
	HerdrLayoutName        = "mixtape"
	HerdrDefaultLayoutName = "main"
	BuiltinT3DualSlug      = "mixtape"

	herdrLiveTimeout       = 2 * time.Second
	maxSettingsBytes int64 = 4 * 1024 * 1024
)

// NamedAsset pairs a relative filename or slug with embedded file content.
type NamedAsset struct {
	Name    string
	Content string
}

// BuiltinT3Themes lists all built-in T3 Code themes installed by Mixtape.
var BuiltinT3Themes = []NamedAsset{
	{Name: BuiltinT3DualSlug, Content: BuiltinT3DualThemeJSON},
}

// LegacyT3SplitThemes lists retired split built-in T3 Code theme slugs and their exact SHA-256 digests.
var LegacyT3SplitThemes = []NamedAsset{
	{Name: "mixtape-light", Content: "b3a5e1c5f5da09242e24b677405b889ebfc572dc53ccd5b3fa2a93197bc8f737"},
	{Name: "mixtape-dark", Content: "8aca4f7df663bf6df8c88b320d82f33a98ea3ad59ee4a3f61552ab6bb4789fd9"},
}

// HerdrThemes lists built-in Herdr Desktop theme JSON files.
var HerdrThemes = []NamedAsset{
	{Name: HerdrLightSlug, Content: HerdrLightThemeJSON},
	{Name: HerdrDarkSlug, Content: HerdrDarkThemeJSON},
}

// HerdrLookFiles lists all built-in Herdr Desktop Look files relative to ~/.config/herdr-app/.
var HerdrLookFiles = []NamedAsset{
	{Name: "mods/mixtape/mod.json", Content: HerdrModManifestJSON},
	{Name: "mods/mixtape/main.js", Content: HerdrModMainJS},
	{Name: "mods/mixtape/kit.js", Content: HerdrModKitJS},
	{Name: "mods/mixtape/sidebar.js", Content: HerdrModSidebarJS},
	{Name: "mods/mixtape/side.js", Content: HerdrModSideJS},
	{Name: "mods/mixtape/tabs.js", Content: HerdrModTabsJS},
	{Name: "mods/mixtape/pane.js", Content: HerdrModPaneJS},
	{Name: "mods/mixtape/mark.svg", Content: HerdrModMarkSVG},
	{Name: "mods/mixtape/preview.svg", Content: HerdrModPreviewSVG},
	{Name: "layouts/mixtape.json", Content: HerdrLayoutJSON},
}

// IsLegacyT3SplitSlug reports whether slug is a retired split built-in T3 Code theme slug.
func IsLegacyT3SplitSlug(slug string) bool {
	for _, entry := range LegacyT3SplitThemes {
		if entry.Name == slug {
			return true
		}
	}
	return false
}

// LegacyT3SplitSHAForFilename returns the known SHA-256 hex digest if filename is <legacy-slug>.json.
func LegacyT3SplitSHAForFilename(filename string) (string, bool) {
	slug, ok := strings.CutSuffix(filename, ".json")
	if !ok {
		return "", false
	}
	for _, entry := range LegacyT3SplitThemes {
		if entry.Name == slug {
			return entry.Content, true
		}
	}
	return "", false
}

// ThemeApp identifies an external host app supported by `mxtp themes`.
type ThemeApp string

const (
	// ThemeAppHerdrDesktop is Herdr Desktop (`herdr-desktop`).
	ThemeAppHerdrDesktop ThemeApp = "herdr-desktop"
	// ThemeAppT3 is T3 Code (`t3`).
	ThemeAppT3 ThemeApp = "t3"
)

// ParseThemeApp parses a CLI app identifier (`herdr-desktop` or `t3`).
func ParseThemeApp(raw string) (ThemeApp, error) {
	switch raw {
	case string(ThemeAppHerdrDesktop):
		return ThemeAppHerdrDesktop, nil
	case string(ThemeAppT3):
		return ThemeAppT3, nil
	default:
		return "", fmt.Errorf("unknown app %q: expected `herdr-desktop` or `t3`", raw)
	}
}

// ThemeMode selects light, dark, or system-auto appearance for `mxtp themes apply`.
type ThemeMode string

const (
	// ThemeModeAuto follows OS light/dark mode.
	ThemeModeAuto ThemeMode = "auto"
	// ThemeModeLight activates light mode.
	ThemeModeLight ThemeMode = "light"
	// ThemeModeDark activates dark mode.
	ThemeModeDark ThemeMode = "dark"
)

// ParseThemeMode parses a CLI --mode flag (`auto`, `light`, or `dark`).
func ParseThemeMode(raw string) (ThemeMode, error) {
	switch raw {
	case string(ThemeModeAuto):
		return ThemeModeAuto, nil
	case string(ThemeModeLight):
		return ThemeModeLight, nil
	case string(ThemeModeDark):
		return ThemeModeDark, nil
	default:
		return "", fmt.Errorf("unknown mode %q: expected `auto`, `light`, or `dark`", raw)
	}
}

// ApplyOptions configures ApplyApp.
type ApplyOptions struct {
	Mode        ThemeMode
	InstallOnly bool
}

// ApplyOutcome summarizes what ApplyApp wrote and updated.
type ApplyOutcome struct {
	App             ThemeApp
	Mode            ThemeMode
	InstallOnly     bool
	FilesWritten    []string
	SettingsUpdated bool
	LiveNotified    bool
}

// RemoveOutcome summarizes what RemoveApp removed and updated.
type RemoveOutcome struct {
	App             ThemeApp
	FilesRemoved    []string
	SettingsUpdated bool
}

// ThemeEnv holds resolved filesystem locations for theme and Herdr overlay operations.
type ThemeEnv struct {
	Home          string
	HerdrAppHome  string
	T3Home        string
	PathDirs      []string
	MacOSAppPaths []string
	ManagedRoots  []string
}

// ThemeEnvFromPaths resolves paths from paths and process env vars (only when paths.Home == $HOME).
func ThemeEnvFromPaths(paths Paths) ThemeEnv {
	sameHome := os.Getenv("HOME") == paths.Home
	envAbs := func(key string) string {
		if !sameHome {
			return ""
		}
		v := os.Getenv(key)
		if v != "" && filepath.IsAbs(v) {
			return v
		}
		return ""
	}

	herdrHome := envAbs("HERDR_APP_HOME")
	if herdrHome == "" {
		cfgHome := envAbs("XDG_CONFIG_HOME")
		if cfgHome == "" {
			cfgHome = filepath.Join(paths.Home, ".config")
		}
		herdrHome = filepath.Join(cfgHome, "herdr-app")
	}
	t3Home := envAbs("T3CODE_HOME")
	if t3Home == "" {
		t3Home = filepath.Join(paths.Home, ".t3")
	}

	pathDirs := []string{filepath.Join(paths.Home, ".local", "bin")}
	if sameHome {
		if p := os.Getenv("PATH"); p != "" {
			for _, d := range filepath.SplitList(p) {
				if d != "" && !slices.Contains(pathDirs, d) {
					pathDirs = append(pathDirs, d)
				}
			}
		}
	}

	var macApps []string
	if runtime.GOOS == "darwin" {
		if sameHome {
			macApps = append(macApps, "/Applications/Herdr.app")
		}
		macApps = append(macApps, filepath.Join(paths.Home, "Applications", "Herdr.app"))
	}

	return ThemeEnv{
		Home:          paths.Home,
		HerdrAppHome:  herdrHome,
		T3Home:        t3Home,
		PathDirs:      pathDirs,
		MacOSAppPaths: macApps,
		ManagedRoots:  []string{paths.Sources, paths.BuiltinT3Themes},
	}
}

// IsolatedThemeEnv returns a ThemeEnv rooted strictly under home without reading process env vars.
func IsolatedThemeEnv(home string) ThemeEnv {
	paths := NewPaths(home)
	return ThemeEnv{
		Home:         home,
		HerdrAppHome: filepath.Join(home, ".config", "herdr-app"),
		T3Home:       filepath.Join(home, ".t3"),
		PathDirs:     []string{filepath.Join(home, ".local", "bin")},
		ManagedRoots: []string{paths.Sources, paths.BuiltinT3Themes},
	}
}

func (e ThemeEnv) t3Userdata() string {
	return filepath.Join(e.T3Home, "userdata")
}

// CollectThemeStatus gathers strictly read-only Mixtape theme status for Herdr Desktop and T3 Code.
func CollectThemeStatus(env ThemeEnv) catalog.AppThemesStatus {
	return catalog.AppThemesStatus{
		HerdrDesktop: herdrThemeStatus(env),
		T3:           t3ThemeStatus(env),
	}
}

func findHerdrBinary(env ThemeEnv) string {
	for _, dir := range env.PathDirs {
		cand := filepath.Join(dir, "herdr-app")
		if isExecutableFile(cand) {
			return cand
		}
	}
	return ""
}

func isHerdrDetected(env ThemeEnv) bool {
	if _, err := os.Stat(env.HerdrAppHome); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(env.Home, ".local", "share", "herdr-app")); err == nil {
		return true
	}
	if findHerdrBinary(env) != "" {
		return true
	}
	for _, app := range env.MacOSAppPaths {
		if _, err := os.Stat(app); err == nil {
			return true
		}
	}
	return false
}

func isT3ThemeDetected(env ThemeEnv) bool {
	if _, err := os.Stat(env.t3Userdata()); err == nil {
		return true
	}
	_, err := os.Stat(env.T3Home)
	return err == nil
}

// RenderHerdrLayoutJSON renders layouts/mixtape.json, optionally omitting the "mixtape"
// (mods/mixtape-overlay) child from panel-body when mods/mixtape-overlay/ is not installed.
func RenderHerdrLayoutJSON(includeMixtapePanel bool) string {
	if includeMixtapePanel {
		return HerdrLayoutJSON
	}
	var root any
	if err := json.Unmarshal([]byte(HerdrLayoutJSON), &root); err != nil {
		return HerdrLayoutJSON
	}
	stripPanelChild(root, "panel-body", "mixtape")
	rendered, err := marshalPrettyJSON(root)
	if err != nil {
		return HerdrLayoutJSON
	}
	return string(rendered)
}

func stripPanelChild(node any, stackID, childID string) {
	obj, ok := node.(map[string]any)
	if !ok {
		return
	}
	children, okArr := obj["children"].([]any)
	if !okArr {
		return
	}
	if obj["id"] == stackID {
		filtered := make([]any, 0, len(children))
		for _, c := range children {
			if cm, okCM := c.(map[string]any); okCM && cm["id"] == childID {
				continue
			}
			filtered = append(filtered, c)
		}
		obj["children"] = filtered
		return
	}
	for _, c := range children {
		stripPanelChild(c, stackID, childID)
	}
}

func layoutHasPanelChild(node any, stackID, childID string) bool {
	obj, ok := node.(map[string]any)
	if !ok {
		return false
	}
	children, okArr := obj["children"].([]any)
	if !okArr {
		return false
	}
	if obj["id"] == stackID {
		for _, c := range children {
			if cm, okCM := c.(map[string]any); okCM && cm["id"] == childID {
				return true
			}
		}
		return false
	}
	for _, c := range children {
		if layoutHasPanelChild(c, stackID, childID) {
			return true
		}
	}
	return false
}

// HerdrLookHasMixtapePanel reports whether an installed Mixtape Look layouts/mixtape.json
// includes the docked "mixtape" panel child (read-only, symlink-safe).
func HerdrLookHasMixtapePanel(env ThemeEnv) bool {
	anchor := safetyAnchor(env.Home, env.HerdrAppHome)
	layoutPath := filepath.Join(env.HerdrAppHome, "layouts", HerdrLayoutName+".json")
	obj, ok := readSettingsObjectRO(anchor, layoutPath)
	if !ok {
		return false
	}
	return layoutHasPanelChild(obj, "panel-body", "mixtape")
}

// SyncHerdrLookMixtapePanel updates an already-installed Mixtape Look layouts/mixtape.json
// to include or remove the docked "mixtape" panel child. Never creates Mixtape Look if absent.
func SyncHerdrLookMixtapePanel(env ThemeEnv, includeMixtapePanel bool) (bool, error) {
	anchor := safetyAnchor(env.Home, env.HerdrAppHome)
	layoutPath := filepath.Join(env.HerdrAppHome, "layouts", HerdrLayoutName+".json")
	exists, err := rejectSymlinksAlong(anchor, layoutPath, false)
	if err != nil || !exists {
		return false, err
	}
	next := RenderHerdrLayoutJSON(includeMixtapePanel)
	if cur, readErr := safefs.ReadBoundedRegular(layoutPath, maxSettingsBytes); readErr == nil && bytes.Equal(cur, []byte(next)) {
		return false, nil
	}
	if _, err := rejectSymlinksAlong(anchor, layoutPath, false); err != nil {
		return false, err
	}
	if err := safefs.WriteAtomicPath(layoutPath, []byte(next), 0o644); err != nil {
		return false, fmt.Errorf("couldn't write %s: %w", layoutPath, err)
	}
	return true, nil
}

type installEntry struct {
	dest    string
	content string
}

func herdrInstallEntries(env ThemeEnv) []installEntry {
	out := make([]installEntry, 0, len(HerdrThemes)+len(HerdrLookFiles))
	themesDir := filepath.Join(env.HerdrAppHome, "themes")
	for _, t := range HerdrThemes {
		out = append(out, installEntry{
			dest:    filepath.Join(themesDir, t.Name+".json"),
			content: t.Content,
		})
	}
	for _, f := range HerdrLookFiles {
		out = append(out, installEntry{
			dest:    filepath.Join(env.HerdrAppHome, filepath.FromSlash(f.Name)),
			content: f.Content,
		})
	}
	return out
}

func herdrThemeStatus(env ThemeEnv) catalog.AppThemeStatus {
	anchor := safetyAnchor(env.Home, env.HerdrAppHome)
	installed := true
	for _, e := range herdrInstallEntries(env) {
		if !isRegularNonSymlinkFile(anchor, e.dest) {
			installed = false
			break
		}
	}

	sharedPath := filepath.Join(env.HerdrAppHome, "shared.json")
	layoutOK := false
	exists, err := rejectSymlinksAlong(anchor, sharedPath, false)
	switch {
	case err != nil:
		layoutOK = false
	case !exists:
		layoutOK = true
	default:
		if m, ok := readSettingsObjectRO(anchor, sharedPath); ok {
			val, hasLayout := m["layout"]
			if !hasLayout {
				layoutOK = true
			} else if s, okStr := val.(string); okStr && s == HerdrLayoutName {
				layoutOK = true
			}
		}
	}

	settings, _ := readSettingsObjectRO(anchor, filepath.Join(env.HerdrAppHome, "settings.json"))
	active := false
	var mode *string
	if installed && layoutOK && settings != nil {
		switch tv := settings["theme"].(type) {
		case map[string]any:
			if tv["light"] == HerdrLightSlug && tv["dark"] == HerdrDarkSlug {
				m := "auto"
				if app, okApp := settings["appearance"].(string); okApp && (app == "light" || app == "dark") {
					m = app
				}
				active = true
				mode = &m
			}
		case string:
			switch tv {
			case HerdrLightSlug:
				m := "light"
				active = true
				mode = &m
			case HerdrDarkSlug:
				m := "dark"
				active = true
				mode = &m
			}
		}
	}

	return catalog.AppThemeStatus{
		Detected:  isHerdrDetected(env),
		Installed: installed,
		Active:    active,
		Mode:      mode,
	}
}

func t3ThemeStatus(env ThemeEnv) catalog.AppThemeStatus {
	anchor := safetyAnchor(env.Home, env.T3Home)
	userdata := env.t3Userdata()
	themesDir := filepath.Join(userdata, "themes")
	installed := true
	for _, t := range BuiltinT3Themes {
		if !isRegularNonSymlinkFile(anchor, filepath.Join(themesDir, t.Name+".json")) {
			installed = false
			break
		}
	}

	settings, _ := readSettingsObjectRO(anchor, filepath.Join(userdata, "settings.json"))
	defaultTheme := ""
	defaultAppearance := ""
	if settings != nil {
		if v, okV := settings["defaultTheme"].(string); okV {
			defaultTheme = v
		}
		if v, okV := settings["defaultAppearance"].(string); okV {
			defaultAppearance = v
		}
	}

	active := false
	var mode *string
	switch {
	case defaultTheme == BuiltinT3DualSlug && installed:
		m := "auto"
		if defaultAppearance == "light" || defaultAppearance == "dark" {
			m = defaultAppearance
		}
		active = true
		mode = &m
	case IsLegacyT3SplitSlug(defaultTheme) && isRegularNonSymlinkFile(anchor, filepath.Join(themesDir, defaultTheme+".json")):
		m := "dark"
		if defaultTheme == "mixtape-light" {
			m = "light"
		}
		active = true
		mode = &m
	}

	return catalog.AppThemeStatus{
		Detected:  isT3ThemeDetected(env),
		Installed: installed,
		Active:    active,
		Mode:      mode,
	}
}

// ApplyApp installs (and unless opts.InstallOnly, activates) Mixtape themes for app.
func ApplyApp(ctx context.Context, env ThemeEnv, app ThemeApp, opts ApplyOptions) (ApplyOutcome, error) {
	if opts.Mode == "" {
		opts.Mode = ThemeModeAuto
	}
	switch app {
	case ThemeAppHerdrDesktop:
		return applyHerdr(ctx, env, opts)
	case ThemeAppT3:
		return applyT3(env, opts)
	default:
		return ApplyOutcome{}, fmt.Errorf("unknown app %q", app)
	}
}

// RemoveApp removes Mixtape's theme files for app and clears Mixtape theme keys from
// settings.json if set to a Mixtape theme, leaving non-Mixtape themes and other keys intact.
func RemoveApp(ctx context.Context, env ThemeEnv, app ThemeApp) (RemoveOutcome, error) {
	switch app {
	case ThemeAppHerdrDesktop:
		return removeHerdr(ctx, env)
	case ThemeAppT3:
		return removeT3(env)
	default:
		return RemoveOutcome{}, fmt.Errorf("unknown app %q", app)
	}
}

func applyHerdr(ctx context.Context, env ThemeEnv, opts ApplyOptions) (ApplyOutcome, error) {
	anchor := safetyAnchor(env.Home, env.HerdrAppHome)
	themesDir := filepath.Join(env.HerdrAppHome, "themes")
	layoutsDir := filepath.Join(env.HerdrAppHome, "layouts")
	modsDir := filepath.Join(env.HerdrAppHome, "mods")
	modMixtapeDir := filepath.Join(modsDir, HerdrLayoutName)
	settingsPath := filepath.Join(env.HerdrAppHome, "settings.json")
	sharedPath := filepath.Join(env.HerdrAppHome, "shared.json")
	entries := herdrInstallEntries(env)

	for _, dir := range []string{themesDir, layoutsDir, modsDir, modMixtapeDir} {
		if _, err := rejectSymlinksAlong(anchor, dir, true); err != nil {
			return ApplyOutcome{}, err
		}
	}
	for _, e := range entries {
		if _, err := rejectSymlinksAlong(anchor, e.dest, false); err != nil {
			return ApplyOutcome{}, err
		}
	}

	var loadedSettings, loadedShared *loadedSettingsJSON
	if !opts.InstallOnly {
		var err error
		loadedSettings, err = readSettingsForEdit(anchor, settingsPath)
		if err != nil {
			return ApplyOutcome{}, err
		}
		loadedShared, err = readSettingsForEdit(anchor, sharedPath)
		if err != nil {
			return ApplyOutcome{}, err
		}
	}

	for _, dir := range []string{themesDir, layoutsDir, modMixtapeDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return ApplyOutcome{}, fmt.Errorf("couldn't create %s: %w", dir, err)
		}
	}

	layoutDest := filepath.Join(layoutsDir, HerdrLayoutName+".json")
	renderedLayout := RenderHerdrLayoutJSON(IsHerdrModInstalled(env))

	filesWritten := make([]string, 0, len(entries))
	for _, e := range entries {
		if _, err := rejectSymlinksAlong(anchor, e.dest, false); err != nil {
			return ApplyOutcome{}, err
		}
		data := []byte(e.content)
		if e.dest == layoutDest {
			data = []byte(renderedLayout)
		}
		if err := safefs.WriteAtomicPath(e.dest, data, 0o644); err != nil {
			return ApplyOutcome{}, fmt.Errorf("couldn't write %s: %w", e.dest, err)
		}
		filesWritten = append(filesWritten, e.dest)
	}

	settingsUpdated := false
	liveNotified := false
	if loadedSettings != nil && loadedShared != nil {
		loadedSettings.data["theme"] = map[string]any{
			"light": HerdrLightSlug,
			"dark":  HerdrDarkSlug,
		}
		switch opts.Mode {
		case ThemeModeAuto:
			delete(loadedSettings.data, "appearance")
		case ThemeModeLight, ThemeModeDark:
			loadedSettings.data["appearance"] = string(opts.Mode)
		}
		changed, err := loadedSettings.saveIfChanged(anchor, settingsPath)
		if err != nil {
			return ApplyOutcome{}, err
		}
		settingsUpdated = changed

		liveNotified = activateHerdrLive(ctx, env)
		if !liveNotified {
			loadedShared.data["layout"] = HerdrLayoutName
			shChanged, shErr := loadedShared.saveIfChanged(anchor, sharedPath)
			if shErr != nil {
				return ApplyOutcome{}, shErr
			}
			settingsUpdated = settingsUpdated || shChanged
		}
	}

	return ApplyOutcome{
		App:             ThemeAppHerdrDesktop,
		Mode:            opts.Mode,
		InstallOnly:     opts.InstallOnly,
		FilesWritten:    filesWritten,
		SettingsUpdated: settingsUpdated,
		LiveNotified:    liveNotified,
	}, nil
}

func herdrLiveBinary(env ThemeEnv) string {
	sock := filepath.Join(env.HerdrAppHome, "herdr-app.sock")
	info, err := os.Lstat(sock)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	return findHerdrBinary(env)
}

func runHerdrLiveCmd(ctx context.Context, bin, herdrHome string, args ...string) bool {
	runCtx, cancel := context.WithTimeout(ctx, herdrLiveTimeout)
	defer cancel()
	//nolint:gosec // G204: bin is verified executable herdr-app binary with fixed subcommands.
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Env = append(os.Environ(), "HERDR_APP_HOME="+herdrHome)
	return cmd.Run() == nil
}

func activateHerdrLive(ctx context.Context, env ThemeEnv) bool {
	bin := herdrLiveBinary(env)
	if bin == "" {
		return false
	}
	if !runHerdrLiveCmd(ctx, bin, env.HerdrAppHome, "do", "layout.switch", "--name", HerdrLayoutName) {
		return false
	}
	for _, slug := range []string{HerdrLightSlug, HerdrDarkSlug} {
		_ = runHerdrLiveCmd(ctx, bin, env.HerdrAppHome, "do", "app.theme", "--name", slug)
	}
	return true
}

func herdrManagedFiles(env ThemeEnv) []string {
	entries := herdrInstallEntries(env)
	files := make([]string, 0, len(entries)+3)
	for _, e := range entries {
		files = append(files, e.dest)
	}
	modDir := filepath.Join(env.HerdrAppHome, "mods", HerdrLayoutName)
	files = append(files,
		filepath.Join(env.HerdrAppHome, "layouts", ".state", HerdrLayoutName+".json"),
		filepath.Join(modDir, "gpui-kit.d.ts"),
		filepath.Join(modDir, "jsconfig.json"),
	)
	return files
}

func removeHerdr(ctx context.Context, env ThemeEnv) (RemoveOutcome, error) {
	anchor := safetyAnchor(env.Home, env.HerdrAppHome)
	themesDir := filepath.Join(env.HerdrAppHome, "themes")
	layoutsDir := filepath.Join(env.HerdrAppHome, "layouts")
	layoutsStateDir := filepath.Join(layoutsDir, ".state")
	modsDir := filepath.Join(env.HerdrAppHome, "mods")
	modMixtapeDir := filepath.Join(modsDir, HerdrLayoutName)
	settingsPath := filepath.Join(env.HerdrAppHome, "settings.json")
	sharedPath := filepath.Join(env.HerdrAppHome, "shared.json")
	mainStatePath := filepath.Join(layoutsStateDir, HerdrDefaultLayoutName+".json")
	layoutFile := filepath.Join(layoutsDir, HerdrLayoutName+".json")
	managedFiles := herdrManagedFiles(env)

	for _, dir := range []string{themesDir, layoutsDir, layoutsStateDir, modsDir, modMixtapeDir} {
		if _, err := rejectSymlinksAlong(anchor, dir, true); err != nil {
			return RemoveOutcome{}, err
		}
	}
	layoutExisted := false
	for _, p := range managedFiles {
		exists, err := rejectSymlinksAlong(anchor, p, false)
		if err != nil {
			return RemoveOutcome{}, err
		}
		if p == layoutFile {
			layoutExisted = exists
		}
	}

	loadedShared, err := readExistingSettings(anchor, sharedPath)
	if err != nil {
		return RemoveOutcome{}, err
	}
	loadedSettings, err := readExistingSettings(anchor, settingsPath)
	if err != nil {
		return RemoveOutcome{}, err
	}
	loadedMainState, err := readExistingSettings(anchor, mainStatePath)
	if err != nil {
		return RemoveOutcome{}, err
	}

	settingsUpdated := false
	if loadedSettings != nil {
		c1 := clearHerdrMixtapeTheme(loadedSettings.data)
		c2 := clearHerdrMixtapeLayout(loadedSettings.data)
		if c1 || c2 {
			changed, saveErr := loadedSettings.saveIfChanged(anchor, settingsPath)
			if saveErr != nil {
				return RemoveOutcome{}, saveErr
			}
			settingsUpdated = settingsUpdated || changed
		}
	}
	if loadedMainState != nil && clearHerdrMixtapeTheme(loadedMainState.data) {
		changed, saveErr := loadedMainState.saveIfChanged(anchor, mainStatePath)
		if saveErr != nil {
			return RemoveOutcome{}, saveErr
		}
		settingsUpdated = settingsUpdated || changed
	}

	switched, err := switchHerdrAwayBeforeRemove(ctx, env, anchor, sharedPath, loadedShared, layoutExisted)
	if err != nil {
		return RemoveOutcome{}, err
	}
	settingsUpdated = settingsUpdated || switched

	var filesRemoved []string
	for _, dest := range managedFiles {
		exists, chkErr := rejectSymlinksAlong(anchor, dest, false)
		if chkErr != nil {
			return RemoveOutcome{}, chkErr
		}
		if exists {
			if rmErr := os.Remove(dest); rmErr != nil {
				return RemoveOutcome{}, fmt.Errorf("couldn't remove %s: %w", dest, rmErr)
			}
			filesRemoved = append(filesRemoved, dest)
		}
	}
	if exists, chkErr := rejectSymlinksAlong(anchor, modMixtapeDir, true); chkErr == nil && exists {
		if rmErr := os.Remove(modMixtapeDir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			// Ignore non-empty dir error if user placed custom files inside.
			_ = rmErr
		}
	}

	return RemoveOutcome{
		App:             ThemeAppHerdrDesktop,
		FilesRemoved:    filesRemoved,
		SettingsUpdated: settingsUpdated,
	}, nil
}

func switchHerdrAwayBeforeRemove(
	ctx context.Context,
	env ThemeEnv,
	anchor, sharedPath string,
	loadedShared *loadedSettingsJSON,
	layoutExisted bool,
) (bool, error) {
	sharedLayout := ""
	hasLayout := false
	if loadedShared != nil {
		if s, ok := loadedShared.data["layout"].(string); ok {
			sharedLayout = s
			hasLayout = true
		}
	}
	sharedIsMixtape := hasLayout && sharedLayout == HerdrLayoutName
	liveSwitched := false
	if sharedIsMixtape || (!hasLayout && layoutExisted) {
		if bin := herdrLiveBinary(env); bin != "" {
			liveSwitched = runHerdrLiveCmd(ctx, bin, env.HerdrAppHome, "do", "layout.switch", "--name", HerdrDefaultLayoutName)
		}
	}
	if loadedShared == nil || !sharedIsMixtape {
		return false, nil
	}
	stillMixtape := !liveSwitched
	if !stillMixtape {
		if m, ok := readSettingsObjectRO(anchor, sharedPath); ok && m["layout"] == HerdrLayoutName {
			stillMixtape = true
		}
	}
	if !stillMixtape {
		return false, nil
	}
	loadedShared.data["layout"] = HerdrDefaultLayoutName
	return loadedShared.saveIfChanged(anchor, sharedPath)
}

func clearHerdrMixtapeLayout(m map[string]any) bool {
	layouts, ok := m["layouts"].(map[string]any)
	if !ok {
		return false
	}
	if _, existed := layouts[HerdrLayoutName]; !existed {
		return false
	}
	delete(layouts, HerdrLayoutName)
	if len(layouts) == 0 {
		delete(m, "layouts")
	}
	return true
}

func clearHerdrMixtapeTheme(m map[string]any) bool {
	tv, ok := m["theme"]
	if !ok {
		return false
	}
	switch v := tv.(type) {
	case string:
		if v == HerdrLightSlug || v == HerdrDarkSlug {
			delete(m, "theme")
			return true
		}
	case map[string]any:
		changed := false
		if v["light"] == HerdrLightSlug {
			delete(v, "light")
			changed = true
		}
		if v["dark"] == HerdrDarkSlug {
			delete(v, "dark")
			changed = true
		}
		if changed && len(v) == 0 {
			delete(m, "theme")
		}
		return changed
	}
	return false
}

// ---------------------------------------------------------------- T3 Code themes

type managedEntryKind uint8

const (
	managedMissing managedEntryKind = iota + 1
	managedRegular
	managedSymlink
	managedForeignSymlink
	managedNonRegular
)

func inspectManagedEntry(baseDir, dest string, managedRoots []string) (managedEntryKind, int64, error) {
	info, err := os.Lstat(dest)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return managedMissing, 0, nil
		}
		return 0, 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, linkErr := os.Readlink(dest)
		if linkErr != nil {
			return 0, 0, linkErr
		}
		resolved := target
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(baseDir, resolved)
		}
		resolved = filepath.Clean(resolved)
		for _, root := range managedRoots {
			cleanRoot := filepath.Clean(root)
			if resolved == cleanRoot || strings.HasPrefix(resolved, cleanRoot+string(filepath.Separator)) {
				return managedSymlink, 0, nil
			}
		}
		return managedForeignSymlink, 0, nil
	}
	if info.Mode().IsRegular() {
		return managedRegular, info.Size(), nil
	}
	return managedNonRegular, 0, nil
}

func checkT3ThemeDest(themesDir, dest string, managedRoots []string, verb string) (bool, error) {
	kind, _, err := inspectManagedEntry(themesDir, dest, managedRoots)
	if err != nil {
		return false, fmt.Errorf("couldn't inspect %s: %w", dest, err)
	}
	switch kind {
	case managedMissing:
		return false, nil
	case managedRegular, managedSymlink:
		return true, nil
	case managedForeignSymlink:
		return false, fmt.Errorf("%s is a symlink outside Mixtape; refusing to %s it", dest, verb)
	case managedNonRegular:
		return false, fmt.Errorf("%s is not a regular file; refusing to %s it", dest, verb)
	default:
		return false, fmt.Errorf("%s is not a regular file; refusing to %s it", dest, verb)
	}
}

func readT3ThemesRecord(home string) map[string]string {
	path := filepath.Join(home, t3ThemesRecordRel)
	data, err := safefs.ReadBoundedRegular(path, maxSettingsBytes)
	if err != nil {
		return make(map[string]string)
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return make(map[string]string)
	}
	return m
}

func writeT3ThemesRecord(home string, record map[string]string) error {
	path := filepath.Join(home, t3ThemesRecordRel)
	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		return err
	}
	if len(record) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	raw, err := marshalPrettyJSON(record)
	if err != nil {
		return err
	}
	if err := ensurePrivateDir(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return safefs.WriteAtomicPath(path, raw, 0o600)
}

func isRemovableT3Theme(data []byte, filename string, record map[string]string) bool {
	tracked, hasTracked := record[filename]
	legacy, hasLegacy := LegacyT3SplitSHAForFilename(filename)
	if !hasTracked && !hasLegacy {
		return false
	}
	sha := crypto.SHA256Hex(data)
	return (hasTracked && tracked == sha) || (hasLegacy && legacy == sha)
}

// backupCustomT3Theme saves an existing user-customized T3 theme file under
// <replaced>/<YYYY-MM-DD>/<rel> (mode 0600, non-clobbering suffix) before replacing it.
func backupCustomT3Theme(paths Paths, dest, filename string, newBytes []byte, record map[string]string) error {
	info, statErr := os.Lstat(dest)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("couldn't inspect %s: %w", dest, statErr)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil
	}
	if info.Size() > maxSettingsBytes {
		return fmt.Errorf("%s is larger than 4 MiB; refusing to overwrite it without a backup", dest)
	}
	existing, err := safefs.ReadBoundedRegular(dest, maxSettingsBytes)
	if err != nil {
		return fmt.Errorf("couldn't read %s: %w", dest, err)
	}
	if bytes.Equal(existing, newBytes) {
		return nil
	}
	if tracked, ok := record[filename]; ok && tracked == crypto.SHA256Hex(existing) {
		return nil
	}

	dateDir := time.Now().UTC().Format("2006-01-02")
	rel, relErr := filepath.Rel(paths.Home, dest)
	if relErr != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		rel = filepath.Base(dest)
	}
	baseDest := filepath.Join(paths.Replaced, dateDir, rel)
	target := baseDest
	for idx := 1; idx <= 1000; idx++ {
		if _, statErr := os.Lstat(target); errors.Is(statErr, os.ErrNotExist) {
			break
		}
		target = fmt.Sprintf("%s.%d", baseDest, idx)
	}
	if err := ensurePrivateDir(filepath.Dir(target), 0o700); err != nil {
		return fmt.Errorf("couldn't back up existing %s before replacing it: %w", dest, err)
	}
	if err := safefs.WriteAtomicPath(target, existing, 0o600); err != nil {
		return fmt.Errorf("couldn't back up existing %s before replacing it: %w", dest, err)
	}
	return nil
}

func cleanupLegacyT3SplitThemes(env ThemeEnv, themesDir string, record map[string]string, removed *[]string) (bool, error) {
	recordChanged := false
	for _, legacy := range LegacyT3SplitThemes {
		filename := legacy.Name + ".json"
		dest := filepath.Join(themesDir, filename)
		kind, size, err := inspectManagedEntry(themesDir, dest, env.ManagedRoots)
		shouldRemove := false
		if err == nil {
			switch kind {
			case managedSymlink:
				shouldRemove = true
			case managedRegular:
				if size <= maxSettingsBytes {
					if data, rErr := safefs.ReadBoundedRegular(dest, maxSettingsBytes); rErr == nil {
						shouldRemove = isRemovableT3Theme(data, filename, record)
					}
				}
			case managedMissing, managedForeignSymlink, managedNonRegular:
			}
		}
		if shouldRemove {
			if rmErr := os.Remove(dest); rmErr != nil {
				return false, fmt.Errorf("couldn't remove %s: %w", dest, rmErr)
			}
			*removed = append(*removed, dest)
		}
		if _, had := record[filename]; had {
			delete(record, filename)
			recordChanged = true
		}
	}

	// Clean stale legacy staging files under ~/.local/share/mixtape/builtin-t3-themes/.
	stagingDir := NewPaths(env.Home).BuiltinT3Themes
	if ok, err := rejectSymlinksAlong(env.Home, stagingDir, true); err == nil && ok {
		for _, legacy := range LegacyT3SplitThemes {
			stale := filepath.Join(stagingDir, legacy.Name+".json")
			if info, statErr := os.Lstat(stale); statErr == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
				if rmErr := os.Remove(stale); rmErr != nil {
					_ = rmErr
				}
			}
		}
	}
	return recordChanged, nil
}

func clearStaleT3ThemeProblems(home, lastUpdatePath string) {
	if !isRegularNonSymlinkFile(home, lastUpdatePath) {
		return
	}
	last, ok := loadLastUpdate(lastUpdatePath)
	if !ok {
		return
	}
	kept := make([]string, 0, len(last.Problems))
	for _, line := range last.Problems {
		if strings.Contains(line, ".t3/userdata/themes/mixtape.json") ||
			strings.Contains(line, ".t3/userdata/themes/mixtape-light.json") ||
			strings.Contains(line, ".t3/userdata/themes/mixtape-dark.json") {
			continue
		}
		kept = append(kept, line)
	}
	if len(kept) != len(last.Problems) {
		last.Problems = kept
		if err := saveLastUpdate(lastUpdatePath, last); err != nil {
			_ = err
		}
	}
}

func applyT3(env ThemeEnv, opts ApplyOptions) (ApplyOutcome, error) {
	anchor := safetyAnchor(env.Home, env.T3Home)
	userdata := env.t3Userdata()
	themesDir := filepath.Join(userdata, "themes")
	settingsPath := filepath.Join(userdata, "settings.json")
	paths := NewPaths(env.Home)
	isDefaultT3 := env.T3Home == filepath.Join(env.Home, ".t3")
	record := make(map[string]string)
	if isDefaultT3 {
		record = readT3ThemesRecord(env.Home)
	}

	if _, err := rejectSymlinksAlong(anchor, themesDir, true); err != nil {
		return ApplyOutcome{}, err
	}
	for _, t := range BuiltinT3Themes {
		dest := filepath.Join(themesDir, t.Name+".json")
		if _, err := checkT3ThemeDest(themesDir, dest, env.ManagedRoots, "modify"); err != nil {
			return ApplyOutcome{}, err
		}
	}
	var loadedSettings *loadedSettingsJSON
	if !opts.InstallOnly {
		var err error
		loadedSettings, err = readSettingsForEdit(anchor, settingsPath)
		if err != nil {
			return ApplyOutcome{}, err
		}
	}

	if err := os.MkdirAll(themesDir, 0o750); err != nil {
		return ApplyOutcome{}, fmt.Errorf("couldn't create %s: %w", themesDir, err)
	}

	filesWritten := make([]string, 0, len(BuiltinT3Themes))
	for _, t := range BuiltinT3Themes {
		filename := t.Name + ".json"
		dest := filepath.Join(themesDir, filename)
		if _, err := checkT3ThemeDest(themesDir, dest, env.ManagedRoots, "modify"); err != nil {
			return ApplyOutcome{}, err
		}
		if err := backupCustomT3Theme(paths, dest, filename, []byte(t.Content), record); err != nil {
			return ApplyOutcome{}, err
		}
		if err := safefs.WriteAtomicPath(dest, []byte(t.Content), 0o644); err != nil {
			return ApplyOutcome{}, fmt.Errorf("couldn't write %s: %w", dest, err)
		}
		record[filename] = crypto.SHA256Hex([]byte(t.Content))
		filesWritten = append(filesWritten, dest)
	}

	var legacyRemoved []string
	if _, err := cleanupLegacyT3SplitThemes(env, themesDir, record, &legacyRemoved); err != nil {
		return ApplyOutcome{}, err
	}
	if isDefaultT3 {
		if err := writeT3ThemesRecord(env.Home, record); err != nil {
			_ = err
		}
		clearStaleT3ThemeProblems(env.Home, paths.LastUpdate)
	}

	settingsUpdated := false
	if loadedSettings != nil {
		appearance := "system"
		switch opts.Mode {
		case ThemeModeLight:
			appearance = "light"
		case ThemeModeDark:
			appearance = "dark"
		case ThemeModeAuto:
			appearance = "system"
		}
		stamp := freshTimestamp(loadedSettings.data)
		loadedSettings.data["defaultTheme"] = BuiltinT3DualSlug
		loadedSettings.data["defaultAppearance"] = appearance
		loadedSettings.data["defaultThemeSetAt"] = stamp
		loadedSettings.data["defaultAppearanceSetAt"] = stamp
		changed, err := loadedSettings.saveIfChanged(anchor, settingsPath)
		if err != nil {
			return ApplyOutcome{}, err
		}
		settingsUpdated = changed
	}

	return ApplyOutcome{
		App:             ThemeAppT3,
		Mode:            opts.Mode,
		InstallOnly:     opts.InstallOnly,
		FilesWritten:    filesWritten,
		SettingsUpdated: settingsUpdated,
		LiveNotified:    false,
	}, nil
}

func removeT3(env ThemeEnv) (RemoveOutcome, error) {
	anchor := safetyAnchor(env.Home, env.T3Home)
	userdata := env.t3Userdata()
	themesDir := filepath.Join(userdata, "themes")
	settingsPath := filepath.Join(userdata, "settings.json")
	isDefaultT3 := env.T3Home == filepath.Join(env.Home, ".t3")
	record := make(map[string]string)
	if isDefaultT3 {
		record = readT3ThemesRecord(env.Home)
	}

	if _, err := rejectSymlinksAlong(anchor, themesDir, true); err != nil {
		return RemoveOutcome{}, err
	}

	recordChanged := false
	var filesRemoved []string
	for _, t := range BuiltinT3Themes {
		filename := t.Name + ".json"
		dest := filepath.Join(themesDir, filename)
		exists, err := checkT3ThemeDest(themesDir, dest, env.ManagedRoots, "remove")
		if err != nil {
			return RemoveOutcome{}, err
		}
		if exists {
			if rmErr := os.Remove(dest); rmErr != nil {
				return RemoveOutcome{}, fmt.Errorf("couldn't remove %s: %w", dest, rmErr)
			}
			filesRemoved = append(filesRemoved, dest)
		}
		if _, had := record[filename]; had {
			delete(record, filename)
			recordChanged = true
		}
	}
	legacyChanged, err := cleanupLegacyT3SplitThemes(env, themesDir, record, &filesRemoved)
	if err != nil {
		return RemoveOutcome{}, err
	}
	recordChanged = recordChanged || legacyChanged
	if recordChanged && isDefaultT3 {
		if wErr := writeT3ThemesRecord(env.Home, record); wErr != nil {
			_ = wErr
		}
	}

	settingsUpdated := false
	loaded, err := readExistingSettings(anchor, settingsPath)
	if err != nil {
		return RemoveOutcome{}, err
	}
	if loaded != nil {
		if dt, ok := loaded.data["defaultTheme"].(string); ok && (dt == BuiltinT3DualSlug || IsLegacyT3SplitSlug(dt)) {
			delete(loaded.data, "defaultTheme")
			delete(loaded.data, "defaultAppearance")
			delete(loaded.data, "defaultThemeSetAt")
			delete(loaded.data, "defaultAppearanceSetAt")
			changed, saveErr := loaded.saveIfChanged(anchor, settingsPath)
			if saveErr != nil {
				return RemoveOutcome{}, saveErr
			}
			settingsUpdated = changed
		}
	}

	return RemoveOutcome{
		App:             ThemeAppT3,
		FilesRemoved:    filesRemoved,
		SettingsUpdated: settingsUpdated,
	}, nil
}

// ---------------------------------------------------------------- path & settings safety helpers

func safetyAnchor(home, appRoot string) string {
	rel, err := filepath.Rel(home, appRoot)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
		return home
	}
	return appRoot
}

func checkEntryKind(path string, wantDir bool) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("couldn't inspect %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%s is a symlink; refusing to modify it", path)
	}
	if wantDir && !info.IsDir() {
		return false, fmt.Errorf("%s is not a directory; refusing to modify it", path)
	}
	if !wantDir && !info.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file; refusing to modify it", path)
	}
	return true, nil
}

func rejectSymlinksAlong(anchor, target string, expectDir bool) (bool, error) {
	rel, err := filepath.Rel(anchor, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false, fmt.Errorf("internal path error: %s is outside %s", target, anchor)
	}
	exists, err := checkEntryKind(anchor, true)
	if err != nil || !exists {
		return false, err
	}
	if rel == "." {
		return true, nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := anchor
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		wantDir := i+1 < len(parts) || expectDir
		ok, chkErr := checkEntryKind(cur, wantDir)
		if chkErr != nil || !ok {
			return false, chkErr
		}
	}
	return true, nil
}

func isRegularNonSymlinkFile(anchor, path string) bool {
	exists, err := rejectSymlinksAlong(anchor, path, false)
	return err == nil && exists
}

func readSettingsObjectRO(anchor, path string) (map[string]any, bool) {
	if !isRegularNonSymlinkFile(anchor, path) {
		return nil, false
	}
	raw, err := safefs.ReadBoundedRegular(path, maxSettingsBytes)
	if err != nil {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

type loadedSettingsJSON struct {
	data     map[string]any
	original []byte
}

func (l *loadedSettingsJSON) saveIfChanged(anchor, path string) (bool, error) {
	rendered, err := marshalPrettyJSON(l.data)
	if err != nil {
		return false, err
	}
	if l.original != nil && bytes.Equal(l.original, rendered) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return false, fmt.Errorf("couldn't create %s: %w", filepath.Dir(path), err)
	}
	if _, err := rejectSymlinksAlong(anchor, path, false); err != nil {
		return false, err
	}
	if err := safefs.WriteAtomicPath(path, rendered, 0); err != nil {
		return false, fmt.Errorf("couldn't write %s: %w", path, err)
	}
	return true, nil
}

func readExistingSettings(anchor, path string) (*loadedSettingsJSON, error) {
	exists, err := rejectSymlinksAlong(anchor, path, false)
	if err != nil || !exists {
		return nil, err
	}
	return readSettingsForEdit(anchor, path)
}

func readSettingsForEdit(anchor, path string) (*loadedSettingsJSON, error) {
	exists, err := rejectSymlinksAlong(anchor, path, false)
	if err != nil {
		return nil, err
	}
	if !exists {
		return &loadedSettingsJSON{data: make(map[string]any)}, nil
	}
	raw, err := safefs.ReadBoundedRegular(path, maxSettingsBytes)
	if err != nil {
		if errors.Is(err, safefs.ErrTooLarge) {
			return nil, fmt.Errorf("%s is larger than 4 MiB; refusing to modify it", path)
		}
		return nil, fmt.Errorf("couldn't read %s: %w", path, err)
	}
	var parsed any
	if decErr := json.Unmarshal(raw, &parsed); decErr != nil {
		return nil, fmt.Errorf("%s isn't valid JSON: %w", path, decErr)
	}
	m, ok := parsed.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must contain a top-level JSON object", path)
	}
	return &loadedSettingsJSON{data: m, original: raw}, nil
}

func freshTimestamp(m map[string]any) string {
	now := time.Now().UTC()
	sec := unixSecs(now)
	ms := uint64(now.Nanosecond() / 1_000_000) //nolint:gosec // Nanosecond() is always 0..999_999_999.
	stamp := kernel.FormatUTCSecsMillis(sec, ms)
	if m["defaultThemeSetAt"] == stamp || m["defaultAppearanceSetAt"] == stamp {
		next := now.Add(time.Millisecond)
		stamp = kernel.FormatUTCSecsMillis(unixSecs(next), uint64(next.Nanosecond()/1_000_000)) //nolint:gosec
	}
	return stamp
}

func isExecutableFile(path string) bool {
	if path == "" || strings.ContainsRune(path, 0) {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}
