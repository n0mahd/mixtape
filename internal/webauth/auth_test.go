package webauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionsPersistHashedRotateAndSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	auth, err := OpenAuth(dir, true)
	if err != nil {
		t.Fatalf("OpenAuth: %v", err)
	}

	tok := auth.SignIn("cred-1", "Added passkey")
	h := http.Header{"Cookie": []string{CookieName + "=" + tok.Expose()}}

	// Raw session token must never appear on disk and file mode must be 0600.
	sessPath := filepath.Join(dir, "sessions.json")
	rawDisk, err := os.ReadFile(sessPath) // #nosec G304 -- temp test dir path
	if err != nil {
		t.Fatalf("read sessions.json: %v", err)
	}
	if strings.Contains(string(rawDisk), tok.Expose()) {
		t.Fatal("raw session token leaked into sessions.json")
	}
	info, err := os.Stat(sessPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("sessions.json mode = %04o, want 0600", info.Mode().Perm())
	}

	// Reopen survives restart and preserves notice + verification window.
	restarted, err := OpenAuth(dir, true)
	if err != nil {
		t.Fatalf("reopen auth: %v", err)
	}
	key, sess, ok := restarted.SessionWithKey(h)
	if !ok || sess.Credential != "cred-1" {
		t.Fatalf("SessionWithKey after restart = (%q, %+v, %v)", key, sess, ok)
	}
	if !restarted.IsVerified(key) {
		t.Fatal("fresh sign-in must unlock verification window")
	}
	notice, hasNotice := restarted.TakeNotice(h)
	if !hasNotice || notice != "Added passkey" {
		t.Fatalf("TakeNotice = (%q, %v)", notice, hasNotice)
	}
	if _, again := restarted.TakeNotice(h); again {
		t.Fatal("notice must be consumed once")
	}

	// RotateSession invalidates old cookie & grants, mints new cookie & CSRF.
	oldGrant := restarted.Grant(key, ConfirmCreateToken)
	rotatedTok, ok := restarted.RotateSession(h)
	if !ok || rotatedTok.Expose() == tok.Expose() {
		t.Fatalf("RotateSession failed or reused token")
	}
	if _, stillLive := restarted.Session(h); stillLive {
		t.Fatal("old session must be invalidated after RotateSession")
	}
	if restarted.UseGrant(oldGrant.Expose(), key, ConfirmCreateToken) {
		t.Fatal("old grant must be invalidated after RotateSession")
	}
	hNew := http.Header{"Cookie": []string{CookieName + "=" + rotatedTok.Expose()}}
	newSess, ok := restarted.Session(hNew)
	if !ok || newSess.CSRF.Expose() == sess.CSRF.Expose() {
		t.Fatal("rotated session must have fresh CSRF token")
	}

	restarted.SignOut(hNew)
	restarted2, err := OpenAuth(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := restarted2.Session(hNew); ok {
		t.Fatal("signed-out session persisted after restart")
	}
}

