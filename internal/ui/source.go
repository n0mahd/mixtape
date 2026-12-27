// Package ui builds declarative internal/core/ui.Screen view models from either
// local synced files (LocalSource, for instant frame-0 offline Desktop rendering)
// or live Hub runtime state (HubSource, for /api/ui/screen and unified Web/Desktop UI).
package ui

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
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

// SkillUpdateStatus carries cached GitHub skill update status from the Hub
// server into BuildHubScreen without coupling internal/ui to internal/web.
type SkillUpdateStatus struct {
	Status string
	Short  string
	Detail string
	Source string
	Flags  []string
}

// HubSource supplies live Hub state and session metadata for building complete
// interactive screens served via GET /api/ui/screen.
type HubSource struct {
	State                 *hubapi.State
	Snapshot              *hubapi.Snapshot
	SessionKey            string
	Auth                  *coreui.AuthState
	Theme                 coreui.ThemeMode
	Tab                   string
	ThreadID              string
	NowUnix               int64
	HubVersion            string
	ArtifactPublicBind    string
	ArtifactPublicURL     string
	ArtifactBindLocked    bool
	ArtifactPubLocked     bool
	PairCode              string
	PairCommand           string
	PairDeepLink          string
	SkillUpdatesCheckedAt int64
	SkillUpdateStatuses   map[string]SkillUpdateStatus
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
		if st.State == webauth.HubUpdateAvailable && st.LatestVersion != nil {
			cand := strings.TrimSpace(*st.LatestVersion)
			if cand != "" && (strings.TrimSpace(st.CurrentVersion) == "" || kernel.IsNewer(st.CurrentVersion, cand)) {
				if norm := kernel.NormalizeVersionDisplay(cand); norm != "" {
					auth.UpdateAvailable = true
					auth.UpdateVersion = "v" + norm
				}
			}
		}
	}
	return auth
}

type buildContext struct {
	live                  bool
	state                 *hubapi.State
	cat                   *catalog.StoreCatalog
	outside               *store.Outside
	dismissedFlags        map[string]struct{}
	harnesses             []catalog.HarnessView
	projects              []catalog.ProjectView
	localArts             []artifacts.Artifact
	hubURL                string
	hubName               string
	hubVersion            string
	machineName           string
	auth                  coreui.AuthState
	theme                 coreui.ThemeMode
	cookiesOn             bool
	artifactsOn           bool
	artPublicBind         string
	artPublicURL          string
	artBindLocked         bool
	artPubLocked          bool
	pairCode              string
	pairCommand           string
	pairDeepLink          string
	skillUpdatesCheckedAt int64
	skillUpdateStatuses   map[string]SkillUpdateStatus
	params                url.Values
	query                 string
	tab                   string
	threadID              string
	show                  string
	project               string
	machine               string
	scope                 string
	host                  string
	nowUnix               int64
}

