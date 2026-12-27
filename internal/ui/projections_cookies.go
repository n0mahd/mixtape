package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/hubapi"
)

// CookiesProjectionInput configures the canonical Cookies-ON projection
// shared by Web Hub (internal/web/board_cookies_machines_settings.go) and
// Desktop (internal/ui/screens_extended.go).
type CookiesProjectionInput struct {
	Index           cookies.CookieIndex
	HubHost         string
	Clients         []hubapi.Client
	Query           string
	Show            string
	DesktopV2       bool
	DesktopClientID string
	NowUnix         int64
}

// CookieHintProjection describes an actionable status hint for a machine or group of machines.
type CookieHintProjection struct {
	Text             string
	DesktopAction    string
	Command          string
	SecondaryCommand string
	Warn             bool
}

// CookieBrowserChoice is one selectable browser option for a sharing machine.
type CookieBrowserChoice struct {
	Value    string
	Label    string
	Selected bool
}

// CookieMachineProjection is the canonical view model for one paired machine on /cookies.
type CookieMachineProjection struct {
	ID              string
	Name            string
	Role            string
	IsSource        bool
	IsSink          bool
	ConsentSource   bool
	SinkLine        string
	SelectedBrowser string
	Browsers        []CookieBrowserChoice
	Hint            *CookieHintProjection
}

// CookieShowTabProjection is one filter tab in the Domains toolbar.
type CookieShowTabProjection struct {
	Value          string
	Label          string
	Count          int
	LabelWithCount string
	Active         bool
}

// CookieDomainProjection is the canonical view model for one domain row on /cookies.
type CookieDomainProjection struct {
	Domain  string
	InVault bool
	Source  string
	Sinks   string
	Synced  string
	New     bool
	Count   int
	Status  cookies.Status
	HasRule bool
	Cookies []cookies.CookieMeta
}

// CookieDiscoveredProjection is one read-only discovered domain from sharing browsers.
type CookieDiscoveredProjection struct {
	Domain   string
	Machines []string
	Browsers []string
}

// CookiesProjection is the single-source Cookies-ON projection consumed by both
// Web HTML and Desktop JSON Screen builders.
type CookiesProjection struct {
	Machines       []CookieMachineProjection
	SharedHints    []CookieHintProjection
	SourcesWaiting bool

	Mode      cookies.Mode
	Blocklist bool
	HubHost   string

	KeptCount      int
	NotSyncedCount int
	RevokedCount   int
	AllCount       int
	CookiesKept    int
	Totals         string

	Query         string
	EffectiveShow string
	Tabs          []CookieShowTabProjection
	Domains       []CookieDomainProjection
	Discovered    []CookieDiscoveredProjection
}

