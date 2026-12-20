package client

import (
	"context"
	"errors"
	"os"
	"slices"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/overlay"
)

// DetectAgents returns every harness or host whose marker exists under home,
// agents first, in Mixtape's canonical order.
func DetectAgents(home string) []catalog.DetectedAgent {
	layouts := harness.Layouts()
	found := make([]catalog.DetectedAgent, 0, len(layouts))
	for _, l := range layouts {
		if !isHarnessPresent(home, l) {
			continue
		}
		found = append(found, catalog.DetectedAgent{
			ID:     l.Kind.ID(),
			Name:   l.Kind.DisplayName(),
			Marker: l.Marker,
			Host:   l.Kind.IsHost(),
		})
	}
	slices.SortStableFunc(found, func(a, b catalog.DetectedAgent) int {
		if a.Host == b.Host {
			return 0
		}
		if !a.Host {
			return -1
		}
		return 1
	})
	return found
}

// CollectStatus produces the authoritative read-only local MachineStatus JSON
// snapshot for `mxtp status --json` and Mixtape Desktop. Performs zero network
// I/O, writes nothing, and never includes any secret or token.
func CollectStatus(ctx context.Context, paths Paths) catalog.MachineStatus {
	var readError *string

	var cfg *Config
	if loaded, err := LoadConfig(paths.Config); err == nil {
		cfg = &loaded
	} else if !errors.Is(err, os.ErrNotExist) && !isMissingConfigErr(paths.Config) {
		msg := err.Error()
		readError = &msg
	}

	var st State
	if loaded, err := LoadState(paths.State); err == nil {
		st = loaded
	} else if !errors.Is(err, os.ErrNotExist) && !isMissingConfigErr(paths.State) {
		if readError == nil {
			msg := err.Error()
			readError = &msg
		}
	}

	last, lastErr := LoadLastUpdate(paths.LastUpdate)
	if lastErr != nil {
		last = LastUpdate{}
	}

	paired := cfg != nil
	var hubURL, hubHost, clientID, machineName *string
	if cfg != nil {
		if origin, _, err := OriginAndRP(cfg.Hub); err == nil {
			hubURL = &origin
			host := catalog.DisplayHost(origin)
			hubHost = &host
		}
		if cfg.ClientID != "" {
			id := cfg.ClientID
			clientID = &id
		}
		m := cfg.Machine
		machineName = &m
	}

	problems := catalog.BuildProblems(readError, st.LastContactError, last.Problems)
	if problems == nil {
		problems = []catalog.StatusProblem{}
	}
	led := catalog.ComputeLed(paired, readError != nil, problems, st.LastApplied, false)
	headline := catalog.Headline(led, st.LastApplied)

	var lastChangeAt *uint64
	if last.At > 0 {
		at := last.At
		lastChangeAt = &at
	}

	cookiesConsent := catalog.DefaultCookiesConsent()
	boardRemote := false
	if cfg != nil {
		cookiesConsent = catalog.CookiesConsent{
			Source:   cfg.Cookies.Source,
			Sink:     cfg.Cookies.Sink,
			CDPPort:  cfg.Cookies.EffectiveCDPPort(),
			Browsers: slices.Clone(cfg.Cookies.Browsers),
		}
		if cookiesConsent.Browsers == nil {
			cookiesConsent.Browsers = []string{}
		}
		boardRemote = cfg.BoardRemoteActions
	}

	ovPaths := paths.OverlayPaths()
	var t3Overlay *catalog.T3OverlayStatus
	if overlay.IsT3Detected(paths.Home) {
		s := overlay.CollectT3Status(ctx, ovPaths)
		t3Overlay = &s
	}
	appThemes := overlay.CollectThemeStatus(overlay.ThemeEnvFromPaths(ovPaths))
	verStr := FormatVersion()

	return catalog.MachineStatus{
		Paired:             paired,
		Led:                led,
		Headline:           headline,
		HubURL:             hubURL,
		HubHost:            hubHost,
		ClientID:           clientID,
		MachineName:        machineName,
		AppliedUpdate:      st.LastApplied,
		LastOKAt:           st.LastHubOKAt,
		LastChangeAt:       lastChangeAt,
		Problems:           problems,
		Agents:             DetectAgents(paths.Home),
		MxtpVersion:        &verStr,
		Cookies:            cookiesConsent,
		BoardRemoteActions: boardRemote,
		T3Overlay:          t3Overlay,
		AppThemes:          &appThemes,
		ReadError:          readError,
	}
}

func isMissingConfigErr(path string) bool {
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}
