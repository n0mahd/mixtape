package nativeui

import (
	"encoding/json"
	"fmt"
	"image"
	"strconv"
	"strings"
	"sync"

	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

// DaemonIPC abstracts authenticated Unix-socket RPC calls to the resident mixtape-desktop daemon.
type DaemonIPC interface {
	Call(method, pageURL string, params json.RawMessage) (json.RawMessage, error)
}

// AppThemeStatusView mirrors catalog.AppThemeStatus for one external host app.
type AppThemeStatusView struct {
	Detected  bool    `json:"detected"`
	Installed bool    `json:"installed"`
	Active    bool    `json:"active"`
	Mode      *string `json:"mode"`
}

// AppThemesStatusView mirrors catalog.AppThemesStatus from daemon `get_status`.
type AppThemesStatusView struct {
	HerdrDesktop AppThemeStatusView `json:"herdr_desktop"`
	T3           AppThemeStatusView `json:"t3"`
}

// MachineStatusView mirrors the JSON payload returned by daemon `get_status`.
type MachineStatusView struct {
	Paired             bool   `json:"paired"`
	LED                string `json:"led"`
	Headline           string `json:"headline"`
	HubURL             string `json:"hub_url"`
	HubHost            string `json:"hub_host"`
	MachineName        string `json:"machine_name"`
	AppliedUpdate      *int64 `json:"applied_update"`
	LastOKAt           *int64 `json:"last_ok_at"`
	LastChangeAt       *int64 `json:"last_change_at"`
	MxtpVersion        string `json:"mxtp_version"`
	MxtpFound          bool   `json:"mxtp_found"`
	BoardRemoteActions bool   `json:"board_remote_actions"`
	Services           struct {
		Timer   string `json:"timer"`
		Wake    string `json:"wake"`
		Hub     string `json:"hub"`
		Manager string `json:"manager"`
	} `json:"services"`
	Cookies struct {
		Source   bool     `json:"source"`
		Sink     bool     `json:"sink"`
		Browsers []string `json:"browsers"`
	} `json:"cookies"`
	T3Overlay *struct {
		T3Detected        bool   `json:"t3_detected"`
		Enabled           bool   `json:"enabled"`
		Listening         bool   `json:"listening"`
		DesktopConfigured bool   `json:"desktop_configured"`
		URL               string `json:"url"`
	} `json:"t3_overlay"`
	HerdrOverlay *struct {
		HerdrDetected bool `json:"herdr_detected"`
		Enabled       bool `json:"enabled"`
		Listening     bool `json:"listening"`
	} `json:"herdr_overlay"`
	AppThemes          *AppThemesStatusView `json:"app_themes"`
	LinuxPasskeyHelper *struct {
		Installed  bool `json:"installed"`
		CanInstall bool `json:"can_install"`
	} `json:"linux_passkey_helper"`
	Agents []struct {
		Name   string `json:"name"`
		Folder string `json:"folder"`
	} `json:"agents"`
	Problems []struct {
		Text  string `json:"text"`
		Fault bool   `json:"fault"`
	} `json:"problems"`
	ReadError string `json:"read_error"`
}

// DesktopUpdateStatus mirrors updater.UpdateStatus returned by `get_update_status`.
type DesktopUpdateStatus struct {
	State          string  `json:"state"`
	CurrentVersion string  `json:"current_version"`
	LatestVersion  *string `json:"latest_version"`
	Error          *string `json:"error"`
}

// HubSetupChecksView mirrors app.HubSetup returned by daemon `hub_setup_checks`.
type HubSetupChecksView struct {
	OSSupported        bool    `json:"os_supported"`
	TailscaleInstalled bool    `json:"tailscale_installed"`
	TailscaleRunning   bool    `json:"tailscale_running"`
	TailscaleName      *string `json:"tailscale_name"`
	SuggestedURL       *string `json:"suggested_url"`
	HubInstalled       bool    `json:"hub_installed"`
	HubConfigured      bool    `json:"hub_configured"`
	HubURL             *string `json:"hub_url"`
	HubService         string  `json:"hub_service"`
	InstallCommand     string  `json:"install_command"`
}

// ThisMachineView renders /_desktop/this-machine (and unpaired ModeMain onboarding)
// natively in Tactile Studio Gio, talking directly to the resident daemon over IPC.
type ThisMachineView struct {
	mu                     sync.RWMutex
	status                 MachineStatusView
	statusRev              int
	statusLoaded           bool
	update                 DesktopUpdateStatus
	hubSetup               HubSetupChecksView
	hubSetupLoaded         bool
	hubSetupWaitingBrowser bool
	busyMsg                string
	resultMsg              string
	resultErr              bool
	unpairedMode           bool
	showRepair             bool

	cookieSyncedRev int

	ipc        DaemonIPC
	ipcURL     string
	updURL     string
	onNotify   func()
	onSignOut  func()
	onNavigate func(string)

	scroll              widget.List
	syncBtn             widget.Clickable
	cliStatusBtn        widget.Clickable
	bgSyncRepairBtn     widget.Clickable
	signOutBtn          widget.Clickable
	repairHubBtn        widget.Clickable
	t3ToggleBtn         widget.Clickable
	herdrToggleBtn      widget.Clickable
	boardToggleBtn      widget.Clickable
	openBoardBtn        widget.Clickable
	t3ThemeApplyBtn     widget.Clickable
	t3ThemeRemoveBtn    widget.Clickable
	herdrThemeApplyBtn  widget.Clickable
	herdrThemeRemoveBtn widget.Clickable
	cookieSrcToggle     widget.Bool
	cookieSinkToggle    widget.Bool
	cookieSyncBtn       widget.Clickable
	cookieBrowserBtn    widget.Clickable
	manageSitesBtn      widget.Clickable
	passkeyHelperBtn    widget.Clickable
	connectLocalBtn     widget.Clickable
	checkUpdateBtn      widget.Clickable
	installUpdateBtn    widget.Clickable
	restartUpdateBtn    widget.Clickable
	pairBtn             widget.Clickable
	setupHubBtn         widget.Clickable
	setupLocalHubBtn    widget.Clickable
	reopenSetupLinkBtn  widget.Clickable
	checkHubSetupBtn    widget.Clickable
	hubSetupModeSeg     SegmentedControl
	pairInput           TextInput
	machineNameInput    TextInput
	advancedCLI         CollapsibleDisclosure
}

// NewThisMachineView creates a native This Machine controller bound to daemon IPC.
func NewThisMachineView(ipcClient DaemonIPC, ipcURL, updURL string, unpaired bool, onNotify func()) *ThisMachineView {
	v := &ThisMachineView{
		ipc:          ipcClient,
		ipcURL:       ipcURL,
		updURL:       updURL,
		unpairedMode: unpaired,
		onNotify:     onNotify,
		pairInput: TextInput{
			Placeholder: "mixtape://pair/... or mxtp pair ...",
			Mono:        true,
		},
		machineNameInput: TextInput{
			Placeholder: "Defaults to this computer's hostname",
		},
		advancedCLI: CollapsibleDisclosure{
			Title: "Advanced / CLI",
		},
	}
	v.pairInput.Editor.SingleLine = true
	v.machineNameInput.Editor.SingleLine = true
	return v
}

// SetOnSignOut wires the Hub sign-out action into the Hub connection row.
func (v *ThisMachineView) SetOnSignOut(fn func()) {
	v.mu.Lock()
	v.onSignOut = fn
	v.mu.Unlock()
}

// SetOnNavigate wires deep-link navigation (e.g. Manage sites -> /cookies, Open Board -> /board).
func (v *ThisMachineView) SetOnNavigate(fn func(string)) {
	v.mu.Lock()
	v.onNavigate = fn
	v.mu.Unlock()
}

// SetDemoStatus populates synthetic data for headless visual proof tests.
func (v *ThisMachineView) SetDemoStatus(st MachineStatusView, upd DesktopUpdateStatus) {
	v.mu.Lock()
	v.status = st
	v.statusRev++
	v.statusLoaded = true
	v.update = upd
	v.mu.Unlock()
}

// PrefillPair fills the pairing command input from a mixtape://pair deep link.
func (v *ThisMachineView) PrefillPair(hub, code string) {
	v.pairInput.Editor.SetText(fmt.Sprintf("mxtp pair %s %s", hub, code))
	v.notify()
}

// SetUpdateStatus updates the cached Desktop updater status pushed from the daemon.
func (v *ThisMachineView) SetUpdateStatus(st DesktopUpdateStatus) {
	v.mu.Lock()
	v.update = st
	v.mu.Unlock()
	v.notify()
}

// UpdatePillLabel returns a concise sidebar update label when a Desktop update is available or ready.
func (v *ThisMachineView) UpdatePillLabel() string {
	v.mu.RLock()
	st := v.update
	v.mu.RUnlock()
	switch st.State {
	case "ready_to_restart":
		return "Restart to update"
	case "available":
		if st.LatestVersion != nil && *st.LatestVersion != "" {
			return "Update v" + strings.TrimPrefix(*st.LatestVersion, "v")
		}
		return "Update available"
	case "downloading", "installing":
		return "Updating…"
	default:
		return ""
	}
}

// TriggerSidebarUpdate advances the 1-click update lifecycle from the bottom-left sidebar button.
func (v *ThisMachineView) TriggerSidebarUpdate() {
	v.mu.RLock()
	state := v.update.State
	v.mu.RUnlock()
	switch state {
	case "ready_to_restart":
		v.runIPC("Restarting to apply update…", "restart_to_update", v.updURL, nil)
	case "available":
		v.runIPC("Downloading and installing update…", "install_app_update", v.updURL, nil)
	default:
		v.runIPC("Checking for updates…", "check_for_updates", v.updURL, nil)
	}
}

// Refresh fetches fresh daemon `get_status` and `get_update_status` in the background.
func (v *ThisMachineView) Refresh() {
	if v.ipc == nil {
		return
	}
	go func() {
		if raw, err := v.ipc.Call("get_status", v.ipcURL, nil); err == nil && len(raw) > 0 {
			var st MachineStatusView
			if json.Unmarshal(raw, &st) == nil {
				v.mu.Lock()
				v.status = st
				v.statusRev++
				v.statusLoaded = true
				v.mu.Unlock()
			}
		}
		if raw, err := v.ipc.Call("get_update_status", v.updURL, nil); err == nil && len(raw) > 0 {
			var upd DesktopUpdateStatus
			if json.Unmarshal(raw, &upd) == nil {
				v.mu.Lock()
				v.update = upd
				v.mu.Unlock()
			}
		}
		v.mu.RLock()
		needHubChecks := v.unpairedMode || (v.statusLoaded && !v.status.Paired)
		v.mu.RUnlock()
		if needHubChecks {
			if raw, err := v.ipc.Call("hub_setup_checks", v.ipcURL, nil); err == nil && len(raw) > 0 {
				var chk HubSetupChecksView
				if json.Unmarshal(raw, &chk) == nil {
					v.mu.Lock()
					v.hubSetup = chk
					v.hubSetupLoaded = true
					v.mu.Unlock()
				}
			}
		}
		v.notify()
	}()
}

func (v *ThisMachineView) notify() {
	if v.onNotify != nil {
		v.onNotify()
	}
}

func (v *ThisMachineView) runIPC(busyLabel, method, targetURL string, params any) {
	if v.ipc == nil {
		return
	}
	v.mu.Lock()
	if v.busyMsg != "" {
		v.mu.Unlock()
		return
	}
	v.busyMsg = busyLabel
	v.resultMsg = ""
	v.resultErr = false
	v.mu.Unlock()
	v.notify()

	go func() {
		var rawParams json.RawMessage
		if params != nil {
			b, err := json.Marshal(params)
			if err != nil {
				v.finishOp(err.Error(), true)
				return
			}
			rawParams = b
		}
		res, err := v.ipc.Call(method, targetURL, rawParams)
		if err != nil {
			v.finishOp(err.Error(), true)
			return
		}
		msg, isErr := v.handleIPCResult(method, res)
		v.finishOp(msg, isErr)
		v.Refresh()
	}()
}

func (v *ThisMachineView) handleIPCResult(method string, raw json.RawMessage) (string, bool) {
	switch method {
	case "hub_setup_checks":
		var chk HubSetupChecksView
		if json.Unmarshal(raw, &chk) == nil {
			v.mu.Lock()
			v.hubSetup = chk
			v.hubSetupLoaded = true
			v.mu.Unlock()
			if !chk.OSSupported {
				return "Local Hub setup is supported on macOS and Linux.", true
			}
			if chk.HubConfigured && chk.HubURL != nil && strings.TrimSpace(*chk.HubURL) != "" {
				return "Local Hub detected at " + strings.TrimSpace(*chk.HubURL) + ".", false
			}
			return "This computer is ready to set up a local Mixtape Hub.", false
		}
	case "setup_local_hub":
		var initRes struct {
			OK          bool    `json:"ok"`
			HubURL      *string `json:"hub_url"`
			SetupOpened bool    `json:"setup_opened"`
			Output      string  `json:"output"`
		}
		if json.Unmarshal(raw, &initRes) == nil {
			if !initRes.OK {
				out := strings.TrimSpace(initRes.Output)
				if out == "" {
					out = "Local Hub setup didn't complete."
				}
				return out, true
			}
			if initRes.SetupOpened {
				v.mu.Lock()
				v.hubSetupWaitingBrowser = true
				v.mu.Unlock()
				return "Opening your browser to register your passkey… Desktop will pair automatically once you finish.", false
			}
			return "Local Hub is running, but the setup link didn't open automatically. Click Open setup link again.", false
		}
	case "open_hub_first_run":
		v.mu.Lock()
		v.hubSetupWaitingBrowser = true
		v.mu.Unlock()
		return "Opening your browser to register your passkey… Desktop will pair automatically once you finish.", false
	}
	return formatIPCResult(method, raw), false
}

func (v *ThisMachineView) finishOp(msg string, isErr bool) {
	v.mu.Lock()
	v.busyMsg = ""
	v.resultMsg = msg
	v.resultErr = isErr
	if isErr {
		v.statusRev++
	}
	v.mu.Unlock()
	v.notify()
}

func formatIPCResult(method string, raw json.RawMessage) string {
	var runOut struct {
		OK   bool   `json:"ok"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &runOut) == nil && strings.TrimSpace(runOut.Text) != "" {
		return strings.TrimSpace(runOut.Text)
	}
	if method == "check_for_updates" || method == "install_app_update" {
		var st DesktopUpdateStatus
		if json.Unmarshal(raw, &st) == nil {
			switch st.State {
			case "up_to_date":
				return "Mixtape Desktop is up to date."
			case "available":
				if st.LatestVersion != nil {
					return "Update v" + strings.TrimPrefix(*st.LatestVersion, "v") + " is available."
				}
				return "An update is available."
			case "ready_to_restart":
				return "Update installed. Click Restart to update."
			case "error":
				if st.Error != nil {
					return *st.Error
				}
			}
		}
	}
	return "Done."
}

// backgroundSyncSummary maps raw systemd/launchd service states into plain English
// and reports whether Machine status should be downgraded to amber Attention.
func backgroundSyncSummary(timer, wake string) (label string, needsAttention bool) {
	t := strings.ToLower(strings.TrimSpace(timer))
	w := strings.ToLower(strings.TrimSpace(wake))
	switch {
	case t == "active" && (w == "active" || w == ""):
		return "Active", false
	case t == "active":
		return "Active (instant wake off)", false
	case t == "" || t == "missing":
		return "Background sync not installed", true
	case t == "stopped" || t == "inactive" || t == "failed":
		return "Background sync paused", true
	default:
		return "Background sync needs repair", true
	}
}

func appThemeSummary(st AppThemeStatusView) string {
	if !st.Detected {
		return "Not detected on this machine"
	}
	if st.Active {
		if st.Mode != nil && strings.TrimSpace(*st.Mode) != "" {
			return "Active (" + strings.TrimSpace(*st.Mode) + ")"
		}
		return "Active"
	}
	if st.Installed {
		return "Installed"
	}
	return "Not installed"
}

func honestVersionFooter(upd DesktopUpdateStatus, mxtpVer string) string {
	ver := strings.TrimSpace(upd.CurrentVersion)
	if ver != "" && ver != "0.1.0" && ver != "0.0.0" && !strings.EqualFold(ver, "dev") {
		return "Mixtape Desktop v" + strings.TrimPrefix(ver, "v")
	}
	v := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(mxtpVer), "mxtp"))
	v = strings.TrimPrefix(v, "v")
	if v != "" && v != "0.1.0" && v != "0.0.0" && !strings.EqualFold(v, "dev") {
		return "Mixtape Desktop · mxtp v" + v
	}
	return "Mixtape Desktop"
}

// LayoutUnpaired renders the dedicated rail-free Tactile Studio pairing frame
// (~540dp centered sheet) for ModeMain / unpaired onboarding.
func (v *ThisMachineView) LayoutUnpaired(gtx layout.Context, th *Theme) layout.Dimensions {
	v.mu.RLock()
	st := v.status
	upd := v.update
	hubSetup := v.hubSetup
	hubSetupLoaded := v.hubSetupLoaded
	waitingBrowser := v.hubSetupWaitingBrowser
	busy := v.busyMsg
	resMsg := v.resultMsg
	resErr := v.resultErr
	v.mu.RUnlock()

	if v.connectLocalBtn.Clicked(gtx) {
		v.runIPC("Connecting to local Hub…", "connect_local_hub", v.ipcURL, nil)
	}
	if v.pairBtn.Clicked(gtx) {
		rawText := strings.TrimSpace(v.pairInput.Editor.Text())
		machine := strings.TrimSpace(v.machineNameInput.Editor.Text())
		if parsed, err := policy.ParsePairCommand(rawText); err != nil {
			v.finishOp(err.Error(), true)
		} else {
			v.runIPC("Pairing this machine…", "pair_machine", v.ipcURL, map[string]string{
				"hub":     parsed.Hub,
				"code":    parsed.Code,
				"machine": machine,
			})
		}
	}
	if v.checkHubSetupBtn.Clicked(gtx) {
		v.runIPC("Checking local Hub readiness…", "hub_setup_checks", v.ipcURL, nil)
	}
	if v.setupLocalHubBtn.Clicked(gtx) {
		if hubSetupLoaded && !hubSetup.OSSupported {
			v.finishOp("Local Hub setup is supported on macOS and Linux.", true)
		} else {
			mode := "local"
			pubURL := ""
			if hubSetup.TailscaleRunning && hubSetup.TailscaleName != nil && strings.TrimSpace(*hubSetup.TailscaleName) != "" && v.hubSetupModeSeg.Selected == 1 {
				mode = "tailscale"
				if hubSetup.SuggestedURL != nil {
					pubURL = strings.TrimSpace(*hubSetup.SuggestedURL)
				}
			}
			v.runIPC("Setting up a local Mixtape Hub…", "setup_local_hub", v.ipcURL, map[string]any{
				"mode":       mode,
				"public_url": pubURL,
			})
		}
	}
	if v.reopenSetupLinkBtn.Clicked(gtx) {
		v.runIPC("Opening your browser to register your passkey…", "open_hub_first_run", v.ipcURL, nil)
	}

	v.scroll.Axis = layout.Vertical
	return v.scroll.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
		return layout.Inset{
			Top:    unit.Dp(18),
			Bottom: unit.Dp(24),
			Left:   unit.Dp(24),
			Right:  unit.Dp(24),
		}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				maxW := min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(540)))
				gtx.Constraints.Min.X = maxW
				gtx.Constraints.Max.X = maxW
				gtx.Constraints.Min.Y = 0

				var children []layout.FlexChild
				children = append(children,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontDisplay(), unit.Sp(22), th.Palette.Ink, "PAIR THIS MACHINE")
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUI(), unit.Sp(13.5), th.Palette.Muted, "Connect this computer to your Mixtape Hub to sync skills, instructions, memory, hooks, and MCP servers.")
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(16)}.Layout),
				)

				if busy != "" || resMsg != "" {
					tone := LEDAccent
					txt := busy
					if busy == "" {
						txt = resMsg
						if resErr {
							tone = LEDProblem
						} else {
							tone = LEDLive
						}
					}
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Bottom: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								return th.StatusLED(gtx, tone, txt)
							})
						})
					}))
				}

				children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return SectionCard{
						Title: "Pair with an existing Hub",
					}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						return v.layoutPairingFormBody(gtx, th)
					})
				}))

				children = append(children,
					layout.Rigid(layout.Spacer{Height: unit.Dp(14)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return SectionCard{
							Title: "Set up a Hub on this computer",
						}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
							return v.layoutLocalHubSetupBody(gtx, th, hubSetup, hubSetupLoaded, waitingBrowser)
						})
					}),
				)

				children = append(children,
					layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return v.advancedCLI.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
							return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontMono(), unit.Sp(12), th.Palette.Muted, "mxtp pair <hub-url> <pairing-code>\nmxtp hub init --local\nmxtp hub setup\nmxtp status --json")
							})
						})
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(18)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontMono(), unit.Sp(11.5), th.Palette.Muted, honestVersionFooter(upd, st.MxtpVersion))
					}),
				)

				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
			})
		})
	})
}

func (v *ThisMachineView) layoutLocalHubSetupBody(
	gtx layout.Context,
	th *Theme,
	chk HubSetupChecksView,
	loaded, waitingBrowser bool,
) layout.Dimensions {
	hasTailscale := chk.TailscaleRunning && chk.TailscaleName != nil && strings.TrimSpace(*chk.TailscaleName) != ""
	if !hasTailscale && v.hubSetupModeSeg.Selected != 0 {
		v.hubSetupModeSeg.Selected = 0
	}

	var rows []layout.FlexChild
	rows = append(rows,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, "No Hub yet? Start a private standalone passkey Hub right on this computer — no terminal required.")
		}),
		layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
	)

	if waitingBrowser {
		rows = append(rows,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.StatusLED(gtx, LEDAccent, "Opening your browser to register your passkey… Desktop will pair automatically once you finish.")
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
		)
	} else if loaded {
		tone := LEDLive
		summary := "Ready · Standalone local passkey Hub (http://localhost:7443)"
		switch {
		case !chk.OSSupported:
			tone = LEDWarn
			summary = "Local Hub setup is supported on macOS and Linux."
		case chk.HubConfigured && chk.HubURL != nil && strings.TrimSpace(*chk.HubURL) != "":
			tone = LEDAccent
			summary = "Local Hub configured at " + strings.TrimSpace(*chk.HubURL)
		case hasTailscale:
			summary = "Ready · Local passkey Hub or Tailscale HTTPS (" + strings.TrimSpace(*chk.TailscaleName) + ")"
		}
		rows = append(rows,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.StatusLED(gtx, tone, summary)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
		)
	}

	if hasTailscale && !chk.HubConfigured {
		rows = append(rows,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				dims, _ := v.hubSetupModeSeg.Layout(gtx, th, []SegmentOption{
					{Label: "This computer only"},
					{Label: "Tailscale HTTPS"},
				}, true)
				return dims
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
		)
	}

	rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		var btns []layout.FlexChild
		if waitingBrowser || chk.HubConfigured {
			btns = append(btns,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return HardwareButton{
						Label:   "Open setup link again",
						Variant: ButtonPrimary,
					}.Layout(gtx, th, &v.reopenSetupLinkBtn)
				}),
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
			)
		}
		if !chk.HubConfigured {
			label := "Set up local Hub"
			if hasTailscale && v.hubSetupModeSeg.Selected == 1 {
				label = "Set up Tailscale Hub"
			}
			btns = append(btns,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return HardwareButton{
						Label:   label,
						Variant: ButtonSecondary,
					}.Layout(gtx, th, &v.setupLocalHubBtn)
				}),
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
			)
		}
		btns = append(btns,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return HardwareButton{
					Label:   "Check readiness",
					Variant: ButtonGhost,
				}.Layout(gtx, th, &v.checkHubSetupBtn)
			}),
		)
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, btns...)
	}))

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}

func (v *ThisMachineView) layoutPairingFormBody(gtx layout.Context, th *Theme) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, "Paste the pairing link or command from your Hub's Machines page.")
		}),
		layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Bottom: unit.Dp(5)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, "Pairing link or command")
			})
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(500)))
			return v.pairInput.Layout(gtx, th)
		}),
		layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Bottom: unit.Dp(5)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, "Machine name (optional)")
			})
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(500)))
			return v.machineNameInput.Layout(gtx, th)
		}),
		layout.Rigid(layout.Spacer{Height: unit.Dp(14)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return HardwareButton{
						Label:   "Pair this machine",
						Variant: ButtonPrimary,
					}.Layout(gtx, th, &v.pairBtn)
				}),
				layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return HardwareButton{
						Label:   "Connect local Hub",
						Variant: ButtonSecondary,
					}.Layout(gtx, th, &v.connectLocalBtn)
				}),
			)
		}),
	)
}

// Layout renders the native /_desktop/this-machine view inside the paired Hub chrome.
func (v *ThisMachineView) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	v.mu.RLock()
	st := v.status
	statusRev := v.statusRev
	loaded := v.statusLoaded
	upd := v.update
	busy := v.busyMsg
	resMsg := v.resultMsg
	resErr := v.resultErr
	unpaired := v.unpairedMode || (loaded && !st.Paired)
	showRepair := v.showRepair
	onSignOut := v.onSignOut
	onNavigate := v.onNavigate
	v.mu.RUnlock()

	if unpaired {
		return v.LayoutUnpaired(gtx, th)
	}

	// Keep cookie PillSwitches in sync with daemon status when status updates,
	// without clobbering an in-flight toggle click on intermediate frames.
	if v.cookieSyncedRev != statusRev {
		v.cookieSrcToggle.Value = st.Cookies.Source
		v.cookieSinkToggle.Value = st.Cookies.Sink
		v.cookieSyncedRev = statusRev
	}

	// Process cookie PillSwitch toggles BEFORE PillSwitch.Layout drains click events.
	if v.cookieSrcToggle.Update(gtx) {
		if busy != "" {
			v.cookieSrcToggle.Value = !v.cookieSrcToggle.Value
		} else {
			busy = "Updating browser sign-in sharing…"
			v.runIPC(busy, "set_cookie_consent", v.ipcURL, map[string]any{"role": "source", "enabled": v.cookieSrcToggle.Value})
		}
	}
	if v.cookieSinkToggle.Update(gtx) {
		if busy != "" {
			v.cookieSinkToggle.Value = !v.cookieSinkToggle.Value
		} else {
			busy = "Updating browser sign-in receiving…"
			v.runIPC(busy, "set_cookie_consent", v.ipcURL, map[string]any{"role": "sink", "enabled": v.cookieSinkToggle.Value})
		}
	}

	// Process button clicks.
	if v.syncBtn.Clicked(gtx) {
		v.runIPC("Syncing this machine…", "sync_now", v.ipcURL, nil)
	}
	if v.cliStatusBtn.Clicked(gtx) {
		v.runIPC("Running mxtp status…", "cli_status", v.ipcURL, nil)
	}
	if v.bgSyncRepairBtn.Clicked(gtx) {
		v.mu.Lock()
		v.showRepair = true
		v.mu.Unlock()
		v.finishOp("To install or repair background sync, re-pair this machine below or run the Hub install command.", false)
	}
	if v.signOutBtn.Clicked(gtx) && onSignOut != nil {
		onSignOut()
	}
	if v.repairHubBtn.Clicked(gtx) {
		v.mu.Lock()
		v.showRepair = !v.showRepair
		v.mu.Unlock()
		v.notify()
	}
	if v.t3ToggleBtn.Clicked(gtx) && st.T3Overlay != nil {
		v.runIPC("Updating T3 Code overlay…", "set_t3_overlay", v.ipcURL, map[string]bool{"enabled": !st.T3Overlay.Enabled})
	}
	if v.herdrToggleBtn.Clicked(gtx) && st.HerdrOverlay != nil {
		v.runIPC("Updating Herdr overlay…", "set_herdr_overlay", v.ipcURL, map[string]bool{"enabled": !st.HerdrOverlay.Enabled})
	}
	if v.boardToggleBtn.Clicked(gtx) {
		v.runIPC("Updating Work Board remote replies…", "set_board_remote_actions", v.ipcURL, map[string]bool{"enabled": !st.BoardRemoteActions})
	}
	if v.t3ThemeApplyBtn.Clicked(gtx) {
		v.runIPC("Applying Mixtape theme to T3 Code…", "apply_app_theme", v.ipcURL, map[string]any{"appId": "t3", "mode": "auto"})
	}
	if v.t3ThemeRemoveBtn.Clicked(gtx) {
		v.runIPC("Removing Mixtape theme from T3 Code…", "remove_app_theme", v.ipcURL, map[string]any{"appId": "t3"})
	}
	if v.herdrThemeApplyBtn.Clicked(gtx) {
		v.runIPC("Applying Mixtape theme to Herdr Desktop…", "apply_app_theme", v.ipcURL, map[string]any{"appId": "herdr-desktop", "mode": "auto"})
	}
	if v.herdrThemeRemoveBtn.Clicked(gtx) {
		v.runIPC("Removing Mixtape theme from Herdr Desktop…", "remove_app_theme", v.ipcURL, map[string]any{"appId": "herdr-desktop"})
	}
	if v.cookieSyncBtn.Clicked(gtx) {
		v.runIPC("Syncing browser sign-ins…", "sync_cookies_now", v.ipcURL, nil)
	}
	if v.cookieBrowserBtn.Clicked(gtx) {
		v.runIPC("Opening synced browser…", "launch_cookie_browser", v.ipcURL, nil)
	}
	if v.manageSitesBtn.Clicked(gtx) && onNavigate != nil {
		onNavigate("/cookies")
	}
	if v.openBoardBtn.Clicked(gtx) && onNavigate != nil {
		onNavigate("/board")
	}
	if v.passkeyHelperBtn.Clicked(gtx) {
		v.runIPC("Installing local passkey helper…", "install_linux_passkey_helper", v.ipcURL, nil)
	}
	if v.connectLocalBtn.Clicked(gtx) {
		v.runIPC("Connecting to local Hub…", "connect_local_hub", v.ipcURL, nil)
	}
	if v.checkUpdateBtn.Clicked(gtx) {
		v.runIPC("Checking for updates…", "check_for_updates", v.updURL, nil)
	}
	if v.installUpdateBtn.Clicked(gtx) {
		v.runIPC("Installing update…", "install_app_update", v.updURL, nil)
	}
	if v.restartUpdateBtn.Clicked(gtx) {
		v.runIPC("Restarting Mixtape Desktop…", "restart_to_update", v.updURL, nil)
	}
	if v.pairBtn.Clicked(gtx) {
		rawText := strings.TrimSpace(v.pairInput.Editor.Text())
		machine := strings.TrimSpace(v.machineNameInput.Editor.Text())
		if parsed, err := policy.ParsePairCommand(rawText); err != nil {
			v.finishOp(err.Error(), true)
		} else {
			v.runIPC("Pairing this machine…", "pair_machine", v.ipcURL, map[string]string{
				"hub":     parsed.Hub,
				"code":    parsed.Code,
				"machine": machine,
			})
		}
	}
	if v.setupHubBtn.Clicked(gtx) {
		v.runIPC("Opening local Hub setup…", "open_hub_first_run", v.ipcURL, nil)
	}

	bgLabel, bgNeedsAttention := backgroundSyncSummary(st.Services.Timer, st.Services.Wake)
	statusTone := machineLEDTone(st.LED)
	statusHeadline := st.Headline
	if bgNeedsAttention && (statusTone == LEDLive || statusHeadline == "" || strings.EqualFold(statusHeadline, "Synced")) {
		statusTone = LEDWarn
		statusHeadline = "Attention"
	}

	v.scroll.Axis = layout.Vertical
	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return v.scroll.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
				winWdp := float32(gtx.Constraints.Max.X) / gtx.Metric.PxPerDp
				maxContentW := gtx.Dp(unit.Dp(1040))
				padTop := unit.Dp(24)
				padBot := unit.Dp(48)
				basePadX := gtx.Dp(unit.Dp(28))
				if winWdp <= 720 {
					padTop = unit.Dp(14)
					padBot = unit.Dp(40)
					basePadX = gtx.Dp(unit.Dp(16))
				} else if winWdp <= 1000 {
					padTop = unit.Dp(20)
					padBot = unit.Dp(44)
					basePadX = gtx.Dp(unit.Dp(20))
				}
				padX := basePadX
				availW := gtx.Constraints.Max.X - padX*2
				if availW > maxContentW {
					padX = (gtx.Constraints.Max.X - maxContentW) / 2
				}
				return layout.Inset{
					Top:    padTop,
					Bottom: padBot,
					Left:   unit.Dp(float32(padX) / gtx.Metric.PxPerDp),
					Right:  unit.Dp(float32(padX) / gtx.Metric.PxPerDp),
				}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					var children []layout.FlexChild

					// Masthead.
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return PageMasthead{
							Title: "This machine",
							Count: st.MxtpVersion,
							Actions: func(gtx layout.Context) layout.Dimensions {
								return WrapRow(gtx, unit.Dp(8), unit.Dp(6), []layout.Widget{
									func(gtx layout.Context) layout.Dimensions {
										return HardwareButton{
											Label:   "Sync now",
											Variant: ButtonPrimary,
											Compact: true,
										}.Layout(gtx, th, &v.syncBtn)
									},
									func(gtx layout.Context) layout.Dimensions {
										return HardwareButton{
											Label:   "Check status",
											Variant: ButtonSecondary,
											Compact: true,
										}.Layout(gtx, th, &v.cliStatusBtn)
									},
								})
							},
						}.Layout(gtx, th)
					}))

					// Busy or operation feedback banner.
					if busy != "" || resMsg != "" {
						tone := LEDAccent
						txt := busy
						if busy == "" {
							txt = resMsg
							if resErr {
								tone = LEDProblem
							} else {
								tone = LEDLive
							}
						}
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
									return th.StatusLED(gtx, tone, txt)
								})
							})
						}))
					}

					// Attention card for machine problems / read errors.
					if len(st.Problems) > 0 || strings.TrimSpace(st.ReadError) != "" {
						hasFault := strings.TrimSpace(st.ReadError) != ""
						for _, p := range st.Problems {
							if p.Fault {
								hasFault = true
								break
							}
						}
						borderCol := th.Palette.WarnBorder
						if hasFault {
							borderCol = th.Palette.Problem
						}
						probCount := len(st.Problems)
						if strings.TrimSpace(st.ReadError) != "" {
							probCount++
						}
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return SectionCard{
									Title:       "Attention",
									Count:       strconv.Itoa(probCount),
									NoPad:       true,
									BorderColor: borderCol,
								}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
									var pRows []layout.FlexChild
									if errTxt := strings.TrimSpace(st.ReadError); errTxt != "" {
										pRows = append(pRows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
											return ListRow{
												Title:        errTxt,
												StatusTone:   LEDProblem,
												HasStatusDot: true,
												Divider:      len(st.Problems) > 0,
											}.Layout(gtx, th)
										}))
									}
									for i, prob := range st.Problems {
										p := prob
										div := i < len(st.Problems)-1
										tone := LEDWarn
										if p.Fault {
											tone = LEDProblem
										}
										pRows = append(pRows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
											return ListRow{
												Title:        p.Text,
												StatusTone:   tone,
												HasStatusDot: true,
												Divider:      div,
												WrapText:     true,
											}.Layout(gtx, th)
										}))
									}
									return layout.Flex{Axis: layout.Vertical}.Layout(gtx, pRows...)
								})
							})
						}))
					}

					// Machine status card: split Hub row, This machine row, Background sync row, Applied update, Harnesses.
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return SectionCard{
								Title: "Machine status",
								NoPad: true,
								Trailing: func(gtx layout.Context) layout.Dimensions {
									return th.StatusLED(gtx, statusTone, statusHeadline)
								},
							}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								updateStr := "None yet"
								if st.AppliedUpdate != nil {
									updateStr = "Update #" + strconv.FormatInt(*st.AppliedUpdate, 10)
								}
								machineName := strings.TrimSpace(st.MachineName)
								if machineName == "" {
									machineName = "Unnamed machine"
								}
								hubStatus := "Connected"
								if st.HubURL == "" {
									hubStatus = "Not connected"
								}
								syncSub := bgLabel
								formatAgo := func(ts int64) string {
									rel := formatRelativeUnix(ts)
									if rel == "" || rel == "now" {
										return "just now"
									}
									return rel + " ago"
								}
								var tsParts []string
								if st.LastOKAt != nil && *st.LastOKAt > 0 {
									tsParts = append(tsParts, "Last checked "+formatAgo(*st.LastOKAt))
								}
								if st.LastChangeAt != nil && *st.LastChangeAt > 0 {
									tsParts = append(tsParts, "Last change "+formatAgo(*st.LastChangeAt))
								}
								if len(tsParts) > 0 {
									syncSub += " · " + strings.Join(tsParts, " · ")
								}
								return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return ListRow{
											Title:    "Hub",
											Subtitle: st.HubURL,
											Meta:     hubStatus,
											Divider:  true,
											Trailing: func(gtx layout.Context) layout.Dimensions {
												var btns []layout.Widget
												if onSignOut != nil {
													btns = append(btns, func(gtx layout.Context) layout.Dimensions {
														return HardwareButton{Label: "Sign out", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.signOutBtn)
													})
												}
												repairLbl := "Re-pair / Change Hub"
												if showRepair {
													repairLbl = "Hide re-pair"
												}
												btns = append(btns, func(gtx layout.Context) layout.Dimensions {
													return HardwareButton{Label: repairLbl, Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.repairHubBtn)
												})
												return WrapRow(gtx, unit.Dp(6), unit.Dp(6), btns)
											},
										}.Layout(gtx, th)
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return ListRow{
											Title:    "This machine",
											Subtitle: machineName,
											Divider:  true,
										}.Layout(gtx, th)
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										var trailing layout.Widget
										if bgNeedsAttention {
											btnLabel := "Install background sync"
											if strings.TrimSpace(st.Services.Timer) != "" && strings.TrimSpace(st.Services.Timer) != "missing" {
												btnLabel = "Repair"
											}
											trailing = func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: btnLabel, Variant: ButtonPrimary, Compact: true}.Layout(gtx, th, &v.bgSyncRepairBtn)
											}
										}
										return ListRow{
											Title:    "Background sync",
											Subtitle: syncSub,
											Meta:     updateStr,
											Divider:  len(st.Agents) > 0,
											WrapText: true,
											Trailing: trailing,
										}.Layout(gtx, th)
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										if len(st.Agents) == 0 {
											return layout.Dimensions{}
										}
										names := make([]string, 0, len(st.Agents))
										for _, a := range st.Agents {
											names = append(names, a.Name)
										}
										return ListRow{
											Title:    "Detected harnesses",
											Subtitle: strings.Join(names, ", "),
										}.Layout(gtx, th)
									}),
								)
							})
						})
					}))

					// Optional inline Re-pair / Change Hub sheet.
					if showRepair {
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return SectionCard{
									Title: "Re-pair or change Hub",
								}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
									return v.layoutPairingFormBody(gtx, th)
								})
							})
						}))
					}

					// App themes sheet (T3 Code & Herdr Desktop).
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							var t3St, herdrSt AppThemeStatusView
							if st.AppThemes != nil {
								t3St = st.AppThemes.T3
								herdrSt = st.AppThemes.HerdrDesktop
							}
							return SectionCard{
								Title: "App themes",
								NoPad: true,
							}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return v.layoutAppThemeRow(gtx, th, "T3 Code", "Install Mixtape Tactile Studio Light & Dark themes in T3 Code", t3St, true, &v.t3ThemeApplyBtn, &v.t3ThemeRemoveBtn)
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return v.layoutAppThemeRow(gtx, th, "Herdr Desktop", "Install Mixtape Tactile Studio theme and look in Herdr Desktop", herdrSt, false, &v.herdrThemeApplyBtn, &v.herdrThemeRemoveBtn)
									}),
								)
							})
						})
					}))

					// Local integrations: T3 Code overlay (always shown), Herdr overlay (if present), Work Board remote replies, Browser sign-ins (PillSwitches), Biometric/Local passkey helper (always shown).
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return SectionCard{
								Title: "Local integrations",
								NoPad: true,
							}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								var rows []layout.FlexChild

								// Always render T3 Code overlay row.
								rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									status := "Not detected"
									var trailing layout.Widget
									if st.T3Overlay != nil {
										if st.T3Overlay.Enabled {
											status = "Active"
											trailing = func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: "Disable", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.t3ToggleBtn)
											}
										} else if st.T3Overlay.T3Detected {
											status = "Off"
											trailing = func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: "Enable", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.t3ToggleBtn)
											}
										} else {
											status = "T3 Code not detected"
										}
									}
									return ListRow{
										Title:    "T3 Code overlay",
										Subtitle: "Sidebar status pill and drawer inside T3 Code",
										Meta:     status,
										Divider:  true,
										Trailing: trailing,
									}.Layout(gtx, th)
								}))

								if st.HerdrOverlay != nil {
									lbl := "Enable"
									status := "Off"
									if st.HerdrOverlay.Enabled {
										lbl = "Disable"
										status = "Active"
									}
									rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return ListRow{
											Title:    "Herdr Desktop overlay",
											Subtitle: "Native panel integration in Herdr Desktop",
											Meta:     status,
											Divider:  true,
											Trailing: func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: lbl, Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.herdrToggleBtn)
											},
										}.Layout(gtx, th)
									}))
								}

								boardLbl := "Enable"
								boardMeta := "Off"
								if st.BoardRemoteActions {
									boardLbl = "Disable"
									boardMeta = "Enabled"
								}
								rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return ListRow{
										Title:    "Work Board remote replies",
										Subtitle: "Allow sending replies to local T3 threads from Hub and iOS",
										Meta:     boardMeta,
										Divider:  true,
										Trailing: func(gtx layout.Context) layout.Dimensions {
											var btns []layout.Widget
											if onNavigate != nil {
												btns = append(btns, func(gtx layout.Context) layout.Dimensions {
													return HardwareButton{Label: "Open Board", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.openBoardBtn)
												})
											}
											btns = append(btns, func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: boardLbl, Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.boardToggleBtn)
											})
											return WrapRow(gtx, unit.Dp(6), unit.Dp(6), btns)
										},
									}.Layout(gtx, th)
								}))

								// Plain-English Browser sign-ins with PillSwitches + Open synced browser + Manage sites + Sync now.
								rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									narrowCookies := gtx.Constraints.Max.X < gtx.Dp(unit.Dp(640))
									cookieActions := func(gtx layout.Context) layout.Dimensions {
										var btns []layout.Widget
										if st.Cookies.Sink || len(st.Cookies.Browsers) > 0 {
											btns = append(btns, func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: "Open synced browser", Variant: ButtonPrimary, Compact: true}.Layout(gtx, th, &v.cookieBrowserBtn)
											})
										}
										if onNavigate != nil {
											btns = append(btns, func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: "Manage sites", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.manageSitesBtn)
											})
										}
										btns = append(btns, func(gtx layout.Context) layout.Dimensions {
											return HardwareButton{Label: "Sync now", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.cookieSyncBtn)
										})
										return WrapRow(gtx, unit.Dp(6), unit.Dp(6), btns)
									}
									cookieHead := func(gtx layout.Context) layout.Dimensions {
										return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return th.Text(gtx, FontUISemiBold(), unit.Sp(13.5), th.Palette.Ink, "Browser sign-ins")
											}),
											layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout),
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.Muted, "Choose whether this machine shares or receives allowlisted browser sessions.")
											}),
										)
									}
									return layout.Inset{Top: unit.Dp(10), Bottom: unit.Dp(10), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
										var cRows []layout.FlexChild
										if narrowCookies {
											cRows = append(cRows,
												layout.Rigid(cookieHead),
												layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
												layout.Rigid(cookieActions),
											)
										} else {
											cRows = append(cRows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
													layout.Flexed(1, cookieHead),
													layout.Rigid(layout.Spacer{Width: unit.Dp(12)}.Layout),
													layout.Rigid(cookieActions),
												)
											}))
										}
										cRows = append(cRows,
											layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return PillSwitch{Label: "Share sign-ins from this machine"}.Layout(gtx, th, &v.cookieSrcToggle)
											}),
											layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return PillSwitch{Label: "Receive sign-ins on this machine"}.Layout(gtx, th, &v.cookieSinkToggle)
											}),
										)
										return layout.Flex{Axis: layout.Vertical}.Layout(gtx, cRows...)
									})
								}))

								// Divider before Biometric / Local passkey helper row.
								rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									st := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
									paint.Fill(gtx.Ops, th.Palette.Hair)
									st.Pop()
									return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
								}))
								rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									// Always render Biometric / Local passkey helper row cleanly.
									helperSub := "Fingerprint / Touch ID helper for local hardware passkey unlock"
									helperMeta := "Using system prompt"
									var trailing layout.Widget
									if st.LinuxPasskeyHelper != nil {
										if st.LinuxPasskeyHelper.Installed {
											helperMeta = "Installed"
											trailing = func(gtx layout.Context) layout.Dimensions {
												return th.Badge(gtx, "Ready", BadgeSuccess)
											}
										} else if st.LinuxPasskeyHelper.CanInstall {
											helperMeta = "Not installed"
											trailing = func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: "Install", Variant: ButtonPrimary, Compact: true}.Layout(gtx, th, &v.passkeyHelperBtn)
											}
										} else {
											helperMeta = "Unavailable on this system"
										}
									}
									return ListRow{
										Title:    "Local passkey helper",
										Subtitle: helperSub,
										Meta:     helperMeta,
										Trailing: trailing,
									}.Layout(gtx, th)
								}))

								return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
							})
						})
					}))

					// App updates card.
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Bottom: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							verMeta := strings.TrimSpace(upd.CurrentVersion)
							if verMeta == "0.1.0" || verMeta == "0.0.0" {
								verMeta = ""
							}
							statusText := "Not checked yet"
							switch upd.State {
							case "up_to_date":
								statusText = "Up to date"
							case "available":
								if upd.LatestVersion != nil {
									statusText = "Update v" + strings.TrimPrefix(*upd.LatestVersion, "v") + " available"
								} else {
									statusText = "Update available"
								}
							case "ready_to_restart":
								statusText = "Ready to restart"
							case "checking":
								statusText = "Checking for updates…"
							case "downloading", "installing":
								statusText = "Installing update…"
							case "unsupported":
								statusText = "Managed by system package"
							}
							return SectionCard{
								Title: "Mixtape Desktop",
								Count: verMeta,
								NoPad: true,
							}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								return ListRow{
									Title:    "App updates",
									Subtitle: statusText,
									Trailing: func(gtx layout.Context) layout.Dimensions {
										switch upd.State {
										case "ready_to_restart":
											return HardwareButton{Label: "Restart to update", Variant: ButtonPrimary, Compact: true}.Layout(gtx, th, &v.restartUpdateBtn)
										case "available":
											return HardwareButton{Label: "Update", Variant: ButtonPrimary, Compact: true}.Layout(gtx, th, &v.installUpdateBtn)
										default:
											return HardwareButton{Label: "Check for updates", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.checkUpdateBtn)
										}
									},
								}.Layout(gtx, th)
							})
						})
					}))

					// Collapsible Advanced / CLI commands.
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return v.advancedCLI.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
							return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontMono(), unit.Sp(12), th.Palette.Muted, "mxtp status --json\nmxtp run --summary")
							})
						})
					}))

					return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
				})
			})
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			DrawScrollbarIndicator(gtx, th, v.scroll.Position)
			return layout.Dimensions{Size: gtx.Constraints.Max}
		}),
	)
}

func (v *ThisMachineView) layoutAppThemeRow(
	gtx layout.Context,
	th *Theme,
	title, subtitle string,
	st AppThemeStatusView,
	divider bool,
	applyBtn, removeBtn *widget.Clickable,
) layout.Dimensions {
	meta := appThemeSummary(st)
	var trailing layout.Widget
	if st.Detected {
		trailing = func(gtx layout.Context) layout.Dimensions {
			var btns []layout.FlexChild
			applyLabel := "Install & apply"
			if st.Active {
				applyLabel = "Re-apply"
			} else if st.Installed {
				applyLabel = "Apply"
			}
			btns = append(btns, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				variant := ButtonPrimary
				if st.Active {
					variant = ButtonSecondary
				}
				return HardwareButton{Label: applyLabel, Variant: variant, Compact: true}.Layout(gtx, th, applyBtn)
			}))
			if st.Installed || st.Active {
				btns = append(btns,
					layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return HardwareButton{Label: "Remove", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, removeBtn)
					}),
				)
			}
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, btns...)
		}
	}
	return ListRow{
		Title:    title,
		Subtitle: subtitle,
		Meta:     meta,
		Divider:  divider,
		Trailing: trailing,
	}.Layout(gtx, th)
}

func machineLEDTone(led string) LEDTone {
	switch led {
	case "synced":
		return LEDLive
	case "syncing", "waiting":
		return LEDAccent
	case "attention":
		return LEDWarn
	default:
		return LEDMuted
	}
}
