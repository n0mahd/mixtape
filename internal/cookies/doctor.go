//go:build unix

package cookies

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// DoctorInput configures a local cookie sync diagnostic pass.
type DoctorInput struct {
	Home          string
	StatePath     string
	OS            OS
	Paired        bool
	HubURL        string
	Token         string
	Local         LocalConfig
	Transport     HubTransport
	FilterBrowser *Browser
	CDPVersion    func(ctx context.Context, port uint16) (Version, error)
}

// DoctorHubStatus summarizes the hub's cookie sync policy for this machine.
type DoctorHubStatus struct {
	Paired  bool   `json:"paired"`
	Enabled bool   `json:"enabled"`
	Role    string `json:"role,omitempty"`
	Browser string `json:"browser,omitempty"`
	Error   string `json:"error,omitempty"`
}

// DoctorProfile summarizes one local browser cookie database (counts only; never names or values).
type DoctorProfile struct {
	Spec          string `json:"spec"`
	Browser       string `json:"browser"`
	Path          string `json:"path"`
	Schema        int64  `json:"schema,omitempty"`
	Cookies       int    `json:"cookies"`
	Kinds         string `json:"kinds,omitempty"`
	Undecryptable int    `json:"undecryptable"`
	KeyringHint   string `json:"keyring_hint,omitempty"`
	Error         string `json:"error,omitempty"`
}

// DoctorCDPStatus summarizes loopback DevTools reachability for sink injection.
type DoctorCDPStatus struct {
	Port      uint16 `json:"port"`
	Reachable bool   `json:"reachable"`
	Browser   string `json:"browser,omitempty"`
	Error     string `json:"error,omitempty"`
}

// DoctorInjectedStatus summarizes cookies currently recorded as injected on this sink.
type DoctorInjectedStatus struct {
	Count      int    `json:"count"`
	AppliedGen uint64 `json:"applied_gen"`
}

// DoctorReport holds structured and human-readable cookie sync diagnostics.
// Counts and labels only: never includes any cookie name or value.
type DoctorReport struct {
	SourceConsent   bool                 `json:"source_consent"`
	CDPPort         uint16               `json:"cdp_port"`
	Hub             DoctorHubStatus      `json:"hub"`
	Profiles        []DoctorProfile      `json:"profiles"`
	SelectedSources []string             `json:"selected_sources,omitempty"`
	SelectedError   string               `json:"selected_error,omitempty"`
	CDP             DoctorCDPStatus      `json:"cdp"`
	Injected        DoctorInjectedStatus `json:"injected"`
	Lines           []string             `json:"lines"`
}

func doctorOnOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func doctorDisplayPath(home, p string) string {
	if home == "" {
		return p
	}
	cleanHome := filepath.Clean(home)
	cleanPath := filepath.Clean(p)
	if cleanPath == cleanHome {
		return "~"
	}
	if strings.HasPrefix(cleanPath, cleanHome+string(filepath.Separator)) {
		return "~" + cleanPath[len(cleanHome):]
	}
	return p
}

