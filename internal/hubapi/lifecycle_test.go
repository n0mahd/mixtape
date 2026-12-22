package hubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

func TestMachineLifecycleE2E(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())

	// 1. Issue pairing code via Admin CLI API -> POST /api/pair
	pairCodeReq := newReq(http.MethodPost, "/api/admin/pair-code", nil)
	pairCodeReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	pairCodeRec := th.do(pairCodeReq)
	if pairCodeRec.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/pair-code status=%d body=%s", pairCodeRec.Code, pairCodeRec.Body.String())
	}
	var pairCodeResp catalog.PairCodeResponse
	if err := json.Unmarshal(pairCodeRec.Body.Bytes(), &pairCodeResp); err != nil {
		t.Fatalf("decode pair code resp: %v", err)
	}

	pairBody := mustMarshalJSON(t, catalog.PairRequest{
		Code:    pairCodeResp.Code,
		Machine: "workstation-1",
		User:    "dev",
		Hub:     testOrigin,
	})
	pairReq := newReq(http.MethodPost, "/api/pair", bytes.NewReader(pairBody))
	pairRec := th.do(pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("POST /api/pair status=%d body=%s", pairRec.Code, pairRec.Body.String())
	}
	var pairResp catalog.PairResponse
	if err := json.Unmarshal(pairRec.Body.Bytes(), &pairResp); err != nil {
		t.Fatalf("decode pair resp: %v", err)
	}
	if pairResp.Token == "" || pairResp.ClientID == "" || len(pairResp.OwnerKeys) == 0 {
		t.Fatalf("incomplete pair response: %+v", pairResp)
	}
	machineBearer := "Bearer " + pairResp.Token

	// 2. Activate hybrid Ed25519+ML-DSA-87 delegation and produce signed hybrid release #1.
	th.activateHybridDelegation()
	ar := TryAutoRelease(context.Background(), th.state)
	if ar.Status != AutoReleaseReleased || ar.Number != 1 {
		t.Fatalf("TryAutoRelease expected Released #1, got status=%d num=%d err=%q", ar.Status, ar.Number, ar.Err)
	}

	// 3. Machine fetches GET /api/release and verifies signed hybrid release.
	relReq := newReq(http.MethodGet, "/api/release?applied=none", nil)
	relReq.Header.Set("Authorization", machineBearer)
	relReq.Header.Set("User-Agent", "mxtp/1.2.3")
	relReq.Header.Set(catalog.ProtocolHeader, "2")
	relRec := th.do(relReq)
	if relRec.Code != http.StatusOK {
		t.Fatalf("GET /api/release status=%d body=%s", relRec.Code, relRec.Body.String())
	}
	if relRec.Header().Get(LatestHeader) != "1" {
		t.Fatalf("expected X-Mixtape-Latest=1, got %q", relRec.Header().Get(LatestHeader))
	}
	var signedRel mcrypto.SignedRelease
	if err := json.Unmarshal(relRec.Body.Bytes(), &signedRel); err != nil {
		t.Fatalf("decode SignedRelease: %v", err)
	}
	if signedRel.Number != 1 || signedRel.Delegated == nil {
		t.Fatalf("expected delegated release #1: %+v", signedRel)
	}
	manifest, ok := decodeStoredManifest(&signedRel)
	if !ok || len(manifest.Sources) == 0 {
		t.Fatalf("failed to decode manifest sources")
	}
	pinnedCommit := manifest.Sources[0].Commit

	// 4. Machine fetches tree pack via GET /api/pack and GET /api/source/knowledge/{commit}.
	packReq := newReq(http.MethodGet, "/api/pack?source=knowledge&commit="+pinnedCommit, nil)
	packReq.Header.Set("Authorization", machineBearer)
	packRec := th.do(packReq)
	if packRec.Code != http.StatusOK {
		t.Fatalf("GET /api/pack status=%d body=%s", packRec.Code, packRec.Body.String())
	}
	if !bytes.HasPrefix(packRec.Body.Bytes(), []byte("PACK")) {
		t.Fatalf("expected git PACK header, got %q", packRec.Body.Bytes()[:min(8, packRec.Body.Len())])
	}

	srcReq := newReq(http.MethodGet, "/api/source/knowledge/"+pinnedCommit, nil)
	srcReq.Header.Set("Authorization", machineBearer)
	srcRec := th.do(srcReq)
	if srcRec.Code != http.StatusOK || !bytes.HasPrefix(srcRec.Body.Bytes(), []byte("PACK")) {
		t.Fatalf("GET /api/source/knowledge/%s failed: status=%d", pinnedCommit, srcRec.Code)
	}

	// Unpinned commit MUST be refused with 404.
	badPackReq := newReq(http.MethodGet, "/api/pack?source=knowledge&commit="+strings.Repeat("a", 40), nil)
	badPackReq.Header.Set("Authorization", machineBearer)
	badPackRec := th.do(badPackReq)
	if badPackRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unpinned commit, got %d", badPackRec.Code)
	}

	// 5. Machine posts status report via POST /api/report.
	relNum := uint64(1)
	repBody := mustMarshalJSON(t, catalog.Report{
		Release: &relNum,
		At:      nowUnix(),
	})
	repReq := newReq(http.MethodPost, "/api/report", bytes.NewReader(repBody))
	repReq.Header.Set("Authorization", machineBearer)
	repRec := th.do(repReq)
	if repRec.Code != http.StatusNoContent {
		t.Fatalf("POST /api/report status=%d body=%s", repRec.Code, repRec.Body.String())
	}

	// 6. Cookie Sync E2E: enable cookies, allow example.com, set client role Both, push & pull cookie!
	settings := th.state.Writer.Settings()
	settings.Cookies = true
	if err := th.state.Writer.SaveSettings(settings); err != nil {
		t.Fatalf("save cookie settings: %v", err)
	}
	if err := th.state.Cookies.On(); err != nil {
		t.Fatalf("Cookies.On: %v", err)
	}
	if err := th.state.Cookies.Keep("example.com", nil); err != nil {
		t.Fatalf("Cookies.Keep: %v", err)
	}
	chrome := cookies.BrowserChrome
	if err := th.state.Cookies.SetRole(pairResp.ClientID, cookies.RoleBoth, &chrome); err != nil {
		t.Fatalf("Cookies.SetRole: %v", err)
	}

	canaryVal := "canary-cookie-value-never-in-admin-987654"
	expFuture := time.Now().Unix() + 86400
	inCookies := []cookies.WireCookie{{
		Meta: cookies.CookieMeta{
			CookieKey: cookies.CookieKey{Domain: "example.com", Name: "sid", Path: "/"},
			HostOnly:  true,
			Secure:    true,
			HTTPOnly:  true,
			SameSite:  cookies.SameSiteLax,
			Expires:   &expFuture,
		},
		Value: kernel.NewSecretString(canaryVal),
	}}
	syncReqPayload := cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true, Sink: true},
		Browsers: []string{"chrome"},
		Since:    0,
		Seen:     []cookies.SeenDomain{{Domain: "example.com", Cookies: 1}},
		Cookies:  &inCookies,
	}
	syncBytes, err := json.Marshal(syncReqPayload)
	if err != nil {
		t.Fatalf("marshal cookie sync req: %v", err)
	}
	syncReq := newReq(http.MethodPost, "/api/cookies/sync", bytes.NewReader(syncBytes))
	syncReq.Header.Set("Authorization", machineBearer)
	syncRec := th.do(syncReq)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("POST /api/cookies/sync status=%d body=%s", syncRec.Code, syncRec.Body.String())
	}
	// A RoleBoth source must NOT receive its own cookies looped back to itself.
	if strings.Contains(syncRec.Body.String(), canaryVal) {
		t.Fatalf("RoleBoth machine must not have its own cookies looped back")
	}
	if syncRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on cookie sync answer")
	}

	// Pair a second sink machine and verify it receives the synced cookie value.
	sinkPaired, err := th.state.Writer.Clients.Pair("sink-box", "alice", "")
	if err != nil {
		t.Fatalf("pair sink machine: %v", err)
	}
	if setErr := th.state.Cookies.SetRole(sinkPaired.ID, cookies.RoleSink, nil); setErr != nil {
		t.Fatalf("SetRole sink: %v", setErr)
	}
	sinkPullPayload := cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Sink: true},
		Since:    0,
	}
	sinkPullBytes, err := json.Marshal(sinkPullPayload)
	if err != nil {
		t.Fatalf("marshal sink pull: %v", err)
	}
	sinkReq := newReq(http.MethodPost, "/api/cookies/sync", bytes.NewReader(sinkPullBytes))
	sinkReq.Header.Set("Authorization", "Bearer "+sinkPaired.Token)
	sinkRec := th.do(sinkReq)
	if sinkRec.Code != http.StatusOK {
		t.Fatalf("sink POST /api/cookies/sync status=%d body=%s", sinkRec.Code, sinkRec.Body.String())
	}
	if !strings.Contains(sinkRec.Body.String(), canaryVal) {
		t.Fatalf("expected sink answer to contain synced cookie value")
	}

	// Admin cookie metadata & /api/cookies/domains MUST NEVER contain canary cookie value.
	adminCookiesReq := newReq(http.MethodGet, "/api/admin/cookies", nil)
	adminCookiesReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	adminCookiesRec := th.do(adminCookiesReq)
	if adminCookiesRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/cookies status=%d", adminCookiesRec.Code)
	}
	if strings.Contains(adminCookiesRec.Body.String(), canaryVal) {
		t.Fatalf("SECURITY VIOLATION: cookie value leaked into /api/admin/cookies")
	}
	domainsReq := newReq(http.MethodGet, "/api/cookies/domains", nil)
	domainsReq.Header.Set("Authorization", machineBearer)
	domainsRec := th.do(domainsReq)
	if domainsRec.Code != http.StatusOK || strings.Contains(domainsRec.Body.String(), canaryVal) {
		t.Fatalf("GET /api/cookies/domains failed or leaked value: status=%d", domainsRec.Code)
	}

	// 7. Live Work Board E2E: POST /api/board/report -> GET /api/board/snapshot -> action enqueue/claim/result.
	boardRep := board.MachineReport{
		SchemaVersion:        board.SchemaVersion,
		MachineID:            "spoofed-id",
		MachineName:          "spoofed-name",
		CollectedAt:          nowUnix(),
		RemoteActionsEnabled: true,
		Projects:             []board.Project{},
		Threads:              []board.Thread{},
		WaitingOnYou:         []board.NeedItem{},
		Workstreams:          []board.Workstream{},
		RecentDone:           []board.DoneItem{},
	}
	bBytes := mustMarshalJSON(t, boardRep)
	bReq := newReq(http.MethodPost, "/api/board/report", bytes.NewReader(bBytes))
	bReq.Header.Set("Authorization", machineBearer)
	bRec := th.do(bReq)
	if bRec.Code != http.StatusOK {
		t.Fatalf("POST /api/board/report status=%d body=%s", bRec.Code, bRec.Body.String())
	}

	snapReq := newReq(http.MethodGet, "/api/board/snapshot", nil)
	snapReq.Header.Set("Authorization", machineBearer)
	snapRec := th.do(snapReq)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("GET /api/board/snapshot status=%d body=%s", snapRec.Code, snapRec.Body.String())
	}
	var snap board.AdminSnapshot
	if err := json.Unmarshal(snapRec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode board snapshot: %v", err)
	}
	if len(snap.Reports) != 1 || snap.Reports[0].MachineName != "workstation-1" {
		t.Fatalf("expected report bound to authenticated workstation-1 (not spoofed), got %+v", snap.Reports)
	}

	// 8. Dreaming machine API + install script.
	dreamRepBytes := mustMarshalJSON(t, dream.RunReport{
		At:              nowUnix(),
		Machine:         "workstation-1",
		Agent:           dream.AgentClaudeCode,
		Mode:            dream.ModeLight,
		OK:              true,
		Summary:         "Consolidated 2 notes",
		SessionsScanned: 5,
	})
	dRepReq := newReq(http.MethodPost, "/api/dream/report", bytes.NewReader(dreamRepBytes))
	dRepReq.Header.Set("Authorization", machineBearer)
	if rec := th.do(dRepReq); rec.Code != http.StatusNoContent {
		t.Fatalf("POST /api/dream/report status=%d body=%s", rec.Code, rec.Body.String())
	}
	dStatReq := newReq(http.MethodGet, "/api/dream/status", nil)
	dStatReq.Header.Set("Authorization", machineBearer)
	if rec := th.do(dStatReq); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/dream/status status=%d", rec.Code)
	}

	// Place a fake build in dist/ and verify /install.sh and /install/mxtp-linux-x86_64.
	distDir := filepath.Join(th.stateDir, "dist")
	if err := os.MkdirAll(distDir, 0o750); err != nil {
		t.Fatalf("mkdir dist: %v", err)
	}
	if err := os.WriteFile(filepath.Join(distDir, "mxtp-linux-x86_64"), []byte("ELF-FAKE-BINARY"), 0o600); err != nil {
		t.Fatalf("write dist binary: %v", err)
	}
	instRec := th.do(newReq(http.MethodGet, "/install.sh", nil))
	if instRec.Code != http.StatusOK || !strings.Contains(instRec.Body.String(), "linux-x86_64) sum=") {
		t.Fatalf("GET /install.sh failed: status=%d body=%s", instRec.Code, instRec.Body.String())
	}
	binRec := th.do(newReq(http.MethodGet, "/install/mxtp-linux-x86_64", nil))
	if binRec.Code != http.StatusOK || binRec.Body.String() != "ELF-FAKE-BINARY" {
		t.Fatalf("GET /install/mxtp-linux-x86_64 failed: status=%d", binRec.Code)
	}
}