func TestLegacyFlatSessionsJSONMigratesAndCorruptFailsClosed(t *testing.T) {
	dir := t.TempDir()
	rawTok := Token()
	now := unixNow()
	legacy := map[string]diskSession{
		SHA256Hex(rawTok): {
			CSRF:          "legacy-csrf-secret",
			Expires:       now + 3600,
			Credential:    "cred-legacy",
			VerifiedUntil: ptrU64(now + 1800),
		},
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if wErr := os.WriteFile(filepath.Join(dir, "sessions.json"), b, 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	reopened, err := OpenAuth(dir, true)
	if err != nil {
		t.Fatalf("OpenAuth legacy: %v", err)
	}
	h := http.Header{"Cookie": []string{CookieName + "=" + rawTok}}
	key, sess, ok := reopened.SessionWithKey(h)
	if !ok || sess.CSRF.Expose() != "legacy-csrf-secret" || !reopened.IsVerified(key) {
		t.Fatalf("legacy session not preserved: ok=%v sess=%+v verified=%v", ok, sess, reopened.IsVerified(key))
	}

	// Corrupt sessions.json fails closed in strict mode.
	corruptDir := t.TempDir()
	if wErr := os.WriteFile(filepath.Join(corruptDir, "sessions.json"), []byte("{corrupt"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if _, openErr := OpenAuth(corruptDir, true); !errors.Is(openErr, ErrCorruptJSON) {
		t.Fatalf("strict OpenAuth on corrupt file = %v, want ErrCorruptJSON", openErr)
	}
}

func TestFailClosedAppConfirmSingleLockFreshTap(t *testing.T) {
	auth := NewAuth()

	// Missing / unknown / expired app_confirm:<id> MUST ALWAYS fail closed as freshTap=true!
	if !auth.RequiresFreshTap("app_confirm:missing-or-expired") {
		t.Fatal("missing app_confirm must fail closed as RequiresFreshTap == true")
	}
	known, fresh := auth.ResolveConfirmAction("app_confirm:missing-or-expired", nil)
	if known || !fresh {
		t.Fatalf("ResolveConfirmAction(missing app_confirm) = (%v, %v), want (false, true)", known, fresh)
	}
	if !auth.RequiresFreshTap(ConfirmHubUpdate) {
		t.Fatal("ConfirmHubUpdate must always require a fresh tap")
	}
	if !auth.RequiresFreshTap(ConfirmTunnelConfig) {
		t.Fatal("ConfirmTunnelConfig must always require a fresh tap")
	}
	if !auth.RequiresFreshTap("app_signin:missing") {
		t.Fatal("app_signin:* must always require a fresh tap")
	}
	if auth.RequiresFreshTap(ConfirmCreateToken) {
		t.Fatal("ConfirmCreateToken should not unconditionally require a fresh tap")
	}

	// Live hand-off wrapping ConfirmCreateToken -> (known=true, freshTap=false).
	resNormal := auth.ConfirmHandoffs.Start(NewConfirmPayload(ConfirmCreateToken, "Create token", "sess-1"))
	known, fresh = auth.ResolveConfirmAction(ConfirmActionForHandoff(resNormal.ApprovalID.Expose()), nil)
	if !known || fresh {
		t.Fatalf("live normal app_confirm = (%v, %v), want (true, false)", known, fresh)
	}

	// Live hand-off wrapping ConfirmHubUpdate -> (known=true, freshTap=true).
	resHub := auth.ConfirmHandoffs.Start(NewConfirmPayload(ConfirmHubUpdate, "Update Hub", "sess-1"))
	known, fresh = auth.ResolveConfirmAction(ConfirmActionForHandoff(resHub.ApprovalID.Expose()), nil)
	if !known || !fresh {
		t.Fatalf("live hub_update app_confirm = (%v, %v), want (true, true)", known, fresh)
	}

	// Once approved (consumed), app_confirm:<id> MUST fail closed as (false, true).
	if _, ok := auth.ConfirmHandoffs.Approve(resNormal.ApprovalID.Expose(), struct{}{}); !ok {
		t.Fatal("expected Approve to succeed")
	}
	known, fresh = auth.ResolveConfirmAction(ConfirmActionForHandoff(resNormal.ApprovalID.Expose()), nil)
	if known || !fresh {
		t.Fatalf("already-approved app_confirm = (%v, %v), want (false, true)", known, fresh)
	}

	// Expired hand-off MUST fail closed as (false, true).
	baseNow := time.Now()
	auth.ConfirmHandoffs.now = func() time.Time { return baseNow }
	resExp := auth.ConfirmHandoffs.Start(NewConfirmPayload(ConfirmCreateToken, "Create token", "sess-1"))
	auth.ConfirmHandoffs.now = func() time.Time { return baseNow.Add(HandoffTTL + time.Second) }
	if !auth.RequiresFreshTap(ConfirmActionForHandoff(resExp.ApprovalID.Expose())) {
		t.Fatal("expired app_confirm must fail closed as RequiresFreshTap == true")
	}
	known, fresh = auth.ResolveConfirmAction(ConfirmActionForHandoff(resExp.ApprovalID.Expose()), nil)
	if known || !fresh {
		t.Fatalf("expired app_confirm ResolveConfirmAction = (%v, %v), want (false, true)", known, fresh)
	}
}

func TestMaskedCSRFAndOriginValidation(t *testing.T) {
	secret := Token()
	m1 := MaskCSRF(secret)
	m2 := MaskCSRF(secret)
	if m1 == m2 {
		t.Fatal("MaskCSRF must produce a fresh random mask every time")
	}
	if strings.Contains(m1, secret) || strings.Contains(m2, secret) {
		t.Fatal("masked CSRF must not contain raw secret")
	}
	if !CSRFMatches(secret, m1) || !CSRFMatches(secret, m2) || !CSRFMatches(secret, secret) {
		t.Fatal("CSRFMatches failed on valid masked or plain token")
	}
	flipped := []byte(m1)
	if flipped[20] == 'A' {
		flipped[20] = 'B'
	} else {
		flipped[20] = 'A'
	}
	if CSRFMatches(secret, string(flipped)) {
		t.Fatal("flipped masked CSRF token must be rejected")
	}
	if CSRFMatches(secret, "") || CSRFMatches("", m1) || CSRFMatches(Token(), m1) {
		t.Fatal("mismatched or empty CSRF must be rejected")
	}

	auth := NewAuth()
	tok := auth.SignIn("cred-1", "")
	h := http.Header{
		"Cookie": []string{CookieName + "=" + tok.Expose()},
		"Origin": []string{"https://hub.example"},
	}
	sess, _ := auth.Session(h)
	if _, _, ok := auth.ValidateSessionAndCSRF(h, "https://hub.example", MaskCSRF(sess.CSRF.Expose())); !ok {
		t.Fatal("ValidateSessionAndCSRF failed for valid request")
	}
	if _, _, ok := auth.ValidateSessionAndCSRF(h, "https://evil.example", MaskCSRF(sess.CSRF.Expose())); ok {
		t.Fatal("ValidateSessionAndCSRF must reject wrong origin")
	}
}

func TestSignInFloodCannotEvictPrivilegedFlowsAndRateLimits(t *testing.T) {
	auth := NewAuth()
	enrolID := auth.StartFlow(Flow{
		Kind:      FlowEnrol,
		Name:      "Owner Key",
		Authority: Authority{Kind: AuthorityFirstRun},
	})
	for i := range MaxPending * 2 {
		auth.StartFlow(Flow{
			Kind:    FlowSignInSync,
			Pending: NewSecretString(fmt.Sprintf("p-%d", i)),
			Next:    "/",
		})
	}
	flow, ok := auth.TakeFlow(enrolID.Expose())
	if !ok || flow.Kind != FlowEnrol {
		t.Fatalf("SignIn flood evicted FlowEnrol! ok=%v kind=%v", ok, flow.Kind)
	}
	if _, again := auth.TakeFlow(enrolID.Expose()); again {
		t.Fatal("flow must be single-use")
	}

	// Rate limiter enforces sliding window per bucket.
	rl := NewRateLimits()
	cur := time.Now()
	rl.now = func() time.Time { return cur }
	if !rl.Allow("a", 2, time.Minute) {
		t.Fatal("first attempt should pass")
	}
	if !rl.Allow("a", 2, time.Minute) {
		t.Fatal("second attempt should pass")
	}
	if rl.Allow("a", 2, time.Minute) {
		t.Fatal("third attempt should be rate limited")
	}
	if !rl.Allow("b", 1, time.Minute) {
		t.Fatal("separate bucket should pass")
	}
	cur = cur.Add(time.Minute + time.Second)
	if !rl.Allow("a", 2, time.Minute) {
		t.Fatal("attempt after window slides should pass")
	}
}

func TestVerifyTTLWindowUpdateAndLock(t *testing.T) {
	dir := t.TempDir()
	auth, err := OpenAuth(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	tok := auth.SignIn("cred-1", "")
	h := http.Header{"Cookie": []string{CookieName + "=" + tok.Expose()}}
	key, _ := auth.SessionKey(h)

	if uErr := auth.UpdateVerifyTTL(999, key, "", ConfirmPasskeyWindow); !errors.Is(uErr, ErrWindowInvalid) {
		t.Fatalf("invalid TTL err = %v, want ErrWindowInvalid", uErr)
	}
	// Shortening succeeds without grant.
	if uErr := auth.UpdateVerifyTTL(3600, key, "", ConfirmPasskeyWindow); uErr != nil {
		t.Fatalf("shorten TTL failed: %v", uErr)
	}
	if auth.VerifyTTLSecs() != 3600 {
		t.Fatalf("VerifyTTLSecs = %d, want 3600", auth.VerifyTTLSecs())
	}
	// Lengthening without grant fails with ErrWindowNeedsConfirm.
	if uErr := auth.UpdateVerifyTTL(86400, key, "", ConfirmPasskeyWindow); !errors.Is(uErr, ErrWindowNeedsConfirm) {
		t.Fatalf("lengthen without grant = %v, want ErrWindowNeedsConfirm", uErr)
	}
	grant := auth.Grant(key, ConfirmPasskeyWindow)
	if uErr := auth.UpdateVerifyTTL(86400, key, grant.Expose(), ConfirmPasskeyWindow); uErr != nil {
		t.Fatalf("lengthen with grant failed: %v", uErr)
	}
	// LockVerification clears active verification and pending grants/handoffs.
	auth.LockVerification()
	if auth.IsVerified(key) {
		t.Fatal("expected IsVerified == false after LockVerification")
	}
}

func TestCookieIsolationLocalOriginsAndSafeNext(t *testing.T) {
	for _, ok := range []string{"http://localhost", "http://localhost:80", "http://localhost:7443", "http://localhost:65535"} {
		if !IsLocalHTTPOrigin(ok) {
			t.Errorf("IsLocalHTTPOrigin(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{
		"", "https://localhost", "https://hub.test", "http://127.0.0.1:7443",
		"http://localhost/", "http://localhost:0", "http://localhost:080",
		"http://localhost:99999", "http://localhost.evil.test", "http://user@localhost:7443",
	} {
		if IsLocalHTTPOrigin(bad) {
			t.Errorf("IsLocalHTTPOrigin(%q) = true, want false", bad)
		}
	}

	httpsAuth := NewAuth()
	tok := httpsAuth.SignIn("k1", "")
	if hdr := httpsAuth.SetCookieHeader(tok); !strings.Contains(hdr, "__Host-mixtape=") || !strings.Contains(hdr, "Secure; HttpOnly; SameSite=Strict") {
		t.Fatalf("unexpected HTTPS Set-Cookie: %s", hdr)
	}
	if _, ok := httpsAuth.Session(http.Header{"Cookie": []string{"mixtape=" + tok.Expose()}}); ok {
		t.Fatal("HTTPS auth must reject plain mixtape= cookie")
	}

	localAuth := NewAuth().WithSecureCookie(false).WithSameSite(http.SameSiteLaxMode)
	ltok := localAuth.SignIn("k2", "")
	if hdr := localAuth.SetCookieHeader(ltok); !strings.HasPrefix(hdr, "mixtape=") || strings.Contains(hdr, "Secure") || !strings.Contains(hdr, "SameSite=Lax") {
		t.Fatalf("unexpected local Set-Cookie: %s", hdr)
	}

	if got := SignInHref("/skills?a=1&b=2"); got != "/signin?next=/skills%3Fa%3D1%26b%3D2" {
		t.Fatalf("SignInHref = %q", got)
	}
	for _, bad := range []string{"//evil.test", "https://evil.test", "/%5cevil", "/%2f/evil", "javascript:alert(1)"} {
		if got := SafeNext(bad); got != "/" {
			t.Fatalf("SafeNext(%q) = %q, want /", bad, got)
		}
	}
}

func TestHandoffsLifecycleSessionBindingAndBounds(t *testing.T) {
	sh := NewSignInHandoffs()
	res := sh.Start("/skills")
	if len(res.Code) != 7 || res.Code[3] != ' ' {
		t.Fatalf("unexpected code format: %q", res.Code)
	}
	if st, _, _ := sh.Poll(res.PollSecret.Expose(), nil); st != PollWaiting {
		t.Fatalf("initial Poll = %v, want PollWaiting", st)
	}
	if st, _, _ := sh.Poll(res.ApprovalID.Expose(), nil); st != PollGone {
		t.Fatal("approval ID must never work as poll secret")
	}
	if _, ok := sh.Approve(res.ApprovalID.Expose(), "cred-1"); !ok {
		t.Fatal("Approve failed")
	}
	if _, ok := sh.Approve(res.ApprovalID.Expose(), "cred-2"); ok {
		t.Fatal("Approve must succeed only once")
	}
	st, nextPath, cred := sh.Poll(res.PollSecret.Expose(), nil)
	if st != PollApproved || nextPath != "/skills" || cred != "cred-1" {
		t.Fatalf("Poll after Approve = (%v, %q, %q)", st, nextPath, cred)
	}
	if st2, _, _ := sh.Poll(res.PollSecret.Expose(), nil); st2 != PollGone {
		t.Fatal("Poll must consume hand-off once")
	}

	// ConfirmHandoffs session binding + bounded map eviction.
	ch := NewConfirmHandoffs()
	first := ch.Start(NewConfirmPayload("cookies_on", "Turn on cookies", "sess-a"))
	if _, ok := ch.Approve(first.ApprovalID.Expose(), struct{}{}); !ok {
		t.Fatal("confirm approve failed")
	}
	// Wrong session gets PollGone WITHOUT deleting the entry so the rightful session still redeems it.
	if stWrong, _, _ := ch.Poll(first.PollSecret.Expose(), func(p ConfirmPayload) bool { return p.MatchesSession("sess-evil") }); stWrong != PollGone {
		t.Fatalf("wrong session poll = %v, want PollGone", stWrong)
	}
	if stRight, p, _ := ch.Poll(first.PollSecret.Expose(), func(p ConfirmPayload) bool { return p.MatchesSession("sess-a") }); stRight != PollApproved || p.Action != "cookies_on" {
		t.Fatalf("rightful session poll = (%v, %+v)", stRight, p)
	}

	// Bounds check.
	base := time.Now()
	sh.now = func() time.Time { return base }
	oldest := sh.Start("/")
	for i := range MaxWaitingHandoffs {
		base = base.Add(time.Millisecond)
		sh.Start(fmt.Sprintf("/%d", i))
	}
	if sh.Len() > MaxWaitingHandoffs {
		t.Fatalf("handoff store exceeded bound: %d > %d", sh.Len(), MaxWaitingHandoffs)
	}
	if stOld, _, _ := sh.Poll(oldest.PollSecret.Expose(), nil); stOld != PollGone {
		t.Fatal("oldest hand-off should have been evicted")
	}
}

func TestValueReceiverSecretRedaction(t *testing.T) {
	const needle = "SUPER_SECRET_SENTINEL_999"
	sec := NewSecretString(needle)
	sess := Session{CSRF: sec, Credential: "cred-1", Expires: 123}
	authz := Authority{Kind: AuthoritySetupLink, Token: sec}
	flow := Flow{Kind: FlowSignInSync, Pending: sec, Bind: sec, SessionKey: sec}
	hsr := HandoffStartResult{PollSecret: sec, ApprovalID: sec, Code: "123 456"}
	cp := NewConfirmPayload("act", "sum", needle)

	values := []any{
		sec, &sec,
		sess, &sess,
		authz, &authz,
		flow, &flow,
		hsr, &hsr,
		cp, &cp,
	}
	for i, v := range values {
		for _, formatted := range []string{
			fmt.Sprintf("%s", v),
			fmt.Sprintf("%v", v),
			fmt.Sprintf("%+v", v),
			fmt.Sprintf("%#v", v),
		} {
			if strings.Contains(formatted, needle) {
				t.Fatalf("value[%d] (%T) leaked secret in fmt output: %q", i, v, formatted)
			}
		}
		if _, err := json.Marshal(v); !errors.Is(err, ErrSecretSerialization) {
			t.Fatalf("value[%d] (%T) json.Marshal err = %v, want ErrSecretSerialization", i, v, err)
		}
	}
}

func TestDescribeActionAgentTwoWay(t *testing.T) {
	got := DescribeAction("agent_two_way:grok-studio", nil)
	want := `Enable two-way sync for agent workspace "grok-studio".`
	if got != want {
		t.Fatalf("DescribeAction(agent_two_way:grok-studio) = %q, want %q", got, want)
	}
	if empty := DescribeAction("agent_two_way:", nil); empty != "Confirm this sensitive action in Mixtape." {
		t.Fatalf("DescribeAction(agent_two_way:) = %q, want generic fallback", empty)
	}
}

func ptrU64(v uint64) *uint64 { return &v }
