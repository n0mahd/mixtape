package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
)

type stubListenerControl struct {
	applied []*netip.AddrPort
}

func (c *stubListenerControl) Apply(_ context.Context, addr *netip.AddrPort) error {
	if addr == nil {
		c.applied = append(c.applied, nil)
		return nil
	}
	cp := *addr
	c.applied = append(c.applied, &cp)
	return nil
}

func enableTestArtifacts(t *testing.T, srv *Server, st *hubapi.State) *store.FSArtifactStore {
	t.Helper()
	artStore, err := store.OpenFSArtifactStore(st.Writer.StateDir, artifacts.DefaultQuotaBytes)
	if err != nil {
		t.Fatalf("OpenFSArtifactStore: %v", err)
	}
	st.WithArtifacts(artStore)
	cfgPath := filepath.Join(st.Sources.Knowledge, filepath.FromSlash(artifacts.ArtifactsFile))
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o750); err != nil {
		t.Fatalf("mkdir mixtape: %v", err)
	}
	if err := os.WriteFile(cfgPath, []byte(store.ArtifactConfigTOML(artifacts.Settings{Enabled: true})), 0o600); err != nil {
		t.Fatalf("write artifacts.toml: %v", err)
	}
	st.Invalidate()
	_ = srv
	return artStore
}

// publishTestArtifactVersion publishes one HTML file to slug and returns the published version.
func publishTestArtifactVersion(t *testing.T, st artifacts.ArtifactStore, slug, title, htmlBody string, target artifacts.Target) artifacts.VersionNo {
	t.Helper()
	data := []byte(htmlBody)
	sum := sha256.Sum256(data)
	bid, err := artifacts.ParseBlobID(hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatalf("ParseBlobID: %v", err)
	}
	started, err := st.Start(artifacts.OwnerPublisher(), artifacts.PublishStart{
		Slug:   slug,
		Title:  &title,
		Target: target,
		Files:  []artifacts.WireFile{{Path: "index.html", SHA256: bid, Size: uint64(len(data))}},
	})
	if err != nil {
		t.Fatalf("Start(%s): %v", slug, err)
	}
	for _, miss := range started.Missing {
		if _, pErr := st.PutBlob(artifacts.OwnerPublisher(), &miss, artifacts.MaxFileBytes, bytes.NewReader(data)); pErr != nil {
			t.Fatalf("PutBlob: %v", pErr)
		}
	}
	pub, err := st.Finish(artifacts.OwnerPublisher(), artifacts.PublishFinish{Draft: started.Draft})
	if err != nil {
		t.Fatalf("Finish(%s): %v", slug, err)
	}
	return pub.Version
}