func (c *buildContext) param(key string) string {
	if c.params == nil {
		return ""
	}
	return strings.TrimSpace(c.params.Get(key))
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
		params:      qVals,
		query:       strings.TrimSpace(qVals.Get("q")),
		tab:         strings.TrimSpace(qVals.Get("tab")),
		threadID:    strings.TrimSpace(qVals.Get("thread")),
		show:        strings.TrimSpace(qVals.Get("show")),
		project:     strings.TrimSpace(qVals.Get("project")),
		machine:     strings.TrimSpace(qVals.Get("machine")),
		scope:       strings.TrimSpace(qVals.Get("scope")),
		host:        strings.TrimSpace(qVals.Get("host")),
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
	var dismissedFlags map[string]struct{}
	var harnesses []catalog.HarnessView
	var projects []catalog.ProjectView
	if snap != nil {
		if snap.Catalog != nil {
			cat = snap.Catalog
		}
		outside = snap.Outside
		dismissedFlags = snap.DismissedFlags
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
	if threadID == "" {
		threadID = strings.TrimSpace(qVals.Get("need"))
	}

	ctx := &buildContext{
		live:                  true,
		state:                 in.State,
		cat:                   cat,
		outside:               &outside,
		dismissedFlags:        dismissedFlags,
		harnesses:             harnesses,
		projects:              projects,
		hubURL:                hubURL,
		hubName:               hubName,
		hubVersion:            in.HubVersion,
		auth:                  auth,
		theme:                 theme,
		cookiesOn:             cookiesOn,
		artifactsOn:           artifactsOn,
		artPublicBind:         in.ArtifactPublicBind,
		artPublicURL:          in.ArtifactPublicURL,
		artBindLocked:         in.ArtifactBindLocked,
		artPubLocked:          in.ArtifactPubLocked,
		pairCode:              in.PairCode,
		pairCommand:           in.PairCommand,
		pairDeepLink:          in.PairDeepLink,
		skillUpdatesCheckedAt: in.SkillUpdatesCheckedAt,
		skillUpdateStatuses:   in.SkillUpdateStatuses,
		params:                qVals,
		query:                 strings.TrimSpace(qVals.Get("q")),
		tab:                   tab,
		threadID:              threadID,
		show:                  strings.TrimSpace(qVals.Get("show")),
		project:               strings.TrimSpace(qVals.Get("project")),
		machine:               strings.TrimSpace(qVals.Get("machine")),
		scope:                 strings.TrimSpace(qVals.Get("scope")),
		host:                  strings.TrimSpace(qVals.Get("host")),
		nowUnix:               nowUnix,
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
	hasBoard := false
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
		item := coreui.NavItem{
			ID:     r.ID,
			Label:  r.Title,
			Route:  r.Path,
			Stripe: r.Stripe,
			Icon:   r.Icon,
			Group:  r.Group,
			Active: hasMeta && activeMeta.ID == r.ID,
		}
		switch r.ID {
		case "board":
			hasBoard = true
			item.Stripe = "board"
			if cnt := c.boardNeedsCount(); cnt > 0 {
				item.Count = cnt
				item.BadgeTone = coreui.ToneWarn
			}
		case "skills":
			item.Sep = hasBoard
		case "machines":
			item.Sep = true
		}
		nav = append(nav, item)
	}
	auth := c.auth
	if availVer, ok := c.settingsHubUpdateAvailable(); ok {
		auth.UpdateAvailable = true
		auth.UpdateVersion = availVer
	} else {
		auth.UpdateAvailable = false
		auth.UpdateVersion = ""
	}
	return coreui.Shell{
		Nav:         nav,
		Auth:        auth,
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

func (c *buildContext) waitingProposals() []hubapi.StoredProposal {
	if !c.live || c.state == nil || c.state.Writer == nil || c.state.Writer.Proposals == nil {
		return nil
	}
	return dedupePendingProposals(c.state.Writer.Proposals.Waiting())
}

func (c *buildContext) waitingProposalCount() int {
	return len(c.waitingProposals())
}

func (c *buildContext) waitingMemoryProposals() []hubapi.StoredProposal {
	all := c.waitingProposals()
	var out []hubapi.StoredProposal
	for _, p := range all {
		if p.Proposal.Kind == catalog.ProposalNote {
			out = append(out, p)
		}
	}
	return out
}

func proposalDedupeKey(p hubapi.StoredProposal, files []hubapi.DecodedProposalFile) string {
	h := sha256.New()
	var lenBuf [8]byte
	writeBytes := func(b []byte) {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(b)))
		h.Write(lenBuf[:])
		h.Write(b)
	}
	writeStr := func(s string) {
		writeBytes([]byte(s))
	}
	writeBool := func(v bool) {
		if v {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
	}
	writeStr(string(p.Proposal.Kind))
	writeStr(p.Machine)
	writeStr(p.Proposal.Name)
	writeStr(p.Proposal.Found)
	if p.Proposal.Project != nil {
		writeBool(true)
		writeStr(string(*p.Proposal.Project))
	} else {
		writeBool(false)
	}
	if p.EditTarget != nil {
		writeBool(true)
		writeStr(p.EditTarget.Repo)
		writeStr(string(p.EditTarget.Project))
	} else {
		writeBool(false)
	}
	if p.HookBase != nil {
		writeBool(true)
		writeStr(*p.HookBase)
	} else {
		writeBool(false)
	}
	writeBool(p.IsAgent())
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(files)))
	h.Write(lenBuf[:])
	for _, f := range files {
		writeStr(f.Path)
		writeBytes(f.Data)
		writeBool(f.Executable)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func dedupePendingProposals(waiting []hubapi.StoredProposal) []hubapi.StoredProposal {
	if len(waiting) == 0 {
		return nil
	}
	sorted := make([]hubapi.StoredProposal, len(waiting))
	copy(sorted, waiting)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].ReceivedAt > sorted[j].ReceivedAt
	})
	out := make([]hubapi.StoredProposal, 0, len(sorted))
	seen := make(map[string]struct{}, len(sorted))
	for _, p := range sorted {
		if files, dErr := p.DecodeFiles(); dErr == nil {
			dKey := proposalDedupeKey(p, files)
			if _, dup := seen[dKey]; dup {
				continue
			}
			seen[dKey] = struct{}{}
		}
		out = append(out, p)
	}
	return out
}

