// Package ui builds declarative internal/core/ui.Screen view models from either
// local synced files (LocalSource, for instant frame-0 offline Desktop rendering)
// or live Hub runtime state (HubSource, for /api/ui/screen and unified Web/Desktop UI).
package ui

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// ErrInvalidRoute is returned when a requested screen route fails coreui.NormalizeRoute.
var ErrInvalidRoute = errors.New("ui: invalid route")

// ErrNotFound is returned when a requested detail item does not exist.
var ErrNotFound = errors.New("ui: item not found")

// LocalSource supplies local synced catalog/store data for frame-0 offline
// screen rendering in Mixtape Desktop (zero Hub round-trip required).
type LocalSource struct {
	Catalog        *catalog.StoreCatalog
	Outside        *store.Outside
	Harnesses      []catalog.HarnessView
	Projects       []catalog.ProjectView
	Artifacts      []artifacts.Artifact
	ArtifactMirror *store.ArtifactMirror
	HubURL         string
	HubName        string
	MachineName    string
	Auth           coreui.AuthState
	Theme          coreui.ThemeMode
	CookiesOn      bool
	ArtifactsOn    bool
	NowUnix        int64
}

// HubSource supplies live Hub state and session metadata for building complete
// interactive screens served via GET /api/ui/screen.
type HubSource struct {
	State      *hubapi.State
	Snapshot   *hubapi.Snapshot
	SessionKey string
	Auth       *coreui.AuthState
	Theme      coreui.ThemeMode
	Tab        string
	ThreadID   string
	NowUnix    int64
}

// BuildAuthState derives a unified coreui.AuthState from Hub state and the
// caller's hashed session key. There is intentionally no Local-vs-Live mode split.
func BuildAuthState(state *hubapi.State, sessionKey string, nowUnix int64) coreui.AuthState {
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	auth := coreui.AuthState{
		SyncState: coreui.SyncSynced,
		SyncLabel: "Synced",
	}
	if state == nil {
		auth.Offline = true
		auth.SyncState = coreui.SyncOffline
		auth.SyncLabel = "Offline"
		return auth
	}
	if state.Writer != nil {
		wr := state.Writer
		auth.HubURL = strings.TrimRight(wr.Origin, "/")
		if wr.Auth != nil {
			auth.VerifyTTLSecs = int64(wr.Auth.VerifyTTLSecs()) // #nosec G115 -- verify TTL <= 7d
			if sessionKey != "" && wr.Auth.HasSessionKey(sessionKey) {
				auth.SignedIn = true
				if rem, ok := wr.Auth.VerifiedRemainingSecs(sessionKey); ok {
					auth.EditUnlocked = true
					auth.EditUntilUnix = nowUnix + int64(rem) // #nosec G115 -- remaining TTL <= 7d
				}
			}
		}
		if wr.Sync != nil {
			if running, _ := wr.Sync.Activity(); running {
				auth.SyncState = coreui.SyncSyncing
				auth.SyncLabel = "Syncing…"
			}
		}
		if auth.SyncState != coreui.SyncSyncing && wr.Delegation != nil {
			nowU64 := uint64(max(nowUnix, 0))
			switch {
			case wr.Delegation.IsPaused():
				auth.SyncState = coreui.SyncPaused
				auth.SyncLabel = "Paused"
			case wr.Delegation.IsActive(nowU64):
				auth.SyncState = coreui.SyncSynced
				auth.SyncLabel = "Synced"
			default:
				auth.SyncState = coreui.SyncAttention
				auth.SyncLabel = "Attention"
			}
		}
	}
	if state.HubUpdater != nil {
		st := state.HubUpdater.Status()
		if st.LatestVersion != nil && *st.LatestVersion != "" && *st.LatestVersion != st.CurrentVersion {
			auth.UpdateAvailable = true
			auth.UpdateVersion = *st.LatestVersion
		}
	}
	return auth
}

type buildContext struct {
	live        bool
	state       *hubapi.State
	cat         *catalog.StoreCatalog
	outside     *store.Outside
	harnesses   []catalog.HarnessView
	projects    []catalog.ProjectView
	localArts   []artifacts.Artifact
	hubURL      string
	hubName     string
	machineName string
	auth        coreui.AuthState
	theme       coreui.ThemeMode
	cookiesOn   bool
	artifactsOn bool
	query       string
	tab         string
	threadID    string
	nowUnix     int64
}

