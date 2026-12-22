package hubapi

import (
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func makeWireCookie(domain, name, value string, expires int64) cookies.WireCookie {
	exp := expires
	return cookies.WireCookie{
		Meta: cookies.CookieMeta{
			CookieKey: cookies.CookieKey{Domain: domain, Name: name, Path: "/"},
			HostOnly:  true,
			Secure:    true,
			HTTPOnly:  true,
			SameSite:  cookies.SameSiteLax,
			Expires:   &exp,
		},
		Value: kernel.NewSecretString(value),
	}
}

func mustCookieIndex(t *testing.T, ch *CookieHub) cookies.CookieIndex {
	t.Helper()
	idx, err := ch.Index()
	if err != nil {
		t.Fatalf("Index: %v", err)
	}
	return idx
}

func TestCookieHubRevokePurgeWhereSetRoleSetModeAndOffVsRevokeAll(t *testing.T) {
	ch, err := OpenCookieHub(t.TempDir(), testOrigin, nil)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	if err = ch.On(); err != nil {
		t.Fatalf("On: %v", err)
	}
	if err = ch.Keep("example.com", nil); err != nil {
		t.Fatalf("Keep example.com: %v", err)
	}
	if err = ch.Keep("other.test", nil); err != nil {
		t.Fatalf("Keep other.test: %v", err)
	}
	chrome := cookies.BrowserChrome
	if err = ch.SetRole("src-1", cookies.RoleSource, &chrome); err != nil {
		t.Fatalf("SetRole src-1: %v", err)
	}
	if err = ch.SetRole("src-2", cookies.RoleSource, &chrome); err != nil {
		t.Fatalf("SetRole src-2: %v", err)
	}
	if err = ch.SetRole("sink-1", cookies.RoleSink, nil); err != nil {
		t.Fatalf("SetRole sink-1: %v", err)
	}

	future := time.Now().Unix() + 3600
	src1Cookies := []cookies.WireCookie{
		makeWireCookie("example.com", "a", "val-root", future),
		makeWireCookie("api.example.com", "b", "val-sub", future),
		makeWireCookie("app.example.com", "c", "val-app", future),
	}
	if _, err = ch.Sync("src-1", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true},
		Seen: []cookies.SeenDomain{
			{Domain: "example.com", Cookies: 1},
			{Domain: "api.example.com", Cookies: 1},
			{Domain: "app.example.com", Cookies: 1},
		},
		Cookies: &src1Cookies,
	}); err != nil {
		t.Fatalf("Sync src-1: %v", err)
	}
	src2Cookies := []cookies.WireCookie{
		makeWireCookie("other.test", "o", "val-other", future),
	}
	if _, err = ch.Sync("src-2", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true},
		Seen:     []cookies.SeenDomain{{Domain: "other.test", Cookies: 1}},
		Cookies:  &src2Cookies,
	}); err != nil {
		t.Fatalf("Sync src-2: %v", err)
	}

	// 1. Revoking example.com MUST purge example.com AND all matching subdomains with per-domain tombstones.
	if err = ch.Revoke("www.example.com", nil); err != nil {
		t.Fatalf("Revoke example.com: %v", err)
	}
	idx := mustCookieIndex(t, ch)
	for _, dom := range []string{"example.com", "api.example.com", "app.example.com"} {
		if _, exists := idx.Domains[dom]; exists {
			t.Fatalf("expected domain %s to be purged on Revoke", dom)
		}
		_, ok, vErr := ch.vault.Get(domainVaultKey(dom))
		if vErr != nil {
			t.Fatalf("vault.Get(%s): %v", dom, vErr)
		}
		if ok {
			t.Fatalf("expected vault entry for %s to be deleted on Revoke", dom)
		}
	}
	if _, exists := idx.Domains["other.test"]; !exists {
		t.Fatalf("unrelated domain other.test must remain stored")
	}
	domTombstones := map[string]bool{}
	for _, st := range idx.Tombstones {
		if td, ok := st.What.Value.(cookies.TombstoneDomain); ok {
			domTombstones[td.Domain] = true
		}
	}
	for _, dom := range []string{"example.com", "api.example.com", "app.example.com"} {
		if !domTombstones[dom] {
			t.Fatalf("expected per-domain tombstone for %s, got %+v", dom, domTombstones)
		}
	}

	// 2. SetRole(!Sources) MUST purge domains sourced by that client only.
	if err = ch.SetRole("src-2", cookies.RoleSink, nil); err != nil {
		t.Fatalf("SetRole src-2 -> Sink: %v", err)
	}
	idx = mustCookieIndex(t, ch)
	if _, exists := idx.Domains["other.test"]; exists {
		t.Fatalf("expected other.test sourced by src-2 to be purged when src-2 stopped sourcing")
	}

	// 3. SetMode(ModeAllowlist) from blocklist MUST purge stored domains whose DomainStatus != StatusKept.
	if err = ch.SetMode(cookies.ModeBlocklist); err != nil {
		t.Fatalf("SetMode blocklist: %v", err)
	}
	if err = ch.SetRole("src-2", cookies.RoleSource, &chrome); err != nil {
		t.Fatalf("SetRole src-2 -> Source: %v", err)
	}
	blocklistCookies := []cookies.WireCookie{
		makeWireCookie("other.test", "o", "val-keep", future),
		makeWireCookie("unlisted.test", "u", "val-drop", future),
	}
	if _, err = ch.Sync("src-2", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true},
		Seen: []cookies.SeenDomain{
			{Domain: "other.test", Cookies: 1},
			{Domain: "unlisted.test", Cookies: 1},
		},
		Cookies: &blocklistCookies,
	}); err != nil {
		t.Fatalf("Sync blocklist: %v", err)
	}
	idx = mustCookieIndex(t, ch)
	if _, ok := idx.Domains["unlisted.test"]; !ok {
		t.Fatalf("expected unlisted.test stored under blocklist mode")
	}
	if err = ch.SetMode(cookies.ModeAllowlist); err != nil {
		t.Fatalf("SetMode allowlist: %v", err)
	}
	idx = mustCookieIndex(t, ch)
	if _, ok := idx.Domains["unlisted.test"]; ok {
		t.Fatalf("expected unlisted.test purged when switching back to allowlist")
	}
	if _, ok := idx.Domains["other.test"]; !ok {
		t.Fatalf("expected explicitly kept other.test to survive switching to allowlist")
	}

	// 4. Off() preserves Keep rules, resets all roles to RoleOff, clears Sink, empties vault/domains.
	if _, err = ch.Sync("sink-1", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Sink: true},
		Sink:     &cookies.SinkStatus{Browser: cookies.BrowserChrome, Open: true},
	}); err != nil {
		t.Fatalf("Sync sink-1: %v", err)
	}
	if err = ch.Off(); err != nil {
		t.Fatalf("Off: %v", err)
	}
	idx = mustCookieIndex(t, ch)
	if len(idx.Domains) != 0 {
		t.Fatalf("Off must clear stored domains, got %d", len(idx.Domains))
	}
	if v, ok := idx.Policy.RuleFor("other.test"); !ok || v != cookies.VerdictKeep {
		t.Fatalf("Off must preserve owner's Keep rule for other.test, got (%v, %v)", v, ok)
	}
	for id, m := range idx.Machines {
		if m.Role != cookies.RoleOff {
			t.Fatalf("Off must reset machine %s role to off, got %s", id, m.Role)
		}
		if m.Sink != nil {
			t.Fatalf("Off must clear machine %s sink status", id)
		}
	}

	// 5. RevokeAll() resets Policy.Mode = ModeAllowlist and turns Keep rules into Revoke.
	if err = ch.SetMode(cookies.ModeBlocklist); err != nil {
		t.Fatalf("SetMode blocklist: %v", err)
	}
	if _, err = ch.RevokeAll(); err != nil {
		t.Fatalf("RevokeAll: %v", err)
	}
	idx = mustCookieIndex(t, ch)
	if idx.Policy.Mode != cookies.ModeAllowlist {
		t.Fatalf("RevokeAll must reset mode to allowlist, got %s", idx.Policy.Mode)
	}
	if v, ok := idx.Policy.RuleFor("other.test"); !ok || v != cookies.VerdictRevoke {
		t.Fatalf("RevokeAll must convert other.test Keep rule to Revoke, got (%v, %v)", v, ok)
	}
}