func riskSummary(flags []scan.Flag) string {
	var labels []string
	seen := make(map[string]struct{}, len(flags))
	for _, f := range flags {
		if _, ok := seen[f.Label]; !ok {
			seen[f.Label] = struct{}{}
			labels = append(labels, f.Label)
		}
	}
	switch len(labels) {
	case 0:
		return ""
	case 1:
		return labels[0]
	default:
		return fmt.Sprintf("%s and %d more", labels[0], len(labels)-1)
	}
}

func isItalicOpenBoundary(s string, i int) bool {
	if i == 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(s[:i])
	return unicode.IsSpace(prev) || strings.ContainsRune("([{\"'“‘—–·>", prev)
}

func isItalicCloseBoundary(s string, j int) bool {
	if j+1 >= len(s) {
		return true
	}
	next, size := utf8.DecodeRuneInString(s[j+1:])
	if unicode.IsSpace(next) || strings.ContainsRune(")]}\"'”’!?,;:—–·…", next) {
		return true
	}
	if next == '.' {
		if j+1+size >= len(s) {
			return true
		}
		afterDot, _ := utf8.DecodeRuneInString(s[j+1+size:])
		return unicode.IsSpace(afterDot) || strings.ContainsRune(")]}\"'”’!?,;:—–·…", afterDot)
	}
	return false
}

