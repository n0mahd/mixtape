package nativeui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

// DaemonIPC abstracts authenticated Unix-socket RPC calls to the resident mixtape-desktop daemon.
type DaemonIPC interface {
	Call(method, pageURL string, params json.RawMessage) (json.RawMessage, error)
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

// ThisMachineView renders /_desktop/this-machine (and unpaired ModeMain onboarding)
// natively in Tactile Studio Gio, talking directly to the resident daemon over IPC.
type ThisMachineView struct {
	mu           sync.RWMutex
	status       MachineStatusView
	statusLoaded bool
	update       DesktopUpdateStatus
	busyMsg      string
	resultMsg    string
	resultErr    bool
	unpairedMode bool

	ipc      DaemonIPC
	ipcURL   string
	updURL   string
	onNotify func()

	scroll           widget.List
	syncBtn          widget.Clickable
	cliStatusBtn     widget.Clickable
	t3ToggleBtn      widget.Clickable
	herdrToggleBtn   widget.Clickable
	boardToggleBtn   widget.Clickable
	cookieSrcBtn     widget.Clickable
	cookieSinkBtn    widget.Clickable
	cookieSyncBtn    widget.Clickable
	cookieBrowserBtn widget.Clickable
	passkeyHelperBtn widget.Clickable
	connectLocalBtn  widget.Clickable
	checkUpdateBtn   widget.Clickable
	installUpdateBtn widget.Clickable
	restartUpdateBtn widget.Clickable
	pairBtn          widget.Clickable
	setupHubBtn      widget.Clickable
	pairInput        TextInput
	machineNameInput TextInput
	advancedCLI      CollapsibleDisclosure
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
			Placeholder: "Paste mixtape://pair link, mxtp pair command, or hub install command…",
			Mono:        true,
		},
		machineNameInput: TextInput{
			Placeholder: "Optional machine name (defaults to hostname)",
		},
		advancedCLI: CollapsibleDisclosure{
			Title: "Advanced / CLI",
		},
	}
	v.pairInput.Editor.SingleLine = true
	v.machineNameInput.Editor.SingleLine = true
	return v
}

// SetDemoStatus populates synthetic data for headless visual proof tests.
func (v *ThisMachineView) SetDemoStatus(st MachineStatusView, upd DesktopUpdateStatus) {
	v.mu.Lock()
	v.status = st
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
		msg := formatIPCResult(method, res)
		v.finishOp(msg, false)
		v.Refresh()
	}()
}