// ProjectCookies builds the canonical Cookies-ON projection from CookieIndex,
// paired clients, and filter parameters.
func ProjectCookies(in CookiesProjectionInput) CookiesProjection {
	nowUnix := in.NowUnix
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	idx := in.Index
	hubHost := strings.TrimSpace(in.HubHost)
	q := strings.TrimSpace(in.Query)
	rawShow := strings.TrimSpace(in.Show)

	clients := in.Clients
	nameCount := make(map[string]int, len(clients))
	for _, cl := range clients {
		nameCount[cl.Machine]++
	}

	type sinkHintKey struct {
		kind string // "not_listening" | "ready"
		port uint16
	}
	type hintMeta struct {
		sinkKey *sinkHintKey
	}

	machines := make([]CookieMachineProjection, 0, len(clients))
	hintMetas := make([]hintMeta, 0, len(clients))
	sourcesWaiting := false

	for _, cl := range clients {
		rCfg := idx.Machines[cl.ID]
		role := string(rCfg.Role)
		if role == "" {
			role = string(cookies.RoleOff)
		}
		consentSource := rCfg.Consent.Source
		displayName := cl.Machine
		if nameCount[cl.Machine] > 1 {
			displayName = fmt.Sprintf("%s · %s", cl.Machine, cl.User)
		}
		isThisDesktop := in.DesktopV2 && in.DesktopClientID != "" && in.DesktopClientID == cl.ID
		isSource := role == string(cookies.RoleSource) || role == string(cookies.RoleBoth)
		isSink := role == string(cookies.RoleSink) || role == string(cookies.RoleBoth)

		var hint *CookieHintProjection
		var sk *sinkHintKey

		if role != string(cookies.RoleOff) {
			switch {
			case isSource && !consentSource:
				if isThisDesktop {
					hint = &CookieHintProjection{
						Text:          "Approve sharing sign-ins on this machine to start syncing.",
						DesktopAction: "Share sign-ins from this machine",
						Command:       "mxtp cookies enable --source",
					}
				} else {
					hint = &CookieHintProjection{
						Text:    fmt.Sprintf("Waiting for %s to approve sharing. Open Mixtape Desktop on %s → This machine → Share this browser's sign-ins.", displayName, displayName),
						Command: "mxtp cookies enable --source",
					}
				}
			case isSource && consentSource && rCfg.Source != nil:
				hint = projectCookieSourceHint(*rCfg.Source)
			}
			if hint == nil && isSink {
				switch {
				case rCfg.Sink != nil && !rCfg.Sink.Open:
					port := uint16(9223)
					if rCfg.Sink.CDPPort != nil {
						port = *rCfg.Sink.CDPPort
					}
					sk = &sinkHintKey{kind: "not_listening", port: port}
					if isThisDesktop {
						hint = &CookieHintProjection{
							Text:             fmt.Sprintf("No synced browser listening on this machine (port %d).", port),
							DesktopAction:    "Open synced browser",
							Command:          "mxtp cookies launch",
							SecondaryCommand: "mxtp cookies launch --headless",
						}
					} else {
						hint = &CookieHintProjection{
							Text:             fmt.Sprintf("No synced browser listening on %s (port %d). Open it in Mixtape Desktop → This machine on desktop, or run it headless on servers.", displayName, port),
							Command:          "mxtp cookies launch",
							SecondaryCommand: "mxtp cookies launch --headless",
						}
					}
				case rCfg.Sink == nil:
					sk = &sinkHintKey{kind: "ready"}
					if isThisDesktop {
						hint = &CookieHintProjection{
							Text:             "Ready to receive once a synced browser is running on this machine.",
							DesktopAction:    "Open synced browser",
							Command:          "mxtp cookies launch",
							SecondaryCommand: "mxtp cookies launch --headless",
						}
					} else {
						hint = &CookieHintProjection{
							Text:             fmt.Sprintf("Ready to receive on %s. Open a synced browser in Mixtape Desktop → This machine on desktop, or run it headless on servers.", displayName),
							Command:          "mxtp cookies launch",
							SecondaryCommand: "mxtp cookies launch --headless",
						}
					}
				}
			}
		}
		if isSource && hint != nil {
			sourcesWaiting = true
		}

		selectedBrowser := ""
		if rCfg.Browser != nil {
			selectedBrowser = rCfg.Browser.Slug()
		}
		browsers := make([]CookieBrowserChoice, 0, len(rCfg.Browsers)+2)
		browsers = append(browsers, CookieBrowserChoice{
			Value:    "",
			Label:    "Any browser",
			Selected: rCfg.Browser == nil,
		})
		seenB := make(map[cookies.Browser]bool, len(rCfg.Browsers)+1)
		for _, b := range rCfg.Browsers {
			if seenB[b] {
				continue
			}
			seenB[b] = true
			browsers = append(browsers, CookieBrowserChoice{
				Value:    b.Slug(),
				Label:    b.Name(),
				Selected: rCfg.Browser != nil && *rCfg.Browser == b,
			})
		}
		if rCfg.Browser != nil && !seenB[*rCfg.Browser] {
			b := *rCfg.Browser
			browsers = append(browsers, CookieBrowserChoice{
				Value:    b.Slug(),
				Label:    b.Name(),
				Selected: true,
			})
		}

		sinkLine := ""
		if isSink && (sk == nil || sk.kind != "not_listening") {
			sinkLine = cookieSinkLineFor(rCfg.Sink, nowUnix)
		}

		machines = append(machines, CookieMachineProjection{
			ID:              cl.ID,
			Name:            displayName,
			Role:            role,
			IsSource:        isSource,
			IsSink:          isSink,
			ConsentSource:   consentSource,
			SinkLine:        sinkLine,
			SelectedBrowser: selectedBrowser,
			Browsers:        browsers,
			Hint:            hint,
		})
		hintMetas = append(hintMetas, hintMeta{sinkKey: sk})
	}

	// Consolidate identical sink-browser hints shared across 2+ remote machines.
	groups := make(map[sinkHintKey][]int)
	var groupKeys []sinkHintKey
	for i, row := range machines {
		if row.Hint != nil && row.Hint.DesktopAction == "" && hintMetas[i].sinkKey != nil {
			k := *hintMetas[i].sinkKey
			if _, exists := groups[k]; !exists {
				groupKeys = append(groupKeys, k)
			}
			groups[k] = append(groups[k], i)
		}
	}
	var sharedHints []CookieHintProjection
	for _, k := range groupKeys {
		idxs := groups[k]
		if len(idxs) < 2 {
			continue
		}
		names := make([]string, 0, len(idxs))
		for _, idxRow := range idxs {
			names = append(names, machines[idxRow].Name)
			machines[idxRow].Hint = nil
			if k.kind == "not_listening" {
				machines[idxRow].SinkLine = "Browser not listening"
			}
		}
		list := strings.Join(names, ", ")
		var text string
		if k.kind == "not_listening" {
			text = fmt.Sprintf("No synced browser listening on %s (port %d). Open it in Mixtape Desktop → This machine on desktop, or run it headless on servers.", list, k.port)
		} else {
			text = fmt.Sprintf("Ready to receive on %s. Open a synced browser in Mixtape Desktop → This machine on desktop, or run it headless on servers.", list)
		}
		sharedHints = append(sharedHints, CookieHintProjection{
			Text:             text,
			Command:          "mxtp cookies launch",
			SecondaryCommand: "mxtp cookies launch --headless",
		})
	}

	mode := idx.Policy.EffectiveMode()
	blocklist := mode == cookies.ModeBlocklist
	var hardHosts []string
	if hubHost != "" {
		hardHosts = []string{hubHost}
	}

	sinkIDs := make([]string, 0, len(clients))
	for _, cl := range clients {
		m := idx.Machines[cl.ID]
		if m.Role == cookies.RoleSink || m.Role == cookies.RoleBoth {
			sinkIDs = append(sinkIDs, cl.ID)
		}
	}
	sort.Strings(sinkIDs)
	sinkNames := make([]string, 0, len(sinkIDs))
	for _, id := range sinkIDs {
		sinkNames = append(sinkNames, cookieMachineNameFor(clients, id))
	}
	sinksStr := strings.Join(sinkNames, ", ")

	domainNames := cookies.DomainUniverse(idx)
	keptCount, notSyncedCount, revokedCount, cookiesKept := 0, 0, 0, 0
	allDomains := make([]CookieDomainProjection, 0, len(domainNames))
	for _, domain := range domainNames {
		st := idx.Policy.DomainStatus(domain, hardHosts)
		entry, inVault := idx.Domains[domain]
		seen, hasSeen := idx.Seen[domain]

		switch st {
		case cookies.StatusKept:
			keptCount++
			if inVault {
				cookiesKept += len(entry.Cookies)
			}
		case cookies.StatusRevoked:
			revokedCount++
		case cookies.StatusNotSynced:
			notSyncedCount++
		default:
			notSyncedCount++
		}

		isNew := blocklist && st == cookies.StatusNotSynced && hasSeen && !seen.Reviewed && len(seen.By) > 0
		count := 0
		source := ""
		synced := ""
		var cookieMetas []cookies.CookieMeta
		if inVault {
			count = len(entry.Cookies)
			source = cookieMachineNameFor(clients, entry.Source)
			if entry.Updated > 0 {
				synced = formatRelTime(uint64(entry.Updated), nowUnix)
			}
			cookieMetas = entry.Cookies
		} else if hasSeen {
			var maxSeen uint32
			ids := make([]string, 0, len(seen.By))
			for id, n := range seen.By {
				ids = append(ids, id)
				if n > maxSeen {
					maxSeen = n
				}
			}
			sort.Strings(ids)
			names := make([]string, 0, len(ids))
			for _, id := range ids {
				names = append(names, cookieMachineNameFor(clients, id))
			}
			count = int(maxSeen)
			source = strings.Join(names, ", ")
		}

		hasRule := false
		for _, rule := range idx.Policy.Rules {
			if strings.EqualFold(rule.Pattern, domain) {
				hasRule = true
				break
			}
		}
		if !hasRule {
			for _, k := range idx.Policy.Revoked {
				if strings.EqualFold(k.Domain, domain) {
					hasRule = true
					break
				}
			}
		}
		rowSinks := ""
		if st == cookies.StatusKept {
			rowSinks = sinksStr
		}
		allDomains = append(allDomains, CookieDomainProjection{
			Domain:  domain,
			InVault: inVault,
			Source:  source,
			Sinks:   rowSinks,
			Synced:  synced,
			New:     isNew,
			Count:   count,
			Status:  st,
			HasRule: hasRule,
			Cookies: cookieMetas,
		})
	}

	sort.Slice(allDomains, func(i, j int) bool {
		ri, rj := cookieStatusRankOf(allDomains[i].Status), cookieStatusRankOf(allDomains[j].Status)
		if ri != rj {
			return ri < rj
		}
		return allDomains[i].Domain < allDomains[j].Domain
	})

	show := rawShow
	validShow := show == "all" || show == "kept" || show == "revoked" ||
		(show == "not" && notSyncedCount > 0) ||
		(show == "new" && blocklist)
	if !validShow {
		if q == "" && keptCount > 0 {
			show = "kept"
		} else {
			show = "all"
		}
	}

	tabs, effectiveShow := projectCookieShowTabs(show, blocklist, keptCount, notSyncedCount, revokedCount, len(allDomains))

	qLow := strings.ToLower(q)
	var filtered []CookieDomainProjection
	for _, row := range allDomains {
		if qLow != "" && !strings.Contains(strings.ToLower(row.Domain), qLow) {
			matchedCookie := false
			for _, cm := range row.Cookies {
				if strings.Contains(strings.ToLower(cm.Name), qLow) {
					matchedCookie = true
					break
				}
			}
			if !matchedCookie {
				continue
			}
		}
		switch effectiveShow {
		case "kept":
			if row.Status != cookies.StatusKept {
				continue
			}
		case "not":
			if row.Status != cookies.StatusNotSynced {
				continue
			}
		case "revoked":
			if row.Status != cookies.StatusRevoked {
				continue
			}
		case "new":
			if !row.New {
				continue
			}
		}
		filtered = append(filtered, row)
	}

	discovered := projectDiscoveredCookieRows(idx, hubHost, clients, qLow)

	return CookiesProjection{
		Machines:       machines,
		SharedHints:    sharedHints,
		SourcesWaiting: sourcesWaiting,
		Mode:           mode,
		Blocklist:      blocklist,
		HubHost:        hubHost,
		KeptCount:      keptCount,
		NotSyncedCount: notSyncedCount,
		RevokedCount:   revokedCount,
		AllCount:       len(allDomains),
		CookiesKept:    cookiesKept,
		Totals:         fmt.Sprintf("%s · %s", countLabel(keptCount, "domain", "domains"), countLabel(cookiesKept, "cookie", "cookies")),
		Query:          q,
		EffectiveShow:  effectiveShow,
		Tabs:           tabs,
		Domains:        filtered,
		Discovered:     discovered,
	}
}

