package web_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
)

var (
	setupLocationRE = regexp.MustCompile(`^/setup/([0-9a-f]{64})$`)
	recoveryCodeRE  = regexp.MustCompile(`[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{6}`)
)

// confirmFreshTap runs the full WebAuthn fresh-tap confirmation ceremony and
// asserts that /auth/confirm/start never auto-grants even when the session
// verification window is active.
func (e *testHubEnv) confirmFreshTap(action string) string {
	e.t.Helper()
	startBody, err := json.Marshal(map[string]string{"action": action})
	if err != nil {
		e.t.Fatalf("marshal confirm start: %v", err)
	}
	resp, body := e.do(http.MethodPost, "/auth/confirm/start", bytes.NewReader(startBody), map[string]string{
		"Content-Type":   "application/json",
		"Origin":         e.origin,
		"X-Mixtape-CSRF": e.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("POST /auth/confirm/start(%s): status=%d body=%s", action, resp.StatusCode, body)
	}
	var startResp struct {
		Grant   string                           `json:"grant"`
		Flow    string                           `json:"flow"`
		Options webauth.RequestChallengeResponse `json:"options"`
	}
	if uErr := json.Unmarshal([]byte(body), &startResp); uErr != nil {
		e.t.Fatalf("unmarshal confirm start: %v", uErr)
	}
	if startResp.Grant != "" {
		e.t.Fatalf("action %q MUST require a fresh passkey tap, got auto-minted grant", action)
	}
	if startResp.Flow == "" {
		e.t.Fatalf("expected non-empty confirm flow for %q, body=%s", action, body)
	}

	assertCred, err := e.passkey.Assert(&startResp.Options)
	if err != nil {
		e.t.Fatalf("passkey.Assert(%s): %v", action, err)
	}
	finishPayload, err := json.Marshal(map[string]any{
		"flow":       startResp.Flow,
		"credential": assertCred,
	})
	if err != nil {
		e.t.Fatalf("marshal confirm finish: %v", err)
	}
	resp, body = e.do(http.MethodPost, "/auth/confirm/finish", bytes.NewReader(finishPayload), map[string]string{
		"Content-Type":   "application/json",
		"Origin":         e.origin,
		"X-Mixtape-CSRF": e.csrf,
	})
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("POST /auth/confirm/finish(%s): status=%d body=%s", action, resp.StatusCode, body)
	}
	var finishResp struct {
		Grant string `json:"grant"`
	}
	if uErr := json.Unmarshal([]byte(body), &finishResp); uErr != nil || finishResp.Grant == "" {
		e.t.Fatalf("expected grant from /auth/confirm/finish(%s), body=%s err=%v", action, body, uErr)
	}
	return finishResp.Grant
}

