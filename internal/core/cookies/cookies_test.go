package cookies

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func testKey(domain, name string) CookieKey {
	return CookieKey{Domain: domain, Name: name, Path: "/"}
}

func testMeta(domain, name string) CookieMeta {
	exp := int64(2_000_000_000)
	return CookieMeta{
		CookieKey:    testKey(domain, name),
		HostOnly:     false,
		Secure:       true,
		HTTPOnly:     true,
		SameSite:     SameSiteLax,
		Expires:      &exp,
		BoundHint:    false,
		SourceScheme: SourceSchemeUnspecified,
	}
}

func TestNormalizeDomain(t *testing.T) {
	okCases := [][2]string{
		{".GitHub.com", "github.com"},
		{"github.com", "github.com"},
		{"a-b.example.co.uk", "a-b.example.co.uk"},
		{"xn--bcher-kva.example", "xn--bcher-kva.example"},
		{"intranet", "intranet"},
		{"1password.com", "1password.com"},
	}
	for _, tc := range okCases {
		got, err := NormalizeDomain(tc[0])
		if err != nil || got != tc[1] {
			t.Errorf("NormalizeDomain(%q) = (%q, %v), want (%q, nil)", tc[0], got, err, tc[1])
		}
	}
	for _, raw := range []string{
		"127.0.0.1", "10.0.0.8", ".192.168.1.1", "127.1",
		"[::1]", "::1", "fe80::1", "localhost", "app.localhost",
	} {
		var ce CookieError
		if _, err := NormalizeDomain(raw); !errors.As(err, &ce) || ce.Kind != ErrKindIPLiteral {
			t.Errorf("NormalizeDomain(%q) err = %v, want ErrKindIPLiteral", raw, err)
		}
	}
	longLabel := strings.Repeat("a", 64) + ".com"
	longDomain := strings.Repeat("abcdefghi.", 26) + "com"
	for _, raw := range []string{
		"", ".", "..github.com", "github..com", "github.com.",
		"-github.com", "github-.com", "git hub.com", "git_hub.com",
		"bücher.example", "github.com/path", longLabel, longDomain,
	} {
		var ce CookieError
		if _, err := NormalizeDomain(raw); !errors.As(err, &ce) || ce.Kind != ErrKindBadDomain {
			t.Errorf("NormalizeDomain(%q) err = %v, want ErrKindBadDomain", raw, err)
		}
	}
}

func TestCookieMetaValidate(t *testing.T) {
	if err := testMeta("github.com", "user_session").Validate(40); err != nil {
		t.Fatalf("valid meta rejected: %v", err)
	}
	cases := []struct {
		meta CookieMeta
		vlen int
		want ErrorKind
	}{
		{testMeta("GitHub.com", "a"), 1, ErrKindBadDomain},
		{testMeta("127.0.0.1", "a"), 1, ErrKindIPLiteral},
		{testMeta("github.com", ""), 1, ErrKindBadName},
		{testMeta("github.com", "a;b"), 1, ErrKindBadName},
		{testMeta("github.com", "a=b"), 1, ErrKindBadName},
		{testMeta("github.com", "a b"), 1, ErrKindBadName},
		{testMeta("github.com", "a\x01"), 1, ErrKindBadName},
		{testMeta("github.com", strings.Repeat("n", MaxName+1)), 1, ErrKindBadName},
		{testMeta("github.com", "abc"), MaxValue - 2, ErrKindTooLong},
	}
	for _, tc := range cases {
		var ce CookieError
		if err := tc.meta.Validate(tc.vlen); !errors.As(err, &ce) || ce.Kind != tc.want {
			t.Errorf("Validate(%+v, %d) = %v, want kind %v", tc.meta.CookieKey, tc.vlen, err, tc.want)
		}
	}
	if err := testMeta("github.com", "abc").Validate(MaxValue - 3); err != nil {
		t.Fatalf("boundary length failed: %v", err)
	}

	m := testMeta("github.com", "a")
	m.Path = "nope"
	var ce CookieError
	if err := m.Validate(1); !errors.As(err, &ce) || ce.Kind != ErrKindBadPath {
		t.Fatalf("expected BadPath for nope, got %v", err)
	}
	m.Path = "/" + strings.Repeat("p", MaxPath)
	if err := m.Validate(1); !errors.As(err, &ce) || ce.Kind != ErrKindBadPath {
		t.Fatalf("expected BadPath for long path, got %v", err)
	}
	m.Path = "/a\nb"
	if err := m.Validate(1); !errors.As(err, &ce) || ce.Kind != ErrKindBadPath {
		t.Fatalf("expected BadPath for newline, got %v", err)
	}

	m = testMeta("github.com", "a")
	m.SameSite = SameSiteNone
	m.Secure = false
	if err := m.Validate(1); !errors.As(err, &ce) || ce.Kind != ErrKindInsecureSameSiteNone {
		t.Fatalf("expected InsecureSameSiteNone, got %v", err)
	}

	m = testMeta("github.com", "__Host-x")
	if err := m.Validate(1); !errors.As(err, &ce) || ce.Kind != ErrKindBadPrefix {
		t.Fatalf("expected BadPrefix for __Host- without host_only, got %v", err)
	}
	m.HostOnly = true
	if err := m.Validate(1); err != nil {
		t.Fatalf("__Host- with host_only should succeed: %v", err)
	}
	m = testMeta("github.com", "__Secure-x")
	m.Secure = false
	if err := m.Validate(1); !errors.As(err, &ce) || ce.Kind != ErrKindBadPrefix {
		t.Fatalf("expected BadPrefix for __Secure- without secure, got %v", err)
	}
}