// BuildLocalScreen builds a frame-0 local-cache coreui.Screen from LocalSource
// without requiring a live Hub connection.
func BuildLocalScreen(in LocalSource, route, query string) (coreui.Screen, error) {
	normPath, qVals, err := parseRoute(route, query)
	if err != nil {
		return coreui.Screen{}, err
	}
	nowUnix := in.NowUnix
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	cat := in.Catalog
	if cat == nil {
		cat = &catalog.StoreCatalog{}
	}
	outside := in.Outside
	if outside == nil {
		outside = &store.Outside{}
	}
	auth := in.Auth
	if auth.HubURL == "" && in.HubURL != "" {
		auth.HubURL = strings.TrimRight(in.HubURL, "/")
	}
	if auth.SyncState == "" {
		if auth.Offline {
			auth.SyncState = coreui.SyncOffline
			if auth.SyncLabel == "" {
				auth.SyncLabel = "Offline"
			}
		} else {
			auth.SyncState = coreui.SyncSynced
			if auth.SyncLabel == "" {
				auth.SyncLabel = "Synced"
			}
		}
	}
	theme := in.Theme
	if theme == "" {
		theme = coreui.ThemeLight
	}

	ctx := &buildContext{
		live:        false,
		cat:         cat,
		outside:     outside,
		harnesses:   in.Harnesses,
		projects:    in.Projects,
		localArts:   in.Artifacts,
		hubURL:      strings.TrimRight(in.HubURL, "/"),
		hubName:     in.HubName,
		machineName: in.MachineName,
		auth:        auth,
		theme:       theme,
		cookiesOn:   in.CookiesOn,
		artifactsOn: in.ArtifactsOn,
		query:       strings.TrimSpace(qVals.Get("q")),
		tab:         strings.TrimSpace(qVals.Get("tab")),
		threadID:    strings.TrimSpace(qVals.Get("thread")),
		nowUnix:     nowUnix,
	}
	return ctx.dispatch(normPath, qVals)
}

// BuildHubScreen builds a complete live coreui.Screen from HubSource.
func BuildHubScreen(in HubSource, route, query string) (coreui.Screen, error) {
	normPath, qVals, err := parseRoute(route, query)
	if err != nil {
		return coreui.Screen{}, err
	}
	nowUnix := in.NowUnix
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	snap := in.Snapshot
	if snap == nil && in.State != nil {
		s, sErr := in.State.Snapshot()
		if sErr == nil {
			snap = s
		}
	}
	cat := &catalog.StoreCatalog{}
	var outside store.Outside
	var harnesses []catalog.HarnessView
	var projects []catalog.ProjectView
	if snap != nil {
		if snap.Catalog != nil {
			cat = snap.Catalog
		}
		outside = snap.Outside
		harnesses = snap.Harnesses
		projects = snap.Projects
	}

	var auth coreui.AuthState
	if in.Auth != nil {
		auth = *in.Auth
	} else {
		auth = BuildAuthState(in.State, in.SessionKey, nowUnix)
	}
	theme := in.Theme
	if theme == "" {
		theme = coreui.ThemeLight
	}

	cookiesOn := false
	artifactsOn := false
	hubURL := auth.HubURL
	hubName := ""
	if in.State != nil {
		hubName = in.State.HubName
		if in.State.Writer != nil {
			cookiesOn = in.State.Writer.Settings().Cookies
			if hubURL == "" {
				hubURL = strings.TrimRight(in.State.Writer.Origin, "/")
			}
		}
		if in.State.Sources.Knowledge != "" {
			cfgPath := filepath.Join(in.State.Sources.Knowledge, filepath.FromSlash(artifacts.ArtifactsFile))
			if raw, err := safefs.ReadBoundedRegularUnder(in.State.Sources.Knowledge, cfgPath, 64*1024); err == nil {
				if cfg, pErr := store.ParseArtifactConfig(string(raw)); pErr == nil {
					artifactsOn = cfg.Enabled
				}
			}
		} else if in.State.Artifacts != nil {
			artifactsOn = true
		}
	}

	tab := strings.TrimSpace(in.Tab)
	if tab == "" {
		tab = strings.TrimSpace(qVals.Get("tab"))
	}
	threadID := strings.TrimSpace(in.ThreadID)
	if threadID == "" {
		threadID = strings.TrimSpace(qVals.Get("thread"))
	}

	ctx := &buildContext{
		live:        true,
		state:       in.State,
		cat:         cat,
		outside:     &outside,
		harnesses:   harnesses,
		projects:    projects,
		hubURL:      hubURL,
		hubName:     hubName,
		auth:        auth,
		theme:       theme,
		cookiesOn:   cookiesOn,
		artifactsOn: artifactsOn,
		query:       strings.TrimSpace(qVals.Get("q")),
		tab:         tab,
		threadID:    threadID,
		nowUnix:     nowUnix,
	}
	return ctx.dispatch(normPath, qVals)
}