func projectCookieShowTabs(show string, blocklist bool, kept, notSynced, revoked, all int) ([]CookieShowTabProjection, string) {
	type tabCount struct {
		val   string
		label string
		n     int
	}
	counts := []tabCount{{val: "kept", label: "Synced", n: kept}}
	if notSynced > 0 {
		counts = append(counts, tabCount{val: "not", label: "Not synced", n: notSynced})
	}
	counts = append(counts,
		tabCount{val: "revoked", label: "Blocked", n: revoked},
		tabCount{val: "all", label: "All", n: all},
	)

	valid := blocklist && show == "new"
	if !valid {
		for _, c := range counts {
			if c.val == show {
				valid = true
				break
			}
		}
	}
	if !valid {
		show = "all"
	}

	tabs := make([]CookieShowTabProjection, 0, len(counts)+1)
	for _, c := range counts {
		lblCount := c.label
		if all > 0 {
			lblCount = fmt.Sprintf("%s (%d)", c.label, c.n)
		}
		tabs = append(tabs, CookieShowTabProjection{
			Value:          c.val,
			Label:          c.label,
			Count:          c.n,
			LabelWithCount: lblCount,
			Active:         c.val == show,
		})
	}
	if blocklist && show == "new" {
		tabs = append(tabs, CookieShowTabProjection{
			Value:          "new",
			Label:          "New",
			LabelWithCount: "New",
			Active:         true,
		})
	}
	return tabs, show
}