// RunDoctor inspects local browser cookie stores, keyring health, hub role,
// loopback CDP reachability, and sink state without ever emitting cookie names or values.
func RunDoctor(ctx context.Context, in DoctorInput) DoctorReport {
	osKind := in.OS
	port := in.Local.EffectiveCDPPort()
	rep := DoctorReport{
		SourceConsent: in.Local.Source,
		CDPPort:       port,
		Profiles:      []DoctorProfile{},
		CDP:           DoctorCDPStatus{Port: port},
	}

	rep.Lines = append(rep.Lines, fmt.Sprintf(
		"This machine's source consent ([cookies] in client.toml): %s (sinks are controlled from the hub; CDP port %d).",
		doctorOnOff(in.Local.Source),
		port,
	))

	if !in.Paired {
		rep.Hub = DoctorHubStatus{Paired: false}
		rep.Lines = append(rep.Lines, "Not paired with a hub, so its role isn't known.")
	} else {
		rep.Hub.Paired = true
		tr := in.Transport
		if tr == nil {
			tr = &HTTPHubTransport{}
		}
		pol, _, err := tr.FetchPolicy(ctx, in.HubURL, in.Token, nil)
		switch {
		case err != nil:
			rep.Hub.Error = err.Error()
			rep.Lines = append(rep.Lines, fmt.Sprintf("The hub couldn't be asked for this machine's role: %v", err))
		case pol != nil && !pol.Enabled:
			rep.Hub.Enabled = false
			rep.Lines = append(rep.Lines, "The hub has cookie sync off.")
		case pol != nil:
			rep.Hub.Enabled = true
			rep.Hub.Role = pol.Role.Slug()
			browserNote := ""
			if pol.Browser != nil {
				rep.Hub.Browser = pol.Browser.Slug()
				browserNote = ", reading " + pol.Browser.DisplayName()
			}
			rep.Lines = append(rep.Lines, fmt.Sprintf("The hub's role for this machine: %s%s.", pol.Role.Slug(), browserNote))
		}
	}

	allProfiles := AllProfiles(in.Home, osKind)
	var profiles []Profile
	for _, p := range allProfiles {
		if in.FilterBrowser != nil && p.Browser != *in.FilterBrowser {
			continue
		}
		profiles = append(profiles, p)
	}
	if len(profiles) == 0 {
		rep.Lines = append(rep.Lines, "No browser with a cookie store was found.")
	}

	engine := NewEngine(osKind)
	defer engine.Zero()
	for _, p := range profiles {
		shown := doctorDisplayPath(in.Home, p.DB)
		keys := engine.KeysFor(p.Browser)
		h, rErr := ReadProfile(ctx, p, keys)
		if rErr != nil {
			rep.Profiles = append(rep.Profiles, DoctorProfile{
				Spec:    p.Spec(),
				Browser: p.Browser.Slug(),
				Path:    shown,
				Error:   rErr.Error(),
			})
			rep.Lines = append(rep.Lines, fmt.Sprintf("%s (%s): can't be read: %v.", p.Spec(), shown, rErr))
			continue
		}
		count := len(h.Cookies)
		schema := h.Schema
		kindsLbl := KindsLabel(h.Kinds, osKind)
		undec := h.Undecryptable
		issue := h.KeyringIssue
		h.Zero()

		dp := DoctorProfile{
			Spec:          p.Spec(),
			Browser:       p.Browser.Slug(),
			Path:          shown,
			Schema:        schema,
			Cookies:       count,
			Kinds:         kindsLbl,
			Undecryptable: undec,
		}
		undecNote := ""
		if undec > 0 {
			undecNote = fmt.Sprintf(", %d can't be decrypted here", undec)
		}
		rep.Lines = append(rep.Lines, fmt.Sprintf("%s (%s): schema %d, %d cookies (%s)%s.", p.Spec(), shown, schema, count, kindsLbl, undecNote))
		if issue != nil {
			hint := KeyringHint(*issue)
			dp.KeyringHint = hint
			rep.Lines = append(rep.Lines, fmt.Sprintf("  hint: %s.", hint))
		}
		rep.Profiles = append(rep.Profiles, dp)
	}

	if in.Local.Source {
		sel, sErr := SelectProfiles(in.Home, osKind, in.Local.Browsers, in.FilterBrowser)
		if sErr != nil {
			rep.SelectedError = sErr.Error()
			rep.Lines = append(rep.Lines, fmt.Sprintf("[cookies] browsers: %v.", sErr))
		} else if len(sel) > 0 {
			specs := make([]string, 0, len(sel))
			for _, p := range sel {
				specs = append(specs, p.Spec())
			}
			rep.SelectedSources = specs
			rep.Lines = append(rep.Lines, fmt.Sprintf("A source reads: %s.", strings.Join(specs, ", ")))
		}
	}

	cdpFn := in.CDPVersion
	if cdpFn == nil {
		cdpFn = FetchVersion
	}
	if ver, cErr := cdpFn(ctx, port); cErr == nil {
		rep.CDP.Reachable = true
		rep.CDP.Browser = ver.Browser
		rep.Lines = append(rep.Lines, fmt.Sprintf("CDP on 127.0.0.1:%d: %s answers.", port, ver.Browser))
	} else {
		rep.CDP.Error = cErr.Error()
		rep.Lines = append(rep.Lines, fmt.Sprintf(
			"CDP on 127.0.0.1:%d: %v. Run `mxtp cookies launch` (or start Chromium with --remote-debugging-port=%d and a separate --user-data-dir).",
			port, cErr, port,
		))
	}

	if in.StatePath != "" {
		sink := LoadSinkState(in.StatePath)
		rep.Injected = DoctorInjectedStatus{
			Count:      len(sink.Injected),
			AppliedGen: sink.AppliedGen,
		}
		if len(sink.Injected) > 0 || sink.AppliedGen > 0 {
			rep.Lines = append(rep.Lines, fmt.Sprintf("Injected here: %d cookies (generation %d).", len(sink.Injected), sink.AppliedGen))
		}
	}

	return rep
}