func TestRuleMatchesAndPolicyDecisions(t *testing.T) {
	matchTable := []struct {
		pattern, domain string
		want            bool
	}{
		{"github.com", "github.com", true},
		{"github.com", "gist.github.com", true},
		{"*.github.com", "a.b.github.com", true},
		{".github.com", "github.com", true},
		{"GitHub.com", "github.com", true},
		{"github.com", "notgithub.com", false},
		{"github.com", "github.com.evil.test", false},
		{"gist.github.com", "github.com", false},
		{"", "github.com", false},
	}
	for _, tc := range matchTable {
		if got := RuleMatches(tc.pattern, tc.domain); got != tc.want {
			t.Errorf("RuleMatches(%q, %q) = %v, want %v", tc.pattern, tc.domain, got, tc.want)
		}
	}

	hardHosts := []string{"hub.example.ts.net"}
	hardNames := []string{"__Host-mixtape"}
	p := Policy{}
	if p.Decides(testKey("github.com", "s"), hardHosts, hardNames) != VerdictRevoke {
		t.Fatal("empty allowlist must revoke")
	}
	p.Mode = ModeBlocklist
	if p.Decides(testKey("github.com", "s"), hardHosts, hardNames) != VerdictKeep {
		t.Fatal("empty blocklist must keep")
	}
	p.Rules = append(p.Rules, Rule{Pattern: "example.ts.net", Verdict: VerdictKeep})
	for _, k := range []CookieKey{
		testKey("hub.example.ts.net", "s"),
		testKey("x.hub.example.ts.net", "s"),
		testKey("github.com", "__Host-mixtape"),
		testKey("github.com", "__host-MIXTAPE"),
	} {
		if p.Decides(k, hardHosts, hardNames) != VerdictRevoke {
			t.Errorf("hard block must revoke %+v", k)
		}
	}
	if p.Decides(testKey("example.ts.net", "s"), hardHosts, hardNames) != VerdictKeep {
		t.Fatal("example.ts.net should be kept")
	}
	p.Mode = ModeAllowlist
	p.Rules = []Rule{
		{Pattern: "google.com", Verdict: VerdictKeep},
		{Pattern: "ads.google.com", Verdict: VerdictRevoke},
	}
	if p.Decides(testKey("mail.google.com", "s"), hardHosts, hardNames) != VerdictKeep {
		t.Fatal("mail.google.com should be kept")
	}
	if p.Decides(testKey("x.ads.google.com", "s"), hardHosts, hardNames) != VerdictRevoke {
		t.Fatal("x.ads.google.com should be revoked")
	}
	// Tie goes to revoke.
	p.Rules = append(p.Rules, Rule{Pattern: "*.google.com", Verdict: VerdictRevoke})
	if p.Decides(testKey("google.com", "s"), hardHosts, hardNames) != VerdictRevoke {
		t.Fatal("tie should go to revoke")
	}
	p.Rules = p.Rules[:len(p.Rules)-1]
	p.Revoked = append(p.Revoked, testKey("google.com", "NID"))
	if p.Decides(testKey("google.com", "NID"), hardHosts, hardNames) != VerdictRevoke {
		t.Fatal("revoked cookie must be revoked")
	}
	if p.Decides(testKey("google.com", "SID"), hardHosts, hardNames) != VerdictKeep {
		t.Fatal("other cookie on google.com should be kept")
	}
}