func parseRoute(route, query string) (string, url.Values, error) {
	raw := strings.TrimSpace(route)
	if raw == "" {
		raw = "/"
	}
	norm, ok := coreui.NormalizeRoute(raw)
	if !ok {
		return "", nil, fmt.Errorf("%w: %q", ErrInvalidRoute, route)
	}
	pathPart := norm
	merged := url.Values{}
	if idx := strings.IndexByte(norm, '?'); idx >= 0 {
		pathPart = norm[:idx]
		rawQ := norm[idx+1:]
		if hIdx := strings.IndexByte(rawQ, '#'); hIdx >= 0 {
			rawQ = rawQ[:hIdx]
		}
		if parsed, err := url.ParseQuery(rawQ); err == nil {
			for k, vals := range parsed {
				merged[k] = append([]string(nil), vals...)
			}
		}
	} else if hIdx := strings.IndexByte(pathPart, '#'); hIdx >= 0 {
		pathPart = pathPart[:hIdx]
	}
	if query != "" {
		cleanQ := strings.TrimPrefix(query, "?")
		if strings.Contains(cleanQ, "=") {
			if parsed, err := url.ParseQuery(cleanQ); err == nil {
				for k, vals := range parsed {
					merged[k] = append([]string(nil), vals...)
				}
			}
		} else if merged.Get("q") == "" {
			merged.Set("q", cleanQ)
		}
	}
	pathPart = path.Clean(pathPart)
	if !strings.HasPrefix(pathPart, "/") {
		return "", nil, fmt.Errorf("%w: %q", ErrInvalidRoute, route)
	}
	return pathPart, merged, nil
}

func (c *buildContext) buildShell(activeRoute string) coreui.Shell {
	activeMeta, hasMeta := coreui.RouteByPath(activeRoute)
	var nav []coreui.NavItem
	for _, r := range coreui.CanonicalRoutes {
		if r.ID == "this-machine" {
			continue
		}
		if r.OptIn {
			if r.ID == "cookies" && !c.cookiesOn {
				continue
			}
			if r.ID == "artifacts" && !c.artifactsOn {
				continue
			}
		}
		stripe := r.Stripe
		if r.ID == "board" {
			stripe = ""
		}
		item := coreui.NavItem{
			ID:     r.ID,
			Label:  r.Title,
			Route:  r.Path,
			Stripe: stripe,
			Icon:   r.Icon,
			Group:  r.Group,
			Active: hasMeta && activeMeta.ID == r.ID,
		}
		switch r.ID {
		case "board":
			if cnt := c.boardNeedsCount(); cnt > 0 {
				item.Count = cnt
				item.BadgeTone = coreui.ToneAccent
			}
		case "skills":
			item.Count = len(c.cat.Skills)
		case "instructions":
			item.Count = len(c.cat.Instructions)
		case "memory":
			item.Count = len(c.cat.Memory)
			if cnt := c.waitingProposalCount(); cnt > 0 {
				item.BadgeTone = coreui.ToneWarn
			}
		case "hooks":
			item.Count = len(c.cat.Hooks)
		case "mcp":
			item.Count = len(c.cat.MCPServers) + len(c.cat.MCPGateway)
		case "machines":
			item.Count = c.machinesCount()
		case "agents":
			item.Count = len(c.cat.Workspaces)
		case "routines":
			item.Count = len(c.cat.Routines)
		case "artifacts":
			item.Count = c.artifactsCount()
		}
		nav = append(nav, item)
	}
	return coreui.Shell{
		Nav:         nav,
		Auth:        c.auth,
		ActiveRoute: activeRoute,
		Theme:       c.theme,
	}
}