func TestSettingsArtifactsPublicValidationAndActionDispatch(t *testing.T) {
	srv, st, origin, cookie := newWhiteBoxTestServer(t)
	_ = enableTestArtifacts(t, srv, st)
	ctrl := &stubListenerControl{}
	srv.artifacts.SetListenerControl(ctrl)

	csrf := wbCSRF(t, origin, cookie)

	// 1. Reject non-loopback bind and privileged ports.
	for _, badBind := range []string{"0.0.0.0:8787", "192.168.1.5:8787", "127.0.0.1:80", "127.0.0.1:1023"} {
		resp := wbPostForm(t, origin, "/settings/artifacts/public", cookie, url.Values{
			"csrf":   {csrf},
			"action": {"enable"},
			"bind":   {badBind},
		}, nil)
		if resp.status != http.StatusBadRequest {
			t.Fatalf("bad bind %q status=%d want 400", badBind, resp.status)
		}
	}

	// 2. Reject invalid schemes and Hub-origin collision on public_url.
	for _, badURL := range []string{"javascript:alert(1)", "ftp://share.example.org", "https://localhost:8443"} {
		resp := wbPostForm(t, origin, "/settings/artifacts/public", cookie, url.Values{
			"csrf":       {csrf},
			"action":     {"enable"},
			"bind":       {"127.0.0.1:8787"},
			"public_url": {badURL},
		}, nil)
		if resp.status != http.StatusBadRequest {
			t.Fatalf("bad public_url %q status=%d want 400", badURL, resp.status)
		}
	}

	// Verify Hub-origin collision check directly with a domain-based Hub origin.
	if _, msg := validateUIArtifactPublicURL("https://hub.example.org", "hub.example.org", nil); msg == "" {
		t.Fatalf("expected Hub-origin collision error for hub.example.org")
	}
	if _, msg := validateUIArtifactPublicURL("https://sub.hub.example.org", "hub.example.org", nil); msg == "" {
		t.Fatalf("expected Hub-origin subdomain collision error")
	}
	if got, msg := validateUIArtifactPublicURL("http://share.example.org/", "hub.example.org", nil); msg != "" || got != "http://share.example.org" {
		t.Fatalf("expected http:// scheme allowed, got (%q, %q)", got, msg)
	}

	// 3. Enable with valid loopback bind, valid https public_url, and custom SafeNext.
	respEnable := wbPostForm(t, origin, "/settings/artifacts/public", cookie, url.Values{
		"csrf":       {csrf},
		"action":     {"enable"},
		"bind":       {"127.0.0.1:8787"},
		"public_url": {"https://share.example.org"},
		"next":       {"/artifacts/domains"},
	}, nil)
	if respEnable.status != http.StatusSeeOther || respEnable.header.Get("Location") != "/artifacts/domains?flash=listener_on" {
		t.Fatalf("enable status=%d loc=%q body=%q", respEnable.status, respEnable.header.Get("Location"), respEnable.body)
	}
	if cfg := srv.artifacts.Config(); cfg.Bind != "127.0.0.1:8787" || cfg.PublicURL != "https://share.example.org" {
		t.Fatalf("config after enable = %+v", cfg)
	}

	// 4. Clearing public_url via save succeeds.
	respClear := wbPostForm(t, origin, "/settings/artifacts/public", cookie, url.Values{
		"csrf":       {csrf},
		"action":     {"save"},
		"bind":       {"127.0.0.1:8787"},
		"public_url": {""},
		"next":       {"https://evil.example/steal"},
	}, nil)
	if respClear.status != http.StatusSeeOther {
		t.Fatalf("clear public_url status=%d body=%q", respClear.status, respClear.body)
	}
	if strings.Contains(respClear.header.Get("Location"), "evil.example") {
		t.Fatalf("SafeNext failed to strip external next: %q", respClear.header.Get("Location"))
	}
	if cfg := srv.artifacts.Config(); cfg.PublicURL != "" {
		t.Fatalf("expected PublicURL cleared, got %q", cfg.PublicURL)
	}

	// 5. Disable via action=disable stops listener.
	respDisable := wbPostForm(t, origin, "/settings/artifacts/public", cookie, url.Values{
		"csrf":   {csrf},
		"action": {"disable"},
		"next":   {"/artifacts/domains"},
	}, nil)
	if respDisable.status != http.StatusSeeOther || respDisable.header.Get("Location") != "/artifacts/domains?flash=listener_off" {
		t.Fatalf("disable status=%d loc=%q body=%q", respDisable.status, respDisable.header.Get("Location"), respDisable.body)
	}
	if srv.artifacts.Config().Bind != "" {
		t.Fatalf("expected Bind cleared after disable, got %q", srv.artifacts.Config().Bind)
	}
	if len(ctrl.applied) == 0 || ctrl.applied[len(ctrl.applied)-1] != nil {
		t.Fatalf("expected ListenerControl.Apply(nil) on disable")
	}
}

func startStubTXTDNSServer(t *testing.T, txtValue string) string {
	t.Helper()
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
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
			// Locate end of question section.
			off := 12
			for off < n && buf[off] != 0 {
				off += int(buf[off]) + 1
			}
			if off+5 > n {
				continue
			}
			qEnd := off + 5

			var resp bytes.Buffer
			// Header: same ID, QR=1 AA=1 RD=1 RA=1, QDCOUNT=1, ANCOUNT=1
			resp.Write(buf[:2])
			resp.Write([]byte{0x85, 0x80})
			resp.Write([]byte{0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00})
			// Question copy
			resp.Write(buf[12:qEnd])
			// Answer: pointer to name at offset 12 (0xC00C), TYPE TXT (16), CLASS IN (1), TTL 60
			resp.Write([]byte{0xc0, 0x0c, 0x00, 0x10, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3c})
			txtBytes := []byte(txtValue)
			if len(txtBytes) > 255 {
				continue
			}
			var rdLen [2]byte
			binary.BigEndian.PutUint16(rdLen[:], uint16(len(txtBytes)+1)) // #nosec G115 -- len(txtBytes) <= 255 checked above
			resp.Write(rdLen[:])
			resp.WriteByte(byte(len(txtBytes))) // #nosec G115 -- len(txtBytes) <= 255 checked above
			resp.Write(txtBytes)
			_, wErr := pc.WriteTo(resp.Bytes(), addr)
			ignoreErr(wErr)
		}
	}()
	return pc.LocalAddr().String()
}

