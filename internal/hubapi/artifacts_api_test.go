package hubapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
)

func enableArtifactsOnHub(t *testing.T, th *testHub) {
	t.Helper()
	rec := doCLIJSON(t, th, http.MethodPost, "/api/admin/settings/artifacts", map[string]any{"enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("enable artifacts failed: %d %s", rec.Code, rec.Body.String())
	}
	th.state.ArtifactSharePBKDF2Rounds = 1000
}

func makeZipBytes(t *testing.T, entries []struct {
	name string
	body []byte
	mode os.FileMode
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			h.CreatorVersion = 3 << 8 // Unix
			h.SetMode(e.mode)
		}
		fw, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", e.name, err)
		}
		if _, err := fw.Write(e.body); err != nil {
			t.Fatalf("write zip entry %s: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestArtifactsZipUploadSecurityAndExport(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	enableArtifactsOnHub(t, th)

	// 1. Clean zip with common top-level dir, __MACOSX skipped, and mixtape-artifact.json extracted.
	cleanZip := makeZipBytes(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"site/index.html", []byte("<h1>Hello Mixtape</h1>"), 0o644},
		{"site/mixtape-artifact.json", []byte(`{"clean_urls": true, "listing": true}`), 0o644},
		{"__MACOSX/._index.html", []byte("junk"), 0o644},
		{"site/.DS_Store", []byte("junk"), 0o644},
	})
	req := newReq(http.MethodPost, "/api/artifacts/demo-site/zip?title=Demo&message=Initial", bytes.NewReader(cleanZip))
	req.Header.Set("Authorization", "Bearer "+th.cliToken)
	rec := th.do(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/artifacts/demo-site/zip status=%d body=%s", rec.Code, rec.Body.String())
	}
	pub := decodeMap(t, rec)
	if pub["version"] != float64(1) {
		t.Fatalf("expected version 1, got %v", pub)
	}

	// 2. Zip-slip traversal refused.
	slipZip := makeZipBytes(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"../escape.html", []byte("bad"), 0o644},
	})
	slipReq := newReq(http.MethodPost, "/api/artifacts/demo-site/zip", bytes.NewReader(slipZip))
	slipReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if slipRec := th.do(slipReq); slipRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for zip-slip, got %d body=%s", slipRec.Code, slipRec.Body.String())
	}

	// 3. Symlink entry refused.
	symZip := makeZipBytes(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"link.html", []byte("/etc/passwd"), os.ModeSymlink | 0o777},
	})
	symReq := newReq(http.MethodPost, "/api/artifacts/demo-site/zip", bytes.NewReader(symZip))
	symReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if symRec := th.do(symReq); symRec.Code != http.StatusBadRequest || !strings.Contains(symRec.Body.String(), "symlink") {
		t.Fatalf("expected 400 symlink refusal, got %d body=%s", symRec.Code, symRec.Body.String())
	}

	// 4. Zip bomb (>100:1 inflation ratio) refused.
	bombZip := makeZipBytes(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"bomb.txt", bytes.Repeat([]byte("A"), 200*1024), 0o644},
	})
	bombReq := newReq(http.MethodPost, "/api/artifacts/demo-site/zip", bytes.NewReader(bombZip))
	bombReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if bombRec := th.do(bombReq); bombRec.Code != http.StatusBadRequest || !strings.Contains(bombRec.Body.String(), "zip bomb") {
		t.Fatalf("expected 400 zip bomb refusal, got %d body=%s", bombRec.Code, bombRec.Body.String())
	}

	// 5. Secret in file refused without echoing secret value.
	canary := "ghp_9999999999abcdefghijklmnopqrstuvwxyz"
	secZip := makeZipBytes(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"index.html", []byte("key=" + canary), 0o644},
	})
	secReq := newReq(http.MethodPost, "/api/artifacts/demo-site/zip", bytes.NewReader(secZip))
	secReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if secRec := th.do(secReq); secRec.Code != http.StatusBadRequest || strings.Contains(secRec.Body.String(), canary) {
		t.Fatalf("expected 400 without secret leak, got %d body=%s", secRec.Code, secRec.Body.String())
	}

	// 6. GET /api/artifacts/{slug}/export.zip requires auth and streams valid zip with index.html + mixtape-artifact.json.
	if unauth := th.do(newReq(http.MethodGet, "/api/artifacts/demo-site/export.zip", nil)); unauth.Code != http.StatusUnauthorized {
		t.Fatalf("export.zip without auth: got %d, want 401", unauth.Code)
	}
	expReq := newReq(http.MethodGet, "/api/artifacts/demo-site/export.zip?v=1", nil)
	expReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	expRec := th.do(expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("export.zip status=%d body=%s", expRec.Code, expRec.Body.String())
	}
	if ct := expRec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("export.zip Content-Type=%q, want application/zip", ct)
	}
	zr, err := zip.NewReader(bytes.NewReader(expRec.Body.Bytes()), int64(expRec.Body.Len()))
	if err != nil {
		t.Fatalf("exported bytes aren't valid zip: %v", err)
	}
	foundFiles := map[string]bool{}
	for _, f := range zr.File {
		foundFiles[f.Name] = true
	}
	if !foundFiles["index.html"] || !foundFiles["mixtape-artifact.json"] {
		t.Fatalf("exported zip missing expected files: %v", foundFiles)
	}
}

