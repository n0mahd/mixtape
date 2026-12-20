//go:build unix

// Package overlay implements Mixtape's pure-Go T3 Code Overlay proxy & API
// (`mxtp t3-overlay`), Herdr Desktop Overlay (`mxtp herdr-overlay`), and
// external host app Themes (`mxtp themes`).
package overlay

import _ "embed"

// Embedded T3 Code overlay assets (byte-for-byte parity with crates/mixtape-client/assets/).
var (
	//go:embed assets/t3-overlay/overlay.js
	OverlayJSTemplate string
	//go:embed assets/overlay-core.js
	OverlayCoreJS string
	//go:embed assets/t3-overlay/alfa-slab-one.woff2
	AlfaSlabOneWOFF2 []byte
)

// BuiltinT3DualThemeJSON is the embedded built-in T3 Code dual-mode theme JSON.
//
//go:embed assets/t3-themes/mixtape.json
var BuiltinT3DualThemeJSON string

// Embedded Herdr Desktop theme JSONs.
var (
	//go:embed assets/herdr-themes/mixtape-light.json
	HerdrLightThemeJSON string
	//go:embed assets/herdr-themes/mixtape-dark.json
	HerdrDarkThemeJSON string
)

// Embedded Herdr Desktop Look assets.
var (
	//go:embed assets/herdr-look/layouts/mixtape.json
	HerdrLayoutJSON string
	//go:embed assets/herdr-look/mods/mixtape/mod.json
	HerdrModManifestJSON string
	//go:embed assets/herdr-look/mods/mixtape/main.js
	HerdrModMainJS string
	//go:embed assets/herdr-look/mods/mixtape/kit.js
	HerdrModKitJS string
	//go:embed assets/herdr-look/mods/mixtape/sidebar.js
	HerdrModSidebarJS string
	//go:embed assets/herdr-look/mods/mixtape/side.js
	HerdrModSideJS string
	//go:embed assets/herdr-look/mods/mixtape/tabs.js
	HerdrModTabsJS string
	//go:embed assets/herdr-look/mods/mixtape/pane.js
	HerdrModPaneJS string
	//go:embed assets/herdr-look/mods/mixtape/mark.svg
	HerdrModMarkSVG string
	//go:embed assets/herdr-look/mods/mixtape/preview.svg
	HerdrModPreviewSVG string
)

// Embedded Herdr Desktop standalone overlay mod assets.
var (
	//go:embed assets/herdr-overlay/mod.json
	HerdrOverlayModJSON string
	//go:embed assets/herdr-overlay/main.js
	HerdrOverlayMainJS string
)