func stripInlineMarkdown(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for {
		openBr := strings.IndexByte(s, '[')
		if openBr < 0 {
			break
		}
		mid := strings.Index(s[openBr+1:], "](")
		if mid < 0 {
			break
		}
		mid += openBr + 1
		closeParen := strings.IndexByte(s[mid+2:], ')')
		if closeParen < 0 {
			break
		}
		closeParen += mid + 2
		s = s[:openBr] + s[openBr+1:mid] + s[closeParen+1:]
	}
	s = strings.ReplaceAll(s, "```", "")
	s = strings.ReplaceAll(s, "`", "")
	for {
		start := strings.Index(s, "**")
		if start < 0 {
			break
		}
		end := strings.Index(s[start+2:], "**")
		if end < 0 {
			break
		}
		end += start + 2
		s = s[:start] + s[start+2:end] + s[end+2:]
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '*' && i+1 < len(s) && s[i+1] != ' ' && s[i+1] != '\t' && s[i+1] != '*' && isItalicOpenBoundary(s, i) {
			end := -1
			for j := i + 1; j < len(s); j++ {
				if s[j] == '*' && s[j-1] != ' ' && s[j-1] != '\t' && isItalicCloseBoundary(s, j) {
					end = j
					break
				}
			}
			if end > i+1 {
				b.WriteString(s[i+1 : end])
				i = end + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return strings.TrimSpace(b.String())
}

func formatRelTime(ts uint64, nowUnix int64) string {
	if ts == 0 {
		return ""
	}
	tsSigned := int64(ts) // #nosec G115 -- unix timestamp in range
	if nowUnix <= tsSigned {
		return "just now"
	}
	diff := nowUnix - tsSigned
	switch {
	case diff < 60:
		return "just now"
	case diff < 3600:
		m := diff / 60
		if m == 1 {
			return "1m ago"
		}
		return fmt.Sprintf("%dm ago", m)
	case diff < 86400:
		h := diff / 3600
		if h == 1 {
			return "1h ago"
		}
		return fmt.Sprintf("%dh ago", h)
	default:
		d := diff / 86400
		if d == 1 {
			return "1d ago"
		}
		return fmt.Sprintf("%dd ago", d)
	}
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

func (c *buildContext) pairedClients() []hubapi.Client {
	if !c.live || c.state == nil || c.state.Writer == nil || c.state.Writer.Clients == nil {
		return nil
	}
	return c.state.Writer.Clients.List()
}

func (c *buildContext) allMachineNames() []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(n string) {
		n = strings.TrimSpace(n)
		if n == "" {
			return
		}
		low := strings.ToLower(n)
		if _, ok := seen[low]; ok {
			return
		}
		seen[low] = struct{}{}
		out = append(out, n)
	}
	if c.hubName != "" {
		add(c.hubName)
	}
	if c.live && c.state != nil {
		for _, m := range c.state.KnownMachines() {
			add(m)
		}
		for _, cl := range c.pairedClients() {
			add(cl.Machine)
		}
	} else if c.machineName != "" {
		add(c.machineName)
	}
	return out
}

func (c *buildContext) scopePicker(route string, includeAgents bool) *coreui.SelectPicker {
	opts := []coreui.FieldOption{{Value: "global", Label: "Global"}}
	seenProj := map[string]struct{}{}
	for _, p := range c.projects {
		slug := strings.TrimSpace(p.Project.String())
		if slug == "" {
			continue
		}
		if _, ok := seenProj[slug]; ok {
			continue
		}
		seenProj[slug] = struct{}{}
		opts = append(opts, coreui.FieldOption{Value: slug, Label: slug})
	}
	if includeAgents {
		for _, ws := range c.cat.Workspaces {
			slug := ws.Config.Slug.String()
			if slug == "" {
				continue
			}
			label := ws.Config.EffectiveDisplayName()
			opts = append(opts, coreui.FieldOption{Value: "agent:" + slug, Label: "Agent: " + label})
		}
	}
	sel := c.scope
	if sel == "" {
		sel = "global"
	}
	return &coreui.SelectPicker{
		Name:     "scope",
		Label:    "Showing",
		Selected: sel,
		Options:  opts,
		Route:    route,
	}
}

func (c *buildContext) machinePicker(route string) *coreui.SelectPicker {
	opts := []coreui.FieldOption{{Value: "", Label: "All machines"}}
	for _, m := range c.allMachineNames() {
		opts = append(opts, coreui.FieldOption{Value: m, Label: m})
	}
	return &coreui.SelectPicker{
		Name:     "machine",
		Label:    "on",
		Selected: c.machine,
		Options:  opts,
		Route:    route,
	}
}

func (c *buildContext) waitingProposalsOfKind(kind catalog.ProposalKind) []hubapi.StoredProposal {
	all := c.waitingProposals()
	var out []hubapi.StoredProposal
	for _, p := range all {
		if p.Proposal.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

func (c *buildContext) isFlagDismissed(target hubapi.AckTarget) bool {
	if c.dismissedFlags == nil {
		return false
	}
	_, ok := c.dismissedFlags[target.Key()]
	return ok
}

func (c *buildContext) buildRiskSection(flags []scan.Flag, target hubapi.AckTarget, backRoute string) *coreui.Section {
	if len(flags) == 0 {
		return nil
	}
	dismissed := c.isFlagDismissed(target)
	rows := make([]coreui.ListRow, 0, len(flags))
	for i, fl := range flags {
		title := fl.Label
		if place := fl.Place(); place != "" {
			title = place + " · " + fl.Label
		}
		tone := coreui.ToneWarn
		if dismissed {
			tone = coreui.ToneNeutral
		}
		rows = append(rows, coreui.ListRow{
			ID:         fmt.Sprintf("risk-%d", i),
			Title:      title,
			Subtitle:   fl.Reason,
			StatusTone: tone,
			Muted:      dismissed,
		})
	}
	var actions []coreui.Action
	if c.live {
		if dismissed {
			actions = append(actions, coreui.Action{
				ID:                 "risk_ack",
				Label:              "Restore flag",
				Kind:               coreui.ActionMutate,
				Target:             target.Key(),
				Payload:            map[string]string{"key": target.Key(), "mode": "restore", "back": backRoute},
				RequiresEditUnlock: true,
			})
		} else {
			actions = append(actions, coreui.Action{
				ID:                 "risk_ack",
				Label:              "Dismiss flag",
				Kind:               coreui.ActionMutate,
				Target:             target.Key(),
				Payload:            map[string]string{"key": target.Key(), "mode": "dismiss", "back": backRoute},
				RequiresEditUnlock: true,
			})
		}
	}
	title := "Risk"
	if dismissed {
		title = "Risk (dismissed)"
	}
	return &coreui.Section{
		ID:          "risk",
		Title:       title,
		Count:       len(rows),
		Description: riskSummary(flags),
		Rows:        rows,
		Actions:     actions,
	}
}

func skillHarnessesList() []kernel.HarnessKind {
	var out []kernel.HarnessKind
	for _, k := range kernel.AllHarnesses() {
		if k.IsHost() || k == kernel.HarnessClaudeDesktop {
			continue
		}
		out = append(out, k)
	}
	return out
}

func formatHumanBytes(n uint64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
	}
}

func extractWikiLinks(body string) []string {
	var out []string
	seen := map[string]struct{}{}
	rest := body
	for {
		start := strings.Index(rest, "[[")
		if start < 0 {
			break
		}
		after := rest[start+2:]
		end := strings.Index(after, "]]")
		if end < 0 {
			break
		}
		raw := strings.TrimSpace(after[:end])
		if pipe := strings.IndexByte(raw, '|'); pipe >= 0 {
			raw = strings.TrimSpace(raw[:pipe])
		}
		if hash := strings.IndexByte(raw, '#'); hash >= 0 {
			raw = strings.TrimSpace(raw[:hash])
		}
		raw = strings.TrimSuffix(strings.TrimPrefix(raw, "/"), ".md")
		if raw != "" && !strings.ContainsAny(raw, "\r\n") {
			if _, ok := seen[raw]; !ok {
				seen[raw] = struct{}{}
				out = append(out, raw)
			}
		}
		rest = after[end+2:]
	}
	return out
}