func TestCheckArtifactDomainStatusDNSAndOutwardProbe(t *testing.T) {
	dn, err := artifacts.ParseDomainName("docs.example.org")
	if err != nil {
		t.Fatalf("ParseDomainName: %v", err)
	}
	d := artifacts.Domain{
		Name:      dn,
		Challenge: "deadbeef0123456789abcdef01234567",
		Status:    artifacts.DomainStatus{Value: artifacts.DomainPendingDNS{}},
		Target:    artifacts.DomainTarget{Value: artifacts.DomainTargetAllPublic{}},
	}
	dnsAddr := startStubTXTDNSServer(t, "mixtape-verify="+d.Challenge)

	// 1. Strict outward dialer must refuse loopback and private IPs.
	if _, dialErr := strictOutwardDialContext(context.Background(), "tcp", "127.0.0.1:443"); dialErr == nil {
		t.Fatalf("strictOutwardDialContext must refuse loopback IP literal")
	}
	if _, dialErr := strictOutwardDialContext(context.Background(), "tcp", "localhost:443"); dialErr == nil {
		t.Fatalf("strictOutwardDialContext must refuse localhost")
	}

	origProbe := artifactDomainProbeFn
	t.Cleanup(func() { artifactDomainProbeFn = origProbe })

	// 2. When DNS TXT matches AND probe succeeds -> DomainActive{}.
	var probedHost, probedChal string
	artifactDomainProbeFn = func(_ context.Context, host, challenge string) error {
		probedHost = host
		probedChal = challenge
		return nil
	}
	stActive := checkArtifactDomainStatus(context.Background(), dnsAddr, d)
	if _, ok := stActive.Value.(artifacts.DomainActive); !ok {
		t.Fatalf("expected DomainActive when DNS+probe succeed, got %T", stActive.Value)
	}
	if probedHost != "docs.example.org" || probedChal != d.Challenge {
		t.Fatalf("probed=(%q, %q) want (%q, %q)", probedHost, probedChal, "docs.example.org", d.Challenge)
	}

	// 3. When DNS TXT matches AND probe fails -> DomainVerified{}.
	artifactDomainProbeFn = func(_ context.Context, _, _ string) error {
		return errors.New("not reaching listener")
	}
	stVerified := checkArtifactDomainStatus(context.Background(), dnsAddr, d)
	if _, ok := stVerified.Value.(artifacts.DomainVerified); !ok {
		t.Fatalf("expected DomainVerified when probe fails, got %T", stVerified.Value)
	}
}