func TestCookieHubSinkPullFilteringNoSelfLoopFutureSinceAndPurgeGoneDomains(t *testing.T) {
	ch, err := OpenCookieHub(t.TempDir(), testOrigin, nil)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	if err = ch.On(); err != nil {
		t.Fatalf("On: %v", err)
	}
	if err = ch.Keep("alpha.test", nil); err != nil {
		t.Fatalf("Keep alpha: %v", err)
	}
	if err = ch.Keep("beta.test", nil); err != nil {
		t.Fatalf("Keep beta: %v", err)
	}
	chrome := cookies.BrowserChrome
	if err = ch.SetRole("both-1", cookies.RoleBoth, &chrome); err != nil {
		t.Fatalf("SetRole both-1: %v", err)
	}
	if err = ch.SetRole("sink-1", cookies.RoleSink, nil); err != nil {
		t.Fatalf("SetRole sink-1: %v", err)
	}
	if err = ch.SetRole("src-only", cookies.RoleSource, &chrome); err != nil {
		t.Fatalf("SetRole src-only: %v", err)
	}

	soon := time.Now().Unix() + 3600
	batch := []cookies.WireCookie{
		makeWireCookie("alpha.test", "sid", "val-alpha", soon),
		makeWireCookie("beta.test", "sid", "val-beta", soon),
	}
	// RoleBoth pushes cookies -> MUST NOT get its own cookies looped back.
	bothAns, err := ch.Sync("both-1", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true, Sink: true},
		Since:    0,
		Seen: []cookies.SeenDomain{
			{Domain: "alpha.test", Cookies: 1},
			{Domain: "beta.test", Cookies: 1},
		},
		Cookies: &batch,
	})
	if err != nil {
		t.Fatalf("Sync both-1: %v", err)
	}
	if len(bothAns.Cookies) != 0 || len(bothAns.Domains) != 0 {
		t.Fatalf("RoleBoth must not receive its own cookies back, got domains=%v cookies=%d", bothAns.Domains, len(bothAns.Cookies))
	}

	// Non-sink machine MUST receive [TombstoneAll] and no cookies.
	srcAns, err := ch.Sync("src-only", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true},
	})
	if err != nil {
		t.Fatalf("Sync src-only: %v", err)
	}
	if len(srcAns.Delete) != 1 {
		t.Fatalf("non-sink must receive [TombstoneAll], got %+v", srcAns.Delete)
	}
	if _, ok := srcAns.Delete[0].Value.(cookies.TombstoneAll); !ok {
		t.Fatalf("expected TombstoneAll for non-sink, got %+v", srcAns.Delete[0])
	}

	// req.Since > Generation MUST be treated as Full: true.
	sinkAns, err := ch.Sync("sink-1", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Sink: true},
		Since:    999999,
	})
	if err != nil {
		t.Fatalf("Sync sink-1 future since: %v", err)
	}
	if !sinkAns.Full {
		t.Fatalf("expected req.Since > Generation to trigger Full=true")
	}
	if len(sinkAns.Cookies) != 2 {
		t.Fatalf("expected 2 cookies on full pull, got %d", len(sinkAns.Cookies))
	}

	// Inject an expired cookie directly into index metadata and verify sink pull filters it out.
	ch.mu.Lock()
	past := time.Now().Unix() - 10
	entry := ch.index.Domains["alpha.test"]
	entry.Cookies[0].Expires = &past
	ch.index.Domains["alpha.test"] = entry
	ch.mu.Unlock()

	filteredAns, err := ch.Sync("sink-1", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Sink: true},
		Since:    0,
	})
	if err != nil {
		t.Fatalf("Sync sink-1 expired filter: %v", err)
	}
	for _, c := range filteredAns.Cookies {
		if c.Meta.Domain == "alpha.test" {
			t.Fatalf("expired cookie for alpha.test must be filtered out on sink pull")
		}
	}

	// Partial snapshot omitting beta.test MUST NOT purge beta.test.
	onlyAlpha := []cookies.WireCookie{makeWireCookie("alpha.test", "sid", "val-alpha-2", soon)}
	if _, err = ch.Sync("both-1", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true, Sink: true},
		Partial:  true,
		Seen:     []cookies.SeenDomain{{Domain: "alpha.test", Cookies: 1}},
		Cookies:  &onlyAlpha,
	}); err != nil {
		t.Fatalf("partial Sync: %v", err)
	}
	idx := mustCookieIndex(t, ch)
	if _, exists := idx.Domains["beta.test"]; !exists {
		t.Fatalf("partial snapshot must not purge omitted domain beta.test")
	}

	// Full snapshot (!Partial) omitting beta.test MUST purge beta.test via purge_gone_domains.
	if _, err = ch.Sync("both-1", true, cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true, Sink: true},
		Partial:  false,
		Seen:     []cookies.SeenDomain{{Domain: "alpha.test", Cookies: 1}},
		Cookies:  &onlyAlpha,
	}); err != nil {
		t.Fatalf("full Sync: %v", err)
	}
	idx = mustCookieIndex(t, ch)
	if _, exists := idx.Domains["beta.test"]; exists {
		t.Fatalf("full snapshot must purge gone domain beta.test")
	}
	if _, seenExists := idx.Seen["beta.test"]; seenExists {
		t.Fatalf("full snapshot must prune empty Seen entry for beta.test, got %+v", idx.Seen["beta.test"])
	}
	if _, seenAlpha := idx.Seen["alpha.test"]; !seenAlpha {
		t.Fatalf("expected alpha.test to remain in Seen")
	}
}