func TestAllowlistObserveAndDomainStatus(t *testing.T) {
	hard := []string{"hub.example.ts.net"}
	p := Policy{}
	if p.MayKeepAny() || p.MayObserve("github.com", hard) || p.MayObserve("hub.example.ts.net", hard) {
		t.Fatal("empty allowlist must not keep or observe")
	}
	if p.DomainStatus("github.com", hard) != StatusNotSynced {
		t.Fatal("expected NotSynced")
	}
	if p.DomainStatus("hub.example.ts.net", hard) != StatusRevoked {
		t.Fatal("hard block must be Revoked")
	}
	p.Rules = []Rule{
		{Pattern: "bank.com", Verdict: VerdictRevoke},
	}
	if p.MayKeepAny() || p.MayObserve("bank.com", hard) {
		t.Fatal("revoke-only allowlist cannot keep or observe")
	}
	p.Rules = append(p.Rules,
		Rule{Pattern: "github.com", Verdict: VerdictKeep},
		Rule{Pattern: "gist.github.com", Verdict: VerdictRevoke},
		Rule{Pattern: "example.ts.net", Verdict: VerdictKeep},
	)
	if !p.MayKeepAny() || !p.MayObserve("github.com", hard) || !p.MayObserve("api.github.com", hard) {
		t.Fatal("kept domain and subdomains must be observable")
	}
	if p.MayObserve("gist.github.com", hard) || p.MayObserve("gitlab.com", hard) || p.MayObserve("hub.example.ts.net", hard) {
		t.Fatal("revoked/unlisted/hard-blocked domains must not be observable in allowlist mode")
	}
	p.Mode = ModeBlocklist
	if !p.MayObserve("gitlab.com", hard) || !p.MayObserve("bank.com", hard) || p.MayObserve("hub.example.ts.net", hard) {
		t.Fatal("blocklist mode observation mismatch")
	}
}