func TestRecoverySignInLinkAndZeroMetadataLeak(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Sign out to test unauthenticated lockout surfaces.
	env.cookie = ""
	env.csrf = ""

	resp, signinBody := env.do(http.MethodGet, "/signin", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /signin status=%d", resp.StatusCode)
	}
	if !strings.Contains(signinBody, `href="/auth/recovery"`) || !strings.Contains(signinBody, "Lost your passkey? Use a recovery code") {
		t.Fatalf("GET /signin missing recovery link:\n%s", signinBody)
	}
	if strings.Contains(signinBody, env.state.HubName) {
		t.Fatalf("GET /signin leaked hub name %q before authentication", env.state.HubName)
	}

	resp, recBody := env.do(http.MethodGet, "/auth/recovery", nil, map[string]string{
		"Accept-Encoding": "gzip",
		"Sec-Fetch-Site":  "same-origin",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /auth/recovery status=%d body=%s", resp.StatusCode, recBody)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("GET /auth/recovery Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("GET /auth/recovery must not compress, got Content-Encoding=%q", got)
	}
	if strings.Contains(recBody, env.state.HubName) {
		t.Fatalf("GET /auth/recovery leaked hub name %q before redemption", env.state.HubName)
	}
	if !strings.Contains(recBody, `action="/auth/recovery/redeem"`) {
		t.Fatalf("GET /auth/recovery missing redeem form:\n%s", recBody)
	}
}

func TestRecoveryGenerateAndRevokeFreshTapAndNoStore(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Unauthenticated POST to generate & revoke must fail closed.
	savedCookie, savedCSRF := env.cookie, env.csrf
	env.cookie, env.csrf = "", ""
	resp, _ := env.do(http.MethodPost, "/auth/recovery/generate", strings.NewReader(""), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthenticated POST /auth/recovery/generate = %d, want 403", resp.StatusCode)
	}
	resp, _ = env.do(http.MethodPost, "/auth/recovery/revoke", strings.NewReader(""), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthenticated POST /auth/recovery/revoke = %d, want 403", resp.StatusCode)
	}
	env.cookie, env.csrf = savedCookie, savedCSRF

	// Session is currently freshly verified (from sign-in), yet generate & revoke MUST still demand fresh tap.
	formNoGrant := url.Values{"csrf": {env.csrf}}.Encode()
	resp, _ = env.do(http.MethodPost, "/auth/recovery/generate", strings.NewReader(formNoGrant), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /auth/recovery/generate without grant = %d, want 403", resp.StatusCode)
	}
	resp, _ = env.do(http.MethodPost, "/auth/recovery/revoke", strings.NewReader(formNoGrant), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /auth/recovery/revoke without grant = %d, want 403", resp.StatusCode)
	}

	// Obtain a genuine fresh-tap grant for recovery_generate.
	genGrant := env.confirmFreshTap(webauth.ConfirmRecoveryGenerate)
	genForm := url.Values{"csrf": {env.csrf}, "grant": {genGrant}}.Encode()
	resp, genHTML := env.do(http.MethodPost, "/auth/recovery/generate", strings.NewReader(genForm), map[string]string{
		"Content-Type":    "application/x-www-form-urlencoded",
		"Origin":          env.origin,
		"Accept-Encoding": "gzip",
		"Sec-Fetch-Site":  "same-origin",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/recovery/generate status=%d body=%s", resp.StatusCode, genHTML)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("POST /auth/recovery/generate Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("POST /auth/recovery/generate must not compress (NoCompress), got Content-Encoding=%q", got)
	}
	for _, want := range []string{
		"data-print",
		`data-copy-from="#recovery-codes-list"`,
		"shown only once",
		"previous recovery codes have been invalidated",
	} {
		if !strings.Contains(genHTML, want) {
			t.Errorf("generated recovery view missing %q", want)
		}
	}
	foundCodes := recoveryCodeRE.FindAllString(genHTML, -1)
	if len(foundCodes) != signer.RecoveryCodeCount {
		t.Fatalf("expected %d recovery codes in HTML, found %d", signer.RecoveryCodeCount, len(foundCodes))
	}

	// Replaying the same grant fails closed.
	resp, _ = env.do(http.MethodPost, "/auth/recovery/generate", strings.NewReader(genForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("replayed generate grant status=%d, want 403", resp.StatusCode)
	}

	st, err := signer.RecoveryCodeStatus(env.stateDir)
	if err != nil || !st.Configured || st.Remaining != 6 || st.Total != 6 {
		t.Fatalf("RecoveryCodeStatus after generate = (%+v, %v), want 6/6", st, err)
	}

	// Revoke all codes via fresh-tap confirmation.
	revGrant := env.confirmFreshTap(webauth.ConfirmRecoveryRevoke)
	revForm := url.Values{"csrf": {env.csrf}, "grant": {revGrant}}.Encode()
	resp, _ = env.do(http.MethodPost, "/auth/recovery/revoke", strings.NewReader(revForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/settings#passkeys" {
		t.Fatalf("POST /auth/recovery/revoke = (%d, %q), want (303, /settings#passkeys)", resp.StatusCode, resp.Header.Get("Location"))
	}
	st, err = signer.RecoveryCodeStatus(env.stateDir)
	if err != nil || st.Configured || st.Remaining != 0 || st.Total != 0 {
		t.Fatalf("RecoveryCodeStatus after revoke = (%+v, %v), want unconfigured", st, err)
	}
}

func TestRecoveryRedeemEndToEndToReplacementPasskeyEnrolment(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	genGrant := env.confirmFreshTap(webauth.ConfirmRecoveryGenerate)
	genForm := url.Values{"csrf": {env.csrf}, "grant": {genGrant}}.Encode()
	resp, genHTML := env.do(http.MethodPost, "/auth/recovery/generate", strings.NewReader(genForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("generate failed: %d", resp.StatusCode)
	}
	codes := recoveryCodeRE.FindAllString(genHTML, -1)
	if len(codes) != signer.RecoveryCodeCount {
		t.Fatalf("expected %d codes, got %d", signer.RecoveryCodeCount, len(codes))
	}

	// Simulate total passkey lockout: clear session cookie and CSRF.
	env.cookie = ""
	env.csrf = ""

	// Cross-origin POST must be refused.
	resp, _ = env.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {codes[0]}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       "https://evil.example",
		})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin redeem status=%d, want 403", resp.StatusCode)
	}

	// Redeem codes[0] in lowercase with spaces instead of hyphens.
	typed := strings.ToLower(strings.ReplaceAll(codes[0], "-", " "))
	resp, _ = env.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {typed}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       env.origin,
		})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid redeem status=%d, want 303", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("redeem 303 Cache-Control = %q, want no-store", got)
	}
	if setCookie := resp.Header.Get("Set-Cookie"); setCookie != "" {
		t.Fatalf("redeem MUST NOT authenticate directly, got Set-Cookie=%q", setCookie)
	}
	loc := resp.Header.Get("Location")
	matches := setupLocationRE.FindStringSubmatch(loc)
	if matches == nil {
		t.Fatalf("redeem Location = %q, want /setup/<64-hex>", loc)
	}
	setupToken := matches[1]

	// Caller is STILL NOT authenticated until passkey enrolment completes.
	homeResp, _ := env.do(http.MethodGet, "/", nil, nil)
	if homeResp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(homeResp.Header.Get("Location"), "/signin") {
		t.Fatalf("unauthenticated GET / after redeem = (%d, %q), want redirect to /signin", homeResp.StatusCode, homeResp.Header.Get("Location"))
	}

	// Setup link is valid and renders the passkey enrolment page.
	if !signer.IsSetupLinkValid(env.stateDir, setupToken) {
		t.Fatal("expected minted setup link to be valid")
	}
	setupResp, setupHTML := env.do(http.MethodGet, loc, nil, nil)
	if setupResp.StatusCode != http.StatusOK || !strings.Contains(setupHTML, "Add a passkey") {
		t.Fatalf("GET %s failed: status=%d", loc, setupResp.StatusCode)
	}

	// Complete replacement passkey enrolment with a brand-new passkey (ID 99).
	pk2, err := webauth.NewTestPasskey(99, webauth.TestPasskeyES256, env.origin)
	if err != nil {
		t.Fatalf("NewTestPasskey(99): %v", err)
	}
	startPayload, err := json.Marshal(map[string]string{"name": "Replacement Key", "token": setupToken})
	if err != nil {
		t.Fatalf("marshal enrol start: %v", err)
	}
	resp, body := env.do(http.MethodPost, "/auth/enrol/start", bytes.NewReader(startPayload), map[string]string{
		"Content-Type": "application/json",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/enrol/start with recovery setup link failed: %d %s", resp.StatusCode, body)
	}
	var enrolStart struct {
		Flow    string                            `json:"flow"`
		Options webauth.CreationChallengeResponse `json:"options"`
	}
	if uErr := json.Unmarshal([]byte(body), &enrolStart); uErr != nil {
		t.Fatalf("unmarshal enrol start: %v", uErr)
	}
	regCred, err := pk2.Register(&enrolStart.Options)
	if err != nil {
		t.Fatalf("pk2.Register: %v", err)
	}
	finishPayload, err := json.Marshal(map[string]any{"flow": enrolStart.Flow, "credential": regCred})
	if err != nil {
		t.Fatalf("marshal enrol finish: %v", err)
	}
	resp, body = env.do(http.MethodPost, "/auth/enrol/finish", bytes.NewReader(finishPayload), map[string]string{
		"Content-Type": "application/json",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/enrol/finish failed: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Set-Cookie") == "" {
		t.Fatal("expected Set-Cookie only after passkey enrolment completed")
	}

	// Setup link is single-use: must now be invalid.
	if signer.IsSetupLinkValid(env.stateDir, setupToken) {
		t.Fatal("setup link should be consumed after replacement passkey enrolment")
	}
	reusedSetupResp, _ := env.do(http.MethodGet, loc, nil, nil)
	if reusedSetupResp.StatusCode != http.StatusNotFound {
		t.Fatalf("reusing setup link status=%d, want 404", reusedSetupResp.StatusCode)
	}
}

func TestRecoveryRedeemNoEnumerationIdenticalErrors(t *testing.T) {
	// 1. Unconfigured hub (no recovery-codes.json).
	envUnconf := newTestHub(t)
	unconfResp, unconfBody := envUnconf.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {"01234-56789-ABCDE-FGHJK-MNPQRS"}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       envUnconf.origin,
		})
	unconfJSONResp, unconfJSONBody := envUnconf.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {"01234-56789-ABCDE-FGHJK-MNPQRS"}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       envUnconf.origin,
			"Accept":       "application/json",
		})

	// 2. Configured hub: wrong code, malformed code, and already-used code.
	envConf := newTestHub(t)
	codes, err := signer.GenerateRecoveryCodes(envConf.stateDir)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	defer signer.WipeRecoveryCodes(codes)

	// Burn codes[0] via signer directly so we don't consume rate limit slots.
	burnBuf := append([]byte(nil), codes[0]...)
	if ok, rErr := signer.RedeemRecoveryCode(envConf.stateDir, burnBuf); rErr != nil || !ok {
		t.Fatalf("setup burn codes[0]: (%v, %v)", ok, rErr)
	}

	wrongResp, wrongBody := envConf.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {"00000-00000-00000-00000-000000"}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       envConf.origin,
		})
	malformedResp, malformedBody := envConf.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {"not-a-valid-code"}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       envConf.origin,
		})
	usedResp, usedBody := envConf.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {string(codes[0])}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       envConf.origin,
		})
	usedJSONResp, usedJSONBody := envConf.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {string(codes[0])}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       envConf.origin,
			"Accept":       "application/json",
		})

	for label, status := range map[string]int{
		"unconfigured": unconfResp.StatusCode,
		"wrong":        wrongResp.StatusCode,
		"malformed":    malformedResp.StatusCode,
		"used":         usedResp.StatusCode,
	} {
		if status != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403", label, status)
		}
	}
	if unconfBody != wrongBody || wrongBody != malformedBody || malformedBody != usedBody {
		t.Fatalf("HTML error responses differ across unconfigured/wrong/malformed/used (enumeration leak)")
	}
	if !strings.Contains(unconfBody, "That recovery code didn&#39;t work. Check for typos or try another code.") {
		t.Fatalf("unexpected generic HTML error body:\n%s", unconfBody)
	}
	if unconfJSONResp.StatusCode != http.StatusForbidden || usedJSONResp.StatusCode != http.StatusForbidden {
		t.Fatalf("JSON error statuses = (%d, %d), want (403, 403)", unconfJSONResp.StatusCode, usedJSONResp.StatusCode)
	}
	if unconfJSONBody != usedJSONBody {
		t.Fatalf("JSON error bodies differ: %q vs %q", unconfJSONBody, usedJSONBody)
	}
}