func (v *ThisMachineView) finishOp(msg string, isErr bool) {
	v.mu.Lock()
	v.busyMsg = ""
	v.resultMsg = msg
	v.resultErr = isErr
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

// Layout renders the native This Machine / Onboarding view.
func (v *ThisMachineView) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	v.mu.RLock()
	st := v.status
	loaded := v.statusLoaded
	upd := v.update
	busy := v.busyMsg
	resMsg := v.resultMsg
	resErr := v.resultErr
	unpaired := v.unpairedMode || (loaded && !st.Paired)
	v.mu.RUnlock()

	// Process button clicks.
	if v.syncBtn.Clicked(gtx) {
		v.runIPC("Syncing this machine…", "sync_now", v.ipcURL, nil)
	}
	if v.cliStatusBtn.Clicked(gtx) {
		v.runIPC("Running mxtp status…", "cli_status", v.ipcURL, nil)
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
	if v.cookieSrcBtn.Clicked(gtx) {
		v.runIPC("Updating browser sign-in source…", "set_cookie_consent", v.ipcURL, map[string]any{"role": "source", "enabled": !st.Cookies.Source})
	}
	if v.cookieSinkBtn.Clicked(gtx) {
		v.runIPC("Updating browser sign-in sink…", "set_cookie_consent", v.ipcURL, map[string]any{"role": "sink", "enabled": !st.Cookies.Sink})
	}
	if v.cookieSyncBtn.Clicked(gtx) {
		v.runIPC("Syncing browser sign-ins…", "sync_cookies_now", v.ipcURL, nil)
	}
	if v.cookieBrowserBtn.Clicked(gtx) {
		v.runIPC("Opening synced browser…", "launch_cookie_browser", v.ipcURL, nil)
	}
	if v.passkeyHelperBtn.Clicked(gtx) {
		v.runIPC("Installing Fingerprint / Touch ID helper…", "install_linux_passkey_helper", v.ipcURL, nil)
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

	v.scroll.Axis = layout.Vertical
	return layout.Inset{
		Top:    unit.Dp(20),
		Bottom: unit.Dp(20),
		Left:   unit.Dp(24),
		Right:  unit.Dp(24),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return v.scroll.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
			var children []layout.FlexChild

			// Masthead.
			title := "This machine"
			if unpaired {
				title = "Pair this machine"
			}
			countBadge := st.MxtpVersion
			children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return PageMasthead{
					Title: title,
					Count: countBadge,
					Actions: func(gtx layout.Context) layout.Dimensions {
						if unpaired {
							return layout.Dimensions{}
						}
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return HardwareButton{
									Label:   "Sync now",
									Variant: ButtonPrimary,
									Compact: true,
								}.Layout(gtx, th, &v.syncBtn)
							}),
							layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return HardwareButton{
									Label:   "Check status",
									Variant: ButtonSecondary,
									Compact: true,
								}.Layout(gtx, th, &v.cliStatusBtn)
							}),
						)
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

			// Unpaired onboarding card.
			if unpaired {
				children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return SectionCard{
							Title: "Connect to your Mixtape Hub",
						}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, "Paste the pairing link or command from your Hub's Machines page.")
								}),
								layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return v.pairInput.Layout(gtx, th)
								}),
								layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return v.machineNameInput.Layout(gtx, th)
								}),
								layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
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
						})
					})
				}))
			}

			// Sync & machine status card.
			if !unpaired {
				children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return SectionCard{
							Title: "Machine status",
							NoPad: true,
							Trailing: func(gtx layout.Context) layout.Dimensions {
								return th.StatusLED(gtx, machineLEDTone(st.LED), st.Headline)
							},
						}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
							updateStr := "None yet"
							if st.AppliedUpdate != nil {
								updateStr = "Update #" + strconv.FormatInt(*st.AppliedUpdate, 10)
							}
							return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return ListRow{
										Title:    "Hub",
										Subtitle: st.HubURL,
										Meta:     st.MachineName,
										Divider:  true,
									}.Layout(gtx, th)
								}),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return ListRow{
										Title:    "Applied update",
										Subtitle: updateStr,
										Meta:     fmt.Sprintf("Timer: %s · Wake: %s", st.Services.Timer, st.Services.Wake),
										Divider:  len(st.Agents) > 0,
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

				// Integrations: T3 Code overlay, Herdr overlay, Work Board remote replies, Cookies.
				children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return SectionCard{
							Title: "Local integrations",
							NoPad: true,
						}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
							var rows []layout.FlexChild
							if st.T3Overlay != nil {
								lbl := "Enable"
								status := "Off"
								if st.T3Overlay.Enabled {
									lbl = "Disable"
									status = "Active"
								}
								rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return ListRow{
										Title:    "T3 Code overlay",
										Subtitle: "Zero-fork sidebar status pill and drawer inside T3 Code",
										Meta:     status,
										Divider:  true,
										Trailing: func(gtx layout.Context) layout.Dimensions {
											return HardwareButton{Label: lbl, Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.t3ToggleBtn)
										},
									}.Layout(gtx, th)
								}))
							}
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
										return HardwareButton{Label: boardLbl, Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.boardToggleBtn)
									},
								}.Layout(gtx, th)
							}))

							srcLbl := "Enable source"
							if st.Cookies.Source {
								srcLbl = "Disable source"
							}
							sinkLbl := "Enable sink"
							if st.Cookies.Sink {
								sinkLbl = "Disable sink"
							}
							hasHelper := st.LinuxPasskeyHelper != nil && (st.LinuxPasskeyHelper.Installed || st.LinuxPasskeyHelper.CanInstall)
							rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return ListRow{
									Title:    "Browser sign-ins (Cookies)",
									Subtitle: fmt.Sprintf("Source: %t · Sink: %t", st.Cookies.Source, st.Cookies.Sink),
									Divider:  hasHelper,
									Trailing: func(gtx layout.Context) layout.Dimensions {
										return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: srcLbl, Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.cookieSrcBtn)
											}),
											layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: sinkLbl, Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.cookieSinkBtn)
											}),
											layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return HardwareButton{Label: "Sync", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &v.cookieSyncBtn)
											}),
										)
									},
								}.Layout(gtx, th)
							}))

							if st.LinuxPasskeyHelper != nil && (st.LinuxPasskeyHelper.Installed || st.LinuxPasskeyHelper.CanInstall) {
								helperSub := "Fingerprint / Touch ID Polkit helper for hardware passkey unlock"
								helperMeta := "Not installed"
								if st.LinuxPasskeyHelper.Installed {
									helperMeta = "Installed"
								}
								rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return ListRow{
										Title:    "Linux Fingerprint helper",
										Subtitle: helperSub,
										Meta:     helperMeta,
										Trailing: func(gtx layout.Context) layout.Dimensions {
											if st.LinuxPasskeyHelper.Installed {
												return th.Badge(gtx, "Ready", BadgeSuccess)
											}
											return HardwareButton{Label: "Install", Variant: ButtonPrimary, Compact: true}.Layout(gtx, th, &v.passkeyHelperBtn)
										},
									}.Layout(gtx, th)
								}))
							}

							return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
						})
					})
				}))
			}

			// App updates card.
			children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Bottom: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					verMeta := upd.CurrentVersion
					if verMeta == "" {
						verMeta = "dev"
					}
					statusText := "Up to date"
					switch upd.State {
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
}

func machineLEDTone(led string) LEDTone {
	switch led {
	case "synced":
		return LEDLive
	case "syncing", "waiting":
		return LEDAccent
	case "attention":
		return LEDProblem
	default:
		return LEDMuted
	}
}