func startFakeTXTDNSServer(t *testing.T, expectedHost, txtVal string) string {
	t.Helper()
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	t.Cleanup(func() { ignoreErr(pc.Close()) })
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, rErr := pc.ReadFrom(buf)
			if rErr != nil {
				return
			}
			if n < 12 {
				continue
			}
			// Build minimal valid DNS response copying the question section and appending one TXT answer.
			qEnd := 12
			for qEnd < n && buf[qEnd] != 0 {
				qEnd += int(buf[qEnd]) + 1
			}
			if qEnd+5 > n {
				continue
			}
			question := buf[12 : qEnd+5]
			var resp bytes.Buffer
			// Header: ID, Flags (QR=1, RD=1, RA=1), QDCOUNT=1, ANCOUNT=1 (or 0), NSCOUNT=0, ARCOUNT=0
			resp.Write(buf[0:2])
			resp.Write([]byte{0x81, 0x80, 0x00, 0x01})
			if txtVal != "" && strings.Contains(strings.ToLower(string(question)), strings.Split(expectedHost, ".")[0]) {
				resp.Write([]byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x00})
				resp.Write(question)
				// Pointer to question name at offset 12 (0xC00C), Type TXT (16), Class IN (1), TTL 60.
				resp.Write([]byte{0xC0, 0x0C, 0x00, 0x10, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3C})
				if len(txtVal) > 255 {
					continue
				}
				var rdLen [2]byte
				binary.BigEndian.PutUint16(rdLen[:], uint16(len(txtVal)+1)) // #nosec G115 -- len(txtVal) <= 255 checked above
				resp.Write(rdLen[:])
				resp.WriteByte(byte(len(txtVal))) // #nosec G115 -- len(txtVal) <= 255 checked above
				resp.WriteString(txtVal)
			} else {
				resp.Write([]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00})
				resp.Write(question)
			}
			_, wErr := pc.WriteTo(resp.Bytes(), addr)
			ignoreErr(wErr)
		}
	}()
	return pc.LocalAddr().String()
}