func TestRecoveryRedeemRateLimiting(t *testing.T) {
	env := newTestHub(t)
	codes, err := signer.GenerateRecoveryCodes(env.stateDir)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	defer signer.WipeRecoveryCodes(codes)

	for i := range webauth.LimitRecoveryRedeemPerIP {
		resp, _ := env.do(http.MethodPost, "/auth/recovery/redeem",
			strings.NewReader(url.Values{"code": {"00000-00000-00000-00000-000000"}}.Encode()),
			map[string]string{
				"Content-Type": "application/x-www-form-urlencoded",
				"Origin":       env.origin,
			})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("attempt %d status = %d, want 403", i+1, resp.StatusCode)
		}
	}

	// 6th attempt MUST return 429 Too Many Requests even with a valid unused code,
	// and MUST NOT consume the valid code.
	resp, _ := env.do(http.MethodPost, "/auth/recovery/redeem",
		strings.NewReader(url.Values{"code": {string(codes[0])}}.Encode()),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       env.origin,
		})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th attempt status = %d, want 429", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got == "" {
		t.Fatal("expected Retry-After header on 429 response")
	}

	st, err := signer.RecoveryCodeStatus(env.stateDir)
	if err != nil || st.Remaining != signer.RecoveryCodeCount {
		t.Fatalf("rate-limited valid code must remain unconsumed: status=%+v err=%v", st, err)
	}
}