func TestCookieHubConcurrentSyncAndRevokeRace(t *testing.T) {
	ch, err := OpenCookieHub(t.TempDir(), testOrigin, nil)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}
	if err = ch.On(); err != nil {
		t.Fatalf("On: %v", err)
	}
	if err = ch.Keep("race.test", nil); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	chrome := cookies.BrowserChrome
	if err = ch.SetRole("src", cookies.RoleSource, &chrome); err != nil {
		t.Fatalf("SetRole src: %v", err)
	}
	if err = ch.SetRole("sink", cookies.RoleSink, nil); err != nil {
		t.Fatalf("SetRole sink: %v", err)
	}

	future := time.Now().Unix() + 3600
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			cs := []cookies.WireCookie{makeWireCookie("race.test", "s", "v", future)}
			if _, sErr := ch.Sync("src", true, cookies.SyncRequest{
				Protocol: cookies.Protocol,
				Consent:  cookies.Consent{Source: true},
				Seen:     []cookies.SeenDomain{{Domain: "race.test", Cookies: 1}},
				Cookies:  &cs,
			}); sErr != nil {
				t.Errorf("src Sync: %v", sErr)
			}
		}()
		go func() {
			defer wg.Done()
			if _, sErr := ch.Sync("sink", true, cookies.SyncRequest{
				Protocol: cookies.Protocol,
				Consent:  cookies.Consent{Sink: true},
				Since:    0,
			}); sErr != nil {
				t.Errorf("sink Sync: %v", sErr)
			}
		}()
	}
	wg.Wait()
}