func TestArtifactsSharesAndDomainsAdminRoutes(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	enableArtifactsOnHub(t, th)
	th.state.ArtifactPublicOrigin = "https://share.example.test"

	// Publish a minimal artifact first.
	z := makeZipBytes(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{{"index.html", []byte("hi"), 0o644}})
	upReq := newReq(http.MethodPost, "/api/artifacts/report/zip", bytes.NewReader(z))
	upReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if rec := th.do(upReq); rec.Code != http.StatusOK {
		t.Fatalf("publish report zip: %d %s", rec.Code, rec.Body.String())
	}

	// Paired machine (agent) token MUST get 403 on owner-only share & domain admin endpoints.
	paired, err := th.state.Writer.Clients.Pair("worker-box", "ops", "")
	if err != nil {
		t.Fatal(err)
	}
	agentShareReq := newReq(http.MethodPost, "/api/admin/artifacts/report/shares", bytes.NewReader(mustMarshalJSON(t, map[string]any{"label": "bad"})))
	agentShareReq.Header.Set("Authorization", "Bearer "+paired.Token)
	if rec := th.do(agentShareReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for agent share creation, got %d", rec.Code)
	}

	// Owner creates password-protected expiring share link.
	shareRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/report/shares", map[string]any{
		"label":    "Board review",
		"expires":  "7d",
		"password": "correct-horse-battery",
	})
	if shareRec.Code != http.StatusOK {
		t.Fatalf("POST share status=%d body=%s", shareRec.Code, shareRec.Body.String())
	}
	shareBody := decodeMap(t, shareRec)
	shareURL, okURL := shareBody["url"].(string)
	if !okURL || !strings.HasPrefix(shareURL, "https://share.example.test/s/") {
		t.Fatalf("unexpected share URL: %q", shareURL)
	}
	shareObj, okShare := shareBody["share"].(map[string]any)
	if !okShare || shareObj["password"] != true || shareObj["live"] != true {
		t.Fatalf("unexpected share view: %v", shareBody["share"])
	}
	if _, hasHash := shareObj["token_hash"]; hasHash {
		t.Fatalf("share view MUST NOT expose token_hash: %v", shareObj)
	}
	if strings.Contains(shareRec.Body.String(), "correct-horse-battery") {
		t.Fatalf("share response leaked plaintext password!")
	}

	// GET /api/admin/artifacts/{slug}/shares MUST never expose token_hash or password hash.
	listShares := doCLIJSON(t, th, http.MethodGet, "/api/admin/artifacts/report/shares", nil)
	if listShares.Code != http.StatusOK {
		t.Fatalf("GET shares status=%d body=%s", listShares.Code, listShares.Body.String())
	}
	if strings.Contains(listShares.Body.String(), "token_hash") || strings.Contains(listShares.Body.String(), "salt") {
		t.Fatalf("GET shares leaked token_hash or password hash: %s", listShares.Body.String())
	}

	// Bad expires rejected.
	if badExp := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/report/shares", map[string]any{"expires": "999d"}); badExp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 999d expires, got %d", badExp.Code)
	}

	// Custom domains: refuse own/share host, add valid domain, list with records, check DNS+probe, attach, remove.
	if ownRec := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/domains", map[string]any{"name": "share.example.test"}); ownRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 refusing share host as custom domain, got %d body=%s", ownRec.Code, ownRec.Body.String())
	}

	addDom := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/domains", map[string]any{"name": "docs.example.org", "target": "report"})
	if addDom.Code != http.StatusOK {
		t.Fatalf("add domain status=%d body=%s", addDom.Code, addDom.Body.String())
	}
	domView := decodeMap(t, addDom)
	records, okRecs := domView["records"].([]any)
	if !okRecs || len(records) < 2 {
		t.Fatalf("expected TXT and CNAME/A records, got %v", domView["records"])
	}
	txtRecord, okTXT := records[0].(map[string]any)
	if !okTXT {
		t.Fatalf("expected TXT record map, got %T", records[0])
	}
	txtValue, okVal := txtRecord["value"].(string)
	if !okVal || !strings.HasPrefix(txtValue, "mixtape-verify=") {
		t.Fatalf("unexpected TXT value: %q", txtValue)
	}

	// Duplicate domain rejected with 409.
	if dupDom := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/domains", map[string]any{"name": "docs.example.org"}); dupDom.Code != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate domain, got %d", dupDom.Code)
	}

	// Check domain with fake UDP DNS server returning valid TXT record + probe success -> active.
	dnsAddr := startFakeTXTDNSServer(t, "_mixtape-challenge.docs.example.org", txtValue)
	th.state.ArtifactDNSResolver = dnsAddr
	th.state.ArtifactDomainProbe = func(_ context.Context, host, challenge string) error {
		if host != "docs.example.org" || !strings.HasSuffix(txtValue, challenge) {
			return errors.New("unexpected probe target")
		}
		return nil
	}
	chkDom := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/domains/check", map[string]any{"name": "docs.example.org"})
	if chkDom.Code != http.StatusOK {
		t.Fatalf("domain check status=%d body=%s", chkDom.Code, chkDom.Body.String())
	}
	chkView := decodeMap(t, chkDom)
	if !strings.Contains(chkDom.Body.String(), "active") {
		t.Fatalf("expected active status after valid DNS + probe, got %v", chkView["status"])
	}

	// Probe failure with valid TXT -> verified.
	th.state.ArtifactDomainProbe = func(_ context.Context, _, _ string) error {
		return errors.New("not reaching listener")
	}
	chkDom2 := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/domains/check", map[string]any{"name": "docs.example.org"})
	if chkDom2.Code != http.StatusOK || !strings.Contains(chkDom2.Body.String(), "verified") {
		t.Fatalf("expected verified status when TXT present and probe fails, got %d %s", chkDom2.Code, chkDom2.Body.String())
	}

	// Attach & Remove domain.
	attDom := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/domains/attach", map[string]any{"name": "docs.example.org", "target": "all"})
	if attDom.Code != http.StatusOK {
		t.Fatalf("attach domain status=%d body=%s", attDom.Code, attDom.Body.String())
	}
	remDom := doCLIJSON(t, th, http.MethodPost, "/api/admin/artifacts/domains/remove", map[string]any{"name": "docs.example.org"})
	if remDom.Code != http.StatusOK {
		t.Fatalf("remove domain status=%d body=%s", remDom.Code, remDom.Body.String())
	}
	listDom := doCLIJSON(t, th, http.MethodGet, "/api/admin/artifacts/domains", nil)
	doms, okDoms := decodeMap(t, listDom)["domains"].([]any)
	if !okDoms || len(doms) != 0 {
		t.Fatalf("expected empty domain list after remove, got %s", listDom.Body.String())
	}
	_ = artifacts.DefaultSiteConfig()
}