func TestDeviceBoundExpiriesAndWireShapes(t *testing.T) {
	if !MayBeDeviceBound("google.com", "__Secure-1PSIDTS") ||
		!MayBeDeviceBound("accounts.google.com", "__Secure-3PSIDTS") ||
		MayBeDeviceBound("google.com", "SID") ||
		MayBeDeviceBound("notgoogle.com", "__Secure-1PSIDTS") {
		t.Fatal("MayBeDeviceBound mismatch")
	}
	if FirefoxExpiry(0) != nil || FirefoxExpiry(-5) != nil {
		t.Fatal("non-positive firefox expiry should be nil")
	}
	if got := FirefoxExpiry(1_767_225_600); got == nil || *got != 1_767_225_600 {
		t.Fatalf("FirefoxExpiry seconds = %v", got)
	}
	if got := FirefoxExpiry(1_767_225_600_000); got == nil || *got != 1_767_225_600 {
		t.Fatalf("FirefoxExpiry millis = %v", got)
	}
	if ChromiumExpiry(0, true) != nil || ChromiumExpiry(13_411_699_200_000_000, false) != nil {
		t.Fatal("session chromium expiry should be nil")
	}
	if got := ChromiumExpiry(13_411_699_200_000_000, true); got == nil || *got != 1_767_225_600 {
		t.Fatalf("ChromiumExpiry = %v", got)
	}
	m := testMeta("github.com", "s")
	t100 := int64(100)
	m.Expires = &t100
	if !Expired(m, 100) || Expired(m, 99) {
		t.Fatal("Expired boundary mismatch")
	}
	m.Expires = nil
	if Expired(m, math.MaxInt64) {
		t.Fatal("session cookie must never expire")
	}

	raw, err := json.Marshal(testMeta("github.com", "s"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"domain":"github.com"`) || !strings.Contains(string(raw), `"same_site":"lax"`) {
		t.Fatalf("unexpected CookieMeta json: %s", raw)
	}
	var back CookieMeta
	if err = json.Unmarshal(raw, &back); err != nil || back.Domain != "github.com" || back.SameSite != SameSiteLax {
		t.Fatalf("CookieMeta roundtrip failed: (%+v, %v)", back, err)
	}
	// Legacy CookieMeta without source_scheme defaults to Unspecified.
	legacy := `{"domain":"google.com","name":"SID","path":"/","host_only":false,"secure":false,"http_only":false,"same_site":"unspecified","expires":2000000000,"bound_hint":false}`
	var legacyMeta CookieMeta
	if err = json.Unmarshal([]byte(legacy), &legacyMeta); err != nil || legacyMeta.SourceScheme != SourceSchemeUnspecified {
		t.Fatalf("legacy CookieMeta unmarshal = (%+v, %v)", legacyMeta, err)
	}

	// Tombstones wire shapes.
	allJSON, err := json.Marshal(NewTombstoneAll())
	if err != nil || string(allJSON) != `"all"` {
		t.Fatalf("TombstoneAll json = (%s, %v)", allJSON, err)
	}
	domJSON, err := json.Marshal(NewTombstoneDomain("a.com"))
	if err != nil || string(domJSON) != `{"domain":"a.com"}` {
		t.Fatalf("TombstoneDomain json = (%s, %v)", domJSON, err)
	}
	var tb Tombstone
	if err = json.Unmarshal(domJSON, &tb); err != nil || tb.Value != (TombstoneDomain{Domain: "a.com"}) {
		t.Fatalf("TombstoneDomain unmarshal = (%+v, %v)", tb, err)
	}

	// WireCookie redacts in fmt and round-trips JSON.
	wc := WireCookie{Meta: testMeta("github.com", "sid"), Value: kernel.NewSecretString("super-secret-cookie")}
	if strings.Contains(fmt.Sprint(wc), "super-secret-cookie") {
		t.Fatal("WireCookie String leaked secret")
	}
	wcb, err := json.Marshal(wc)
	if err != nil {
		t.Fatal(err)
	}
	var wcBack WireCookie
	if err = json.Unmarshal(wcb, &wcBack); err != nil || wcBack.Value == nil || wcBack.Value.Expose() != "super-secret-cookie" {
		t.Fatalf("WireCookie roundtrip failed: (%v, %v)", wcBack, err)
	}
}

func TestDiscoveredCookieDomains(t *testing.T) {
	okCases := [][2]string{
		{".GitHub.com", "github.com"},
		{"www.linear.app", "linear.app"},
		{"api.gist.github.com", "github.com"},
		{"news.bbc.co.uk", "bbc.co.uk"},
		{"sub.myapp.vercel.app", "myapp.vercel.app"},
	}
	for _, tc := range okCases {
		got, ok := NormalizeDiscoveredCookieDomain(tc[0])
		if !ok || got != tc[1] {
			t.Errorf("NormalizeDiscoveredCookieDomain(%q) = (%q, %v), want (%q, true)", tc[0], got, ok, tc[1])
		}
	}
	for _, rejected := range []string{
		"127.0.0.1", "[::1]", "localhost", "app.localhost", "intranet",
		"printer.local", "router.lan", "service.internal", "hub.example.ts.net",
		"chase.com", "secure.chase.com", "bankofamerica.com",
		"1password.com", "vault.bitwarden.com", "login.okta.com", "auth0.com",
		"paypal.com", "stripe.com", "coinbase.com", "irs.gov", "service.gov.uk",
		"private-bank.example", "bank.example.com",
		"sk-ant-api03-secretvalue12345678901234567890.com",
		"ghp_1234567890abcdefghijklmnopqrstuvwxyz.com",
		"bad\ndomain.com",
	} {
		if got, ok := NormalizeDiscoveredCookieDomain(rejected); ok {
			t.Errorf("NormalizeDiscoveredCookieDomain(%q) = %q, must reject", rejected, got)
		}
	}

	raw := []DiscoveredCookieDomain{
		{Domain: ".www.GitHub.com", Browsers: []Browser{BrowserChrome}},
		{Domain: "api.github.com", Browsers: []Browser{BrowserFirefox, BrowserChrome}},
		{Domain: "chase.com", Browsers: []Browser{BrowserChrome}},
	}
	for i := range MaxDiscoveredCookieDomains + 25 {
		raw = append(raw, DiscoveredCookieDomain{
			Domain:   fmt.Sprintf("site-%04d.example", i),
			Browsers: []Browser{BrowserBrave},
		})
	}
	cleaned := SanitizeDiscoveredCookieDomains(raw)
	if len(cleaned) != MaxDiscoveredCookieDomains {
		t.Fatalf("len(cleaned) = %d, want %d", len(cleaned), MaxDiscoveredCookieDomains)
	}
	var gh *DiscoveredCookieDomain
	for i := range cleaned {
		if cleaned[i].Domain == "github.com" {
			gh = &cleaned[i]
		}
		if cleaned[i].Domain == "chase.com" {
			t.Fatal("chase.com must not appear in cleaned domains")
		}
	}
	if gh == nil || !slices.Equal(gh.Browsers, []Browser{BrowserFirefox, BrowserChrome}) {
		t.Fatalf("github.com entry = %+v", gh)
	}
}

func assertCookieStoreContract(t *testing.T, store CookieStore) {
	t.Helper()
	if store.HubHost() != "hub.example.ts.net" {
		t.Fatalf("HubHost = %q", store.HubHost())
	}
	if !slices.Equal(store.HardBlockHosts(), []string{"hub.example.ts.net"}) {
		t.Fatalf("HardBlockHosts = %v", store.HardBlockHosts())
	}
	for _, bad := range []string{"hub.example.ts.net", "sub.hub.example.ts.net", "127.0.0.1"} {
		if err := store.Keep(bad, nil); !IsBadStoreError(err) {
			t.Errorf("Keep(%q) = %v, want StoreErrorBad", bad, err)
		}
	}

	if err := store.Keep(" https://www.Linear.App:443/inbox?x=1 ", nil); err != nil {
		t.Fatalf("Keep linear.app: %v", err)
	}
	idx, err := store.Index()
	if err != nil {
		t.Fatal(err)
	}
	if idx.Policy.DomainStatus("linear.app", []string{"hub.example.ts.net"}) != StatusKept ||
		idx.Policy.DomainStatus("www.linear.app", []string{"hub.example.ts.net"}) != StatusKept {
		t.Fatal("linear.app and www.linear.app must be Kept")
	}

	chrome := BrowserChrome
	if err = store.SetRole("laptop", RoleSource, &chrome); err != nil {
		t.Fatal(err)
	}
	onAns, err := store.PolicyAnswer("laptop", true)
	if err != nil || !onAns.Enabled || onAns.Role != RoleSource || onAns.Browser == nil || *onAns.Browser != BrowserChrome {
		t.Fatalf("PolicyAnswer(true) = (%+v, %v)", onAns, err)
	}
	offAns, err := store.PolicyAnswer("laptop", false)
	if err != nil || offAns.Enabled || offAns.Role != RoleOff {
		t.Fatalf("PolicyAnswer(false) = (%+v, %v)", offAns, err)
	}

	if err = store.Revoke("linear.app", &CookieTarget{Name: "sid", Path: "/"}); err != nil {
		t.Fatal(err)
	}
	idx, err = store.Index()
	if err != nil || !slices.Contains(idx.Policy.Revoked, testKey("linear.app", "sid")) {
		t.Fatalf("revoked list missing sid: %+v", idx.Policy.Revoked)
	}
	if err = store.Keep("linear.app", &CookieTarget{Name: "sid", Path: "/"}); err != nil {
		t.Fatal(err)
	}
	idx, err = store.Index()
	if err != nil || len(idx.Policy.Revoked) != 0 {
		t.Fatalf("revoked list should be empty: %+v", idx.Policy.Revoked)
	}

	removed, err := store.Remove("https://www.linear.app/settings")
	if err != nil || !removed {
		t.Fatalf("first Remove = (%v, %v), want (true, nil)", removed, err)
	}
	removedAgain, err := store.Remove("linear.app")
	if err != nil || removedAgain {
		t.Fatalf("second Remove = (%v, %v), want (false, nil)", removedAgain, err)
	}

	if err = store.SetMode(ModeBlocklist); err != nil {
		t.Fatal(err)
	}
	if err = store.Keep("github.com", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = store.RevokeAll(); err != nil {
		t.Fatal(err)
	}
	idx, err = store.Index()
	if err != nil || idx.Policy.Mode != ModeAllowlist {
		t.Fatalf("RevokeAll must reset to Allowlist: %+v", idx.Policy)
	}
	if len(idx.Tombstones) == 0 || idx.Tombstones[len(idx.Tombstones)-1].What.Value != (TombstoneAll{}) {
		t.Fatalf("expected TombstoneAll at end")
	}

	rulesBefore := slices.Clone(idx.Policy.Rules)
	if err = store.On(); err != nil {
		t.Fatal(err)
	}
	idxOn, err := store.Index()
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Off(); err != nil {
		t.Fatal(err)
	}
	idxOff, err := store.Index()
	if err != nil {
		t.Fatal(err)
	}
	if idxOff.Policy.Version <= idxOn.Policy.Version || idxOff.Machines["laptop"].Role != RoleOff || !slices.Equal(idxOff.Policy.Rules, rulesBefore) {
		t.Fatalf("Off contract violated: %+v", idxOff)
	}
}

func TestMemoryCookieStoreContractAndPurges(t *testing.T) {
	store := NewMemoryCookieStoreWithHubHost("hub.example.ts.net")
	assertCookieStoreContract(t, store)

	// Purges on revoke, mode switch, and role change.
	s2 := NewMemoryCookieStoreWithHubHost("hub.example.ts.net")
	if err := s2.SetRole("src", RoleSource, nil); err != nil {
		t.Fatal(err)
	}
	if err := s2.SetMode(ModeBlocklist); err != nil {
		t.Fatal(err)
	}
	s2.SeedDomain("github.com", DomainEntry{
		Cookies:    []CookieMeta{testMeta("github.com", "a"), testMeta("github.com", "b")},
		Source:     "src",
		Updated:    1_000_000,
		Generation: 1,
	})
	s2.SeedDomain("gitlab.com", DomainEntry{
		Cookies:    []CookieMeta{testMeta("gitlab.com", "sid")},
		Source:     "src",
		Updated:    1_000_000,
		Generation: 1,
	})
	s2.SeedSeen("gitlab.com", Seen{By: map[string]uint32{"src": 1}, First: 10, Last: 20})

	mustIndex := func() CookieIndex {
		t.Helper()
		i, err := s2.Index()
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	if err := s2.Revoke("github.com", &CookieTarget{Name: "a", Path: "/"}); err != nil {
		t.Fatal(err)
	}
	idx := mustIndex()
	if len(idx.Domains["github.com"].Cookies) != 1 || idx.Domains["github.com"].Cookies[0].Name != "b" {
		t.Fatalf("unexpected github.com cookies: %+v", idx.Domains["github.com"])
	}
	if err := s2.Revoke("github.com", &CookieTarget{Name: "b", Path: "/"}); err != nil {
		t.Fatal(err)
	}
	idx = mustIndex()
	if _, exists := idx.Domains["github.com"]; exists {
		t.Fatal("github.com should be purged after last cookie revoked")
	}
	n := len(idx.Tombstones)
	if n < 2 || idx.Tombstones[n-2].What.Value != (TombstoneDomain{Domain: "github.com"}) {
		t.Fatalf("expected Domain tombstone before Cookie tombstone: %+v", idx.Tombstones)
	}

	if err := s2.SetMode(ModeAllowlist); err != nil {
		t.Fatal(err)
	}
	idx = mustIndex()
	if _, exists := idx.Domains["gitlab.com"]; exists {
		t.Fatal("gitlab.com domain should be purged on Allowlist switch")
	}
	if _, exists := idx.Seen["gitlab.com"]; exists {
		t.Fatal("gitlab.com seen should be pruned on Allowlist switch")
	}

	if err := s2.Keep("linear.app", nil); err != nil {
		t.Fatal(err)
	}
	s2.SeedDomain("linear.app", DomainEntry{Cookies: []CookieMeta{testMeta("linear.app", "s")}, Source: "src"})
	if err := s2.SetRole("src", RoleSink, nil); err != nil {
		t.Fatal(err)
	}
	idx = mustIndex()
	if _, exists := idx.Domains["linear.app"]; exists {
		t.Fatal("domains sourced by src should be purged when role drops Source")
	}

	// Tombstone pruning advances Floor.
	idxPrune := NewCookieIndex()
	for g := uint64(1); g <= 1005; g++ {
		idxPrune.Tombstones = append(idxPrune.Tombstones, Stone{Generation: g, At: 0, What: NewTombstoneAll()})
	}
	idxPrune.PruneTombstones(10)
	if len(idxPrune.Tombstones) != StoneCount || idxPrune.Floor != 5 {
		t.Fatalf("PruneTombstones count = (%d, floor=%d)", len(idxPrune.Tombstones), idxPrune.Floor)
	}
	idxPrune.PruneTombstones(StoneAge + 1)
	if len(idxPrune.Tombstones) != 0 || idxPrune.Floor != 1005 {
		t.Fatalf("PruneTombstones age = (%d, floor=%d)", len(idxPrune.Tombstones), idxPrune.Floor)
	}

	// Index JSON round-trip.
	raw, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	var back CookieIndex
	if err = json.Unmarshal(raw, &back); err != nil || back.Generation != idx.Generation {
		t.Fatalf("CookieIndex JSON roundtrip failed: (%+v, %v)", back, err)
	}
}

func TestAnswerNilSlicesMarshalAsEmptyArrays(t *testing.T) {
	paBytes, err := json.Marshal(PolicyAnswer{Protocol: Protocol})
	if err != nil {
		t.Fatalf("marshal PolicyAnswer: %v", err)
	}
	paJSON := string(paBytes)
	for _, want := range []string{`"hard_block_hosts":[]`, `"hard_block_names":[]`} {
		if !strings.Contains(paJSON, want) {
			t.Errorf("PolicyAnswer JSON missing %s: %s", want, paJSON)
		}
	}

	saBytes, err := json.Marshal(SyncAnswer{Protocol: Protocol})
	if err != nil {
		t.Fatalf("marshal SyncAnswer: %v", err)
	}
	saJSON := string(saBytes)
	for _, want := range []string{
		`"domains":[]`,
		`"cookies":[]`,
		`"delete":[]`,
		`"hard_block_hosts":[]`,
		`"hard_block_names":[]`,
	} {
		if !strings.Contains(saJSON, want) {
			t.Errorf("SyncAnswer JSON missing %s: %s", want, saJSON)
		}
	}
}

func TestDomainUniverseAndCountSyncedDomains(t *testing.T) {
	idx := NewCookieIndex()
	idx.Policy.Mode = ModeAllowlist
	idx.Policy.Rules = []Rule{
		{Pattern: "github.com", Verdict: VerdictKeep},
		{Pattern: "linear.app", Verdict: VerdictKeep},
		{Pattern: "*.example.org", Verdict: VerdictKeep}, // wildcard rule excluded from universe
		{Pattern: "blocked.com", Verdict: VerdictRevoke},
		{Pattern: "hub.example.test", Verdict: VerdictKeep}, // hard-blocked by hubHost
	}
	idx.Domains["github.com"] = DomainEntry{Source: "m1"}
	idx.Domains["sub.example.org"] = DomainEntry{Source: "m1"} // matches wildcard keep rule
	idx.Seen["unseen-allow.example.org"] = Seen{By: map[string]uint32{"m1": 2}}
	idx.Seen["random.net"] = Seen{By: map[string]uint32{"m1": 1}} // not synced in allowlist mode

	uni := DomainUniverse(idx)
	wantUni := []string{
		"blocked.com",
		"github.com",
		"hub.example.test",
		"linear.app",
		"random.net",
		"sub.example.org",
		"unseen-allow.example.org",
	}
	if len(uni) != len(wantUni) {
		t.Fatalf("DomainUniverse = %v, want %v", uni, wantUni)
	}
	for i := range wantUni {
		if uni[i] != wantUni[i] {
			t.Fatalf("DomainUniverse[%d] = %q, want %q", i, uni[i], wantUni[i])
		}
	}

	// Kept in allowlist mode (excluding hub.example.test and blocked.com and random.net):
	// github.com, linear.app, sub.example.org, unseen-allow.example.org -> 4
	if got := CountSyncedDomains(idx, "hub.example.test"); got != 4 {
		t.Fatalf("CountSyncedDomains(allowlist) = %d, want 4", got)
	}

	// In blocklist mode, random.net is also kept -> 5
	idx.Policy.Mode = ModeBlocklist
	if got := CountSyncedDomains(idx, "hub.example.test"); got != 5 {
		t.Fatalf("CountSyncedDomains(blocklist) = %d, want 5", got)
	}
}
