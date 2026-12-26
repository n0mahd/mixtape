// Package tray provides the resident 9-item system tray / menubar integration for mixtape-desktop:
//   - Linux: 100% pure-Go CGO_ENABLED=0 D-Bus StatusNotifierItem + DBusMenu (zero GTK/AppIndicator).
//   - macOS: native AppKit NSStatusItem + Dock reopen delegate (zero WebKit).
package tray

import "sync"

// MenuItemID identifies each of the 9 items in Mixtape Desktop's system tray menu.
type MenuItemID string

// Standard 9-item tray menu identifiers.
const (
	ItemStatus  MenuItemID = "status"
	ItemOpen    MenuItemID = "open"
	ItemHome    MenuItemID = "home"
	ItemReload  MenuItemID = "reload"
	ItemMachine MenuItemID = "machine"
	ItemHub     MenuItemID = "hub"
	ItemSync    MenuItemID = "sync"
	ItemUpdates MenuItemID = "updates"
	ItemQuit    MenuItemID = "quit"
)

// MenuState holds the dynamic text, enabled state, and tooltip of the 9-item tray menu.
type MenuState struct {
	StatusText        string
	Tooltip           string
	HomeEnabled       bool
	ReloadEnabled     bool
	HubBrowserEnabled bool
	SyncEnabled       bool
	SyncLabel         string
	UpdatesLabel      string
}

// DefaultMenuState returns the initial menu state before the first status poll completes.
func DefaultMenuState() MenuState {
	return MenuState{
		StatusText:   "Mixtape",
		Tooltip:      "Mixtape",
		SyncLabel:    "Sync now",
		UpdatesLabel: "Check for updates…",
	}
}

// Callbacks receives user interactions from all 9 tray menu items and OS reopen events.
type Callbacks struct {
	OnOpen          func()
	OnHome          func()
	OnReload        func()
	OnThisMachine   func()
	OnOpenInBrowser func()
	OnSync          func()
	OnUpdates       func()
	OnQuit          func()
	OnReopen        func()
}

// Handle represents an active (or gracefully unavailable) system tray registration.
type Handle interface {
	// Active reports whether a system tray icon was successfully registered with the OS/session.
	Active() bool
	// Update updates the dynamic labels, enabled flags, and tooltip of the 9-item tray menu.
	Update(state MenuState)
	// Close tears down the tray registration cleanly.
	Close() error
}

// stateDedup caches the last applied MenuState so redundant Update calls skip
// native AppKit main-thread wakeups and D-Bus signal emissions.
type stateDedup struct {
	mu       sync.Mutex
	hasState bool
	last     MenuState
}

func (d *stateDedup) shouldUpdate(next MenuState) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.hasState && d.last == next {
		return false
	}
	d.last = next
	d.hasState = true
	return true
}

// cassetteIconARGB returns a minimal 22x22 ARGB32 (network byte order) cassette icon
// for StatusNotifierItem IconPixmap so zero image-decoding dependencies are needed.
func cassetteIconARGB() (width, height int32, data []byte) {
	const w, h = 22, 22
	buf := make([]byte, w*h*4)
	set := func(x, y int, a, r, g, b byte) {
		if x < 0 || x >= w || y < 0 || y >= h {
			return
		}
		off := (y*w + x) * 4
		buf[off] = a
		buf[off+1] = r
		buf[off+2] = g
		buf[off+3] = b
	}
	// Draw cassette outer shell (warm charcoal #1E1C1A with cream #F5F2EB reels).
	for y := 4; y <= 17; y++ {
		for x := 2; x <= 19; x++ {
			isBorder := x == 2 || x == 19 || y == 4 || y == 17
			if isBorder {
				set(x, y, 0xFF, 0xE8, 0xE4, 0xDC)
			} else {
				set(x, y, 0xFF, 0x1E, 0x1C, 0x1A)
			}
		}
	}
	// Label window and two tape reels.
	for y := 7; y <= 12; y++ {
		for x := 5; x <= 16; x++ {
			set(x, y, 0xFF, 0xF5, 0xF2, 0xEB)
		}
	}
	for _, cx := range []int{8, 13} {
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				set(cx+dx, 10+dy, 0xFF, 0xC8, 0x4B, 0x31)
			}
		}
	}
	return w, h, buf
}