func projectCookieSourceHint(src cookies.SourceStatus) *CookieHintProjection {
	text, cmd := cookieSourceHintText(src)
	if text == "" {
		return nil
	}
	return &CookieHintProjection{
		Text:    text,
		Command: cmd,
		Warn:    true,
	}
}

func projectDiscoveredCookieRows(idx cookies.CookieIndex, hubHost string, clients []hubapi.Client, qLow string) []CookieDiscoveredProjection {
	if idx.Policy.EffectiveMode() == cookies.ModeBlocklist {
		return nil
	}
	var hard []string
	if hubHost != "" {
		hard = []string{hubHost}
	}
	type agg struct {
		machines map[string]struct{}
		browsers map[cookies.Browser]struct{}
	}
	grouped := make(map[string]*agg)
	for _, cl := range clients {
		if cl.Report == nil {
			continue
		}
		for _, item := range cl.Report.CookieDomainsDiscovered {
			domain, ok := cookies.NormalizeDiscoveredCookieDomain(item.Domain)
			if !ok {
				continue
			}
			if hubHost != "" && cookies.RuleMatches(hubHost, domain) {
				continue
			}
			if idx.Policy.DomainStatus(domain, hard) != cookies.StatusNotSynced {
				continue
			}
			if _, inVault := idx.Domains[domain]; inVault {
				continue
			}
			ruled := false
			for _, r := range idx.Policy.Rules {
				if cookies.RuleMatches(r.Pattern, domain) {
					ruled = true
					break
				}
			}
			if ruled {
				continue
			}
			entry := grouped[domain]
			if entry == nil {
				entry = &agg{
					machines: make(map[string]struct{}),
					browsers: make(map[cookies.Browser]struct{}),
				}
				grouped[domain] = entry
			}
			entry.machines[cl.Machine] = struct{}{}
			for _, b := range item.Browsers {
				entry.browsers[b] = struct{}{}
			}
		}
	}
	domains := make([]string, 0, len(grouped))
	for d := range grouped {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	out := make([]CookieDiscoveredProjection, 0, len(domains))
	for _, d := range domains {
		entry := grouped[d]
		if entry == nil {
			continue
		}
		machines := make([]string, 0, len(entry.machines))
		for m := range entry.machines {
			machines = append(machines, m)
		}
		sort.Strings(machines)
		browsers := make([]string, 0, len(entry.browsers))
		for b := range entry.browsers {
			browsers = append(browsers, b.Name())
		}
		sort.Strings(browsers)
		if qLow != "" {
			matched := strings.Contains(d, qLow)
			for _, m := range machines {
				if strings.Contains(strings.ToLower(m), qLow) {
					matched = true
					break
				}
			}
			if !matched {
				for _, b := range browsers {
					if strings.Contains(strings.ToLower(b), qLow) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, CookieDiscoveredProjection{
			Domain:   d,
			Machines: machines,
			Browsers: browsers,
		})
	}
	return out
}