func (c *buildContext) baseScreen(route, kind, title, stripe string) coreui.Screen {
	return coreui.Screen{
		Route:           route,
		Kind:            kind,
		Title:           title,
		Stripe:          stripe,
		SearchQuery:     c.query,
		Shell:           c.buildShell(route),
		GeneratedAtUnix: c.nowUnix,
	}
}

func (c *buildContext) dispatch(normPath string, qVals url.Values) (coreui.Screen, error) {
	if normPath == "/" {
		return c.buildHome(), nil
	}
	segs := splitRouteSegments(normPath)
	if len(segs) == 0 {
		return c.buildHome(), nil
	}
	switch segs[0] {
	case "board":
		return c.buildBoard(normPath), nil
	case "skills":
		return c.buildSkillsRoute(normPath, segs)
	case "instructions":
		return c.buildInstructionsRoute(normPath, segs)
	case "memory":
		return c.buildMemoryRoute(normPath, segs)
	case "hooks":
		return c.buildHooksRoute(normPath, segs)
	case "mcp":
		return c.buildMCPRoute(normPath, segs)
	case "cookies":
		return c.buildCookies(normPath), nil
	case "machines":
		return c.buildMachines(normPath), nil
	case "agents":
		return c.buildAgentsRoute(normPath, segs, qVals)
	case "routines":
		return c.buildRoutinesRoute(normPath, segs)
	case "artifacts":
		return c.buildArtifactsRoute(normPath, segs)
	case "settings":
		return c.buildSettings(normPath), nil
	default:
		return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
	}
}

func splitRouteSegments(normPath string) []string {
	trimmed := strings.Trim(normPath, "/")
	if trimmed == "" {
		return nil
	}
	raw := strings.Split(trimmed, "/")
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if dec, err := url.PathUnescape(s); err == nil {
			out = append(out, dec)
		} else {
			out = append(out, s)
		}
	}
	return out
}

func matchesQuery(q string, fields ...string) bool {
	if q == "" {
		return true
	}
	needle := strings.ToLower(strings.TrimSpace(q))
	if needle == "" {
		return true
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), needle) {
			return true
		}
	}
	return false
}

func countLabel(n int, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", singular)
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func (c *buildContext) waitingProposalCount() int {
	if !c.live || c.state == nil || c.state.Writer == nil || c.state.Writer.Proposals == nil {
		return 0
	}
	return len(c.state.Writer.Proposals.Waiting())
}

func (c *buildContext) boardNeedsCount() int {
	if !c.live || c.state == nil || c.state.Board == nil {
		return 0
	}
	total := 0
	for _, rep := range c.state.Board.ListReports() {
		total += len(rep.WaitingOnYou)
	}
	return total
}

func (c *buildContext) machinesCount() int {
	if !c.live || c.state == nil || c.state.Writer == nil || c.state.Writer.Clients == nil {
		return 0
	}
	return len(c.state.Writer.Clients.List())
}

func (c *buildContext) artifactsCount() int {
	if c.live && c.state != nil && c.state.Artifacts != nil {
		if list, err := c.state.Artifacts.List(false); err == nil {
			return len(list)
		}
	}
	return len(c.localArts)
}

func (c *buildContext) reviewCount() int {
	n := len(c.outside.Skills) + len(c.outside.Instructions) + len(c.outside.Hooks) + len(c.outside.MCP) + len(c.outside.ProjectNotes) + len(c.outside.StrayNotes)
	n += c.waitingProposalCount()
	return n
}

func formatDay(ts uint64) string {
	if ts == 0 {
		return "never"
	}
	return time.Unix(int64(ts), 0).UTC().Format("2006-01-02") // #nosec G115 -- unix timestamp in range
}

func verifyTTLOptions() []coreui.FieldOption {
	opts := make([]coreui.FieldOption, 0, len(webauth.VerifyTTLOptions))
	for _, o := range webauth.VerifyTTLOptions {
		opts = append(opts, coreui.FieldOption{
			Value: fmt.Sprintf("%d", o.Seconds),
			Label: o.Label,
		})
	}
	return opts
}