type customZipEntry struct {
	name      string
	body      []byte
	creatorOS uint16 // 3 = Unix, 19 = macOS (OS X)
	posixMode uint16 // high 16 bits of ExternalAttrs (e.g. 0o120777 for symlink)
}

func makeCustomPOSIXZipBytes(t *testing.T, entries []customZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{
			Name:           e.name,
			Method:         zip.Deflate,
			CreatorVersion: (e.creatorOS << 8) | 20,
			ExternalAttrs:  uint32(e.posixMode) << 16,
		}
		fw, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("create custom zip entry %s: %v", e.name, err)
		}
		if _, err := fw.Write(e.body); err != nil {
			t.Fatalf("write custom zip entry %s: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close custom zip: %v", err)
	}
	return buf.Bytes()
}

func listArtifactBlobFiles(t *testing.T, stateDir string) []string {
	t.Helper()
	blobsRoot := filepath.Join(stateDir, "artifacts", ".blobs")
	var files []string
	err := filepath.WalkDir(blobsRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walk blobs dir: %v", err)
	}
	return files
}

func TestArtifactsZipRejectsMacOSSymlinksAndNonRegularPOSIXModes(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	enableArtifactsOnHub(t, th)

	rejectCases := []struct {
		name    string
		entry   customZipEntry
		wantSub string
	}{
		{
			name:    "macos-symlink",
			entry:   customZipEntry{name: "link.html", body: []byte("/etc/passwd"), creatorOS: 19, posixMode: 0o120777},
			wantSub: "symlink",
		},
		{
			name:    "macos-symlink-trailing-slash",
			entry:   customZipEntry{name: "linkdir/", body: nil, creatorOS: 19, posixMode: 0o120777},
			wantSub: "symlink",
		},
		{
			name:    "unix-fifo",
			entry:   customZipEntry{name: "pipe.dat", body: []byte("x"), creatorOS: 3, posixMode: 0o010644},
			wantSub: "regular file",
		},
		{
			name:    "macos-fifo",
			entry:   customZipEntry{name: "pipe.dat", body: []byte("x"), creatorOS: 19, posixMode: 0o010644},
			wantSub: "regular file",
		},
		{
			name:    "unix-char-device",
			entry:   customZipEntry{name: "null.dev", body: []byte(""), creatorOS: 3, posixMode: 0o020600},
			wantSub: "regular file",
		},
		{
			name:    "macos-block-device",
			entry:   customZipEntry{name: "disk.dev", body: []byte(""), creatorOS: 19, posixMode: 0o060600},
			wantSub: "regular file",
		},
		{
			name:    "dir-mode-on-file-entry",
			entry:   customZipEntry{name: "notadir", body: []byte("oops"), creatorOS: 19, posixMode: 0o040755},
			wantSub: "regular file",
		},
		{
			name:    "unix-dir-mode-on-file-entry",
			entry:   customZipEntry{name: "notadir", body: []byte("oops"), creatorOS: 3, posixMode: 0o040755},
			wantSub: "regular file",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			z := makeCustomPOSIXZipBytes(t, []customZipEntry{tc.entry})
			// Sanity-check that archive/zip preserved CreatorVersion high byte as expected.
			if idx := bytes.Index(z, []byte{0x50, 0x4b, 0x01, 0x02}); idx < 0 || uint16(z[idx+5]) != tc.entry.creatorOS {
				t.Fatalf("test zip did not preserve creatorOS=%d in central directory header", tc.entry.creatorOS)
			}
			req := newReq(http.MethodPost, "/api/artifacts/posix-site/zip", bytes.NewReader(z))
			req.Header.Set("Authorization", "Bearer "+th.cliToken)
			rec := th.do(req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: expected 400, got %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
			if !strings.Contains(strings.ToLower(rec.Body.String()), tc.wantSub) {
				t.Fatalf("%s: expected %q in body, got %s", tc.name, tc.wantSub, rec.Body.String())
			}
		})
	}

	// Valid macOS zip with trailing-slash directory (0o040755) and regular file (0o100644) succeeds.
	okZip := makeCustomPOSIXZipBytes(t, []customZipEntry{
		{name: "subdir/", body: nil, creatorOS: 19, posixMode: 0o040755},
		{name: "subdir/index.html", body: []byte("<h1>macOS ok</h1>"), creatorOS: 19, posixMode: 0o100644},
	})
	okReq := newReq(http.MethodPost, "/api/artifacts/posix-site/zip", bytes.NewReader(okZip))
	okReq.Header.Set("Authorization", "Bearer "+th.cliToken)
	if okRec := th.do(okReq); okRec.Code != http.StatusOK {
		t.Fatalf("expected valid macOS zip to succeed, got %d body=%s", okRec.Code, okRec.Body.String())
	}
}

