package hubapi

import (
	"os"
	"strings"
	"testing"
)

func TestDumpInstallScript(t *testing.T) {
	script := installScriptText(
		"https://hub.example.ts.net:7443",
		"  macos-aarch64) sum="+strings.Repeat("0", 64)+" ;;\n",
	)
	if !strings.Contains(script, "Give the pairing code") {
		t.Fatalf("install script missing expected usage text")
	}
	if !strings.Contains(script, `Environment="PATH=%h/.local/bin:%h/.t3/bin:/usr/local/bin:/usr/bin:/bin"`) {
		t.Fatalf("install script missing quoted systemd service PATH")
	}
	if !strings.Contains(script, "<string>__HOME__/.local/bin:__HOME__/.t3/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>") {
		t.Fatalf("install script missing aligned macOS launchd PATH")
	}
	if out := os.Getenv("MIXTAPE_DUMP_INSTALL_SCRIPT"); out != "" {
		//nolint:gosec // G306: test helper writes caller-selected temp file path for macOS shell check.
		if err := os.WriteFile(out, []byte(script), 0o600); err != nil {
			t.Fatalf("write MIXTAPE_DUMP_INSTALL_SCRIPT: %v", err)
		}
	}
}

func TestInstallScriptGuardsDesktopShortcutWhenNativeInstalled(t *testing.T) {
	script := installScriptText(
		"https://hub.example.ts.net:7443",
		"  linux-x86_64) sum="+strings.Repeat("0", 64)+" ;;\n",
	)
	guard := `if [ ! -f "$apps/mixtape.desktop" ] && [ ! -x "$HOME/.local/bin/mixtape-desktop" ] && ! command -v mixtape-desktop >/dev/null 2>&1; then`
	guardIdx := strings.Index(script, guard)
	if guardIdx == -1 {
		t.Fatalf("install script missing native desktop guard %q", guard)
	}
	iconIdx := strings.Index(script, `$icons/Mixtape.png`)
	desktopIdx := strings.Index(script, `cat > "$apps/Mixtape.desktop"`)
	if iconIdx == -1 || desktopIdx == -1 {
		t.Fatalf("install script missing Mixtape.png or Mixtape.desktop creation")
	}
	if guardIdx >= iconIdx || guardIdx >= desktopIdx {
		t.Fatalf("native desktop guard must wrap both Mixtape.png download and Mixtape.desktop creation")
	}
}