func TestArtifactsListFiltersAndDetailParity(t *testing.T) {
	srv, st, origin, cookie := newWhiteBoxTestServer(t)
	artStore := enableTestArtifacts(t, srv, st)
	srv.artifacts.SetConfig(ArtifactConfig{
		Bind:      "127.0.0.1:8787",
		PublicURL: "https://share.example.org",
	})

	// Create 3 artifacts: priv-art (private), pub-art (public), shared-art (private + live share).
	publishTestArtifactVersion(t, artStore, "priv-art", "Private Art", "<h1>priv</h1>", artifacts.TargetLive)
	publishTestArtifactVersion(t, artStore, "pub-art", "Public Art", "<h1>pub v1</h1>", artifacts.TargetLive)
	pubSlug, err := artifacts.NewSiteSlug("pub-art")
	if err != nil {
		t.Fatalf("NewSiteSlug pub-art: %v", err)
	}
	if _, vErr := artStore.SetVisibility(artifacts.OwnerPublisher(), pubSlug, artifacts.VisibilityPublic); vErr != nil {
		t.Fatalf("SetVisibility: %v", vErr)
	}
	publishTestArtifactVersion(t, artStore, "shared-art", "Shared Art", "<h1>shared</h1>", artifacts.TargetLive)
	sharedSlug, err := artifacts.NewSiteSlug("shared-art")
	if err != nil {
		t.Fatalf("NewSiteSlug shared-art: %v", err)
	}
	tokHash := sha256.Sum256([]byte("test-share-token-0123456789abcdef0123456789a"))
	if _, sErr := artStore.CreateShare(artifacts.OwnerPublisher(), sharedSlug, artifacts.ShareLink{
		ID:        "share1",
		TokenHash: artifacts.Hex32(tokHash),
		Label:     "Review",
		CreatedAt: nowUnix(),
	}); sErr != nil {
		t.Fatalf("CreateShare: %v", sErr)
	}

	// Verify ?filter=private|public|shared on /artifacts.
	respPub := doWhiteBoxGet(t, origin, "/artifacts?filter=public", cookie, "")
	if respPub.status != http.StatusOK || !strings.Contains(respPub.body, "Public Art") || strings.Contains(respPub.body, "Private Art") {
		t.Fatalf("GET /artifacts?filter=public failed: status=%d", respPub.status)
	}
	respPriv := doWhiteBoxGet(t, origin, "/artifacts?filter=private", cookie, "")
	if respPriv.status != http.StatusOK || !strings.Contains(respPriv.body, "Private Art") || strings.Contains(respPriv.body, "Public Art") {
		t.Fatalf("GET /artifacts?filter=private failed: status=%d", respPriv.status)
	}
	respShared := doWhiteBoxGet(t, origin, "/artifacts?filter=shared", cookie, "")
	if respShared.status != http.StatusOK || !strings.Contains(respShared.body, "Shared Art") || strings.Contains(respShared.body, "Private Art") {
		t.Fatalf("GET /artifacts?filter=shared failed: status=%d", respShared.status)
	}

	// Add domains: active exact domain attached to pub-art, plus another exact domain attachable to pub-art.
	dnAttached, err := artifacts.ParseDomainName("pub.example.org")
	if err != nil {
		t.Fatalf("ParseDomainName pub: %v", err)
	}
	if uErr := artStore.UpsertDomain(artifacts.OwnerPublisher(), artifacts.Domain{
		Name:      dnAttached,
		Challenge: "aaaa",
		Status:    artifacts.DomainStatus{Value: artifacts.DomainActive{}},
		Target:    artifacts.DomainTarget{Value: artifacts.DomainTargetArtifact{Slug: pubSlug}},
	}); uErr != nil {
		t.Fatalf("UpsertDomain attached: %v", uErr)
	}
	dnOther, err := artifacts.ParseDomainName("other.example.org")
	if err != nil {
		t.Fatalf("ParseDomainName other: %v", err)
	}
	if uErr := artStore.UpsertDomain(artifacts.OwnerPublisher(), artifacts.Domain{
		Name:      dnOther,
		Challenge: "bbbb",
		Status:    artifacts.DomainStatus{Value: artifacts.DomainActive{}},
		Target:    artifacts.DomainTarget{Value: artifacts.DomainTargetAllPublic{}},
	}); uErr != nil {
		t.Fatalf("UpsertDomain other: %v", uErr)
	}

	// Publish v2..v52 on pub-art so MoreVersions > 0 and v1 is an old version.
	for i := 2; i <= 52; i++ {
		publishTestArtifactVersion(t, artStore, "pub-art", "Public Art", fmt.Sprintf("<h1>pub v%d</h1>", i), artifacts.TargetLive)
	}

	// Check sharing tab: PublicURLs, Attached, AttachableDomains, SeenByOthers.
	respShareTab := doWhiteBoxGet(t, origin, "/artifacts/pub-art?tab=sharing", cookie, "")
	if respShareTab.status != http.StatusOK {
		t.Fatalf("GET sharing tab status=%d", respShareTab.status)
	}
	for _, want := range []string{
		"https://pub.example.org/",
		"https://other.example.org/pub-art/",
		`data-art-default-target="preview"`,
		"other.example.org",
		"pub.example.org",
	} {
		if !strings.Contains(respShareTab.body, want) {
			t.Fatalf("sharing tab missing %q", want)
		}
	}

	// Check versions tab: MoreVersions = 2 older versions not shown.
	respVerTab := doWhiteBoxGet(t, origin, "/artifacts/pub-art?tab=versions", cookie, "")
	if !strings.Contains(respVerTab.body, "2 older versions not shown.") {
		t.Fatalf("versions tab missing MoreVersions line")
	}

	// Check old-version files tab (?tab=files&v=1): file link uses siteRef (pub-art--v1) and tabs preserve v=1.
	respFilesOld := doWhiteBoxGet(t, origin, "/artifacts/pub-art?tab=files&v=1", cookie, "")
	if respFilesOld.status != http.StatusOK {
		t.Fatalf("GET files&v=1 status=%d", respFilesOld.status)
	}
	if !strings.Contains(respFilesOld.body, "/a/pub-art--v1/index.html") {
		t.Fatalf("old-version file link must use siteRef pub-art--v1")
	}
	if !strings.Contains(respFilesOld.body, "/artifacts/pub-art?tab=versions&amp;v=1") {
		t.Fatalf("tab links must preserve ?v=1")
	}
}