func TestArtifactsZipSecretScanBeforePutBlobLeavesZeroBlobs(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	enableArtifactsOnHub(t, th)

	canary := "ghp_1234567890abcdefghijklmnopqrstuvwxyz"
	cases := []struct {
		name    string
		entries []struct {
			name string
			body []byte
			mode os.FileMode
		}
	}{
		{
			name: "secret-in-dotenv-and-shell",
			entries: []struct {
				name string
				body []byte
				mode os.FileMode
			}{
				{"index.html", []byte("<h1>Clean sibling</h1>"), 0o644},
				{".env", []byte("GITHUB_TOKEN=" + canary + "\n"), 0o644},
				{"deploy.sh", []byte("#!/bin/sh\nexport TOKEN=" + canary + "\n"), 0o644},
			},
		},
		{
			name: "secret-in-shell-only",
			entries: []struct {
				name string
				body []byte
				mode os.FileMode
			}{
				{"index.html", []byte("<h1>Clean</h1>"), 0o644},
				{"scripts/run.sh", []byte("API_KEY=" + canary + "\n"), 0o644},
			},
		},
		{
			name: "secret-in-binary-printable-run",
			entries: []struct {
				name string
				body []byte
				mode os.FileMode
			}{
				{"index.html", []byte("<h1>Clean</h1>"), 0o644},
				{"payload.bin", append([]byte{0xff, 0xfe, 0x00, 0x01}, []byte("TOKEN="+canary+"\x00")...), 0o644},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beforeBlobs := listArtifactBlobFiles(t, th.stateDir)
			z := makeZipBytes(t, tc.entries)
			req := newReq(http.MethodPost, "/api/artifacts/secret-site/zip", bytes.NewReader(z))
			req.Header.Set("Authorization", "Bearer "+th.cliToken)
			rec := th.do(req)
			if rec.Code < 400 || rec.Code >= 500 {
				t.Fatalf("%s: expected 4xx refusal, got %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), canary) {
				t.Fatalf("%s: response leaked secret canary!", tc.name)
			}
			afterBlobs := listArtifactBlobFiles(t, th.stateDir)
			if len(afterBlobs) != len(beforeBlobs) {
				t.Fatalf("%s: secret zip left orphaned blobs on disk! before=%v after=%v", tc.name, beforeBlobs, afterBlobs)
			}
		})
	}
}
