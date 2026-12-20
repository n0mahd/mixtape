package artifacts

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSlugsSiteRefsAndPaths(t *testing.T) {
	for _, good := range []string{"a1", "my-site", "x", "0", "abc-def-9", strings.Repeat("a", 50)} {
		if _, err := NewSiteSlug(good); err != nil {
			t.Errorf("NewSiteSlug(%q) unexpected err: %v", good, err)
		}
	}
	for _, bad := range []string{
		"", "-a", "a-", "a--b", "A", "a_b", "a.b",
		"www", "api", "s", "a", "well-known", "hub", "index", "blob",
		strings.Repeat("a", 51),
	} {
		if _, err := NewSiteSlug(bad); err == nil {
			t.Errorf("NewSiteSlug(%q) expected error", bad)
		}
	}
	if s, ok := SuggestSiteSlug("My Great Site!"); !ok || s != "my-great-site" {
		t.Fatalf("SuggestSiteSlug = (%q, %v)", s, ok)
	}
	if s, ok := SuggestSiteSlug("API"); !ok || s != "api-site" {
		t.Fatalf("SuggestSiteSlug(API) = (%q, %v)", s, ok)
	}
	if _, ok := SuggestSiteSlug("!!!"); ok {
		t.Fatal("SuggestSiteSlug(!!!) should fail")
	}

	ref, err := ParseSiteRef("doc")
	if err != nil || ref != (SiteRefLive{SlugValue: "doc"}) {
		t.Fatalf("ParseSiteRef(doc) = (%v, %v)", ref, err)
	}
	vref, err := ParseSiteRef("doc--v12")
	if err != nil || vref.String() != "doc--v12" {
		t.Fatalf("ParseSiteRef(doc--v12) = (%v, %v)", vref, err)
	}
	if vn, ok := vref.Version(); !ok || vn.Get() != 12 {
		t.Fatalf("Version = (%v, %v)", vn, ok)
	}
	for _, bad := range []string{"doc--v0", "doc--v", "doc--x1", "doc--v01", "doc--v1x", "--v1"} {
		if _, err = ParseSiteRef(bad); err == nil {
			t.Errorf("ParseSiteRef(%q) expected error", bad)
		}
	}

	for _, good := range []string{"index.html", "a/b/c.png", "my file.txt", "100%25.txt", ".well/x", "docs/sf.jsonc"} {
		if _, err = NewFilePath(good); err != nil {
			t.Errorf("NewFilePath(%q) err: %v", good, err)
		}
	}
	for _, bad := range []string{
		"", "/abs", "a//b", "./a", "a/../b", "..", `a\b`, "a\x00b", "a\nb",
		"%2e%2e/x", "a/%2E", "a%2fb", "a%5cb", "%00",
		"mixtape-artifact.json", "sf.jsonc",
		strings.Repeat("a", 256), strings.Repeat("a/", 260) + "x",
	} {
		if _, err = NewFilePath(bad); err == nil {
			t.Errorf("NewFilePath(%q) expected error", bad)
		}
	}
	fp, err := NewFilePath("a/B.HTML")
	if err != nil || fp.Extension() != "html" {
		t.Fatalf("Extension = (%q, %v)", fp.Extension(), err)
	}
}

func TestFileSetCaseCollisionsAndPublicVersions(t *testing.T) {
	entry := func(p string) FileEntry {
		fp, err := NewFilePath(p)
		if err != nil {
			t.Fatal(err)
		}
		return FileEntry{Path: fp, Size: 1, MIME: "text/plain"}
	}
	set := NewFileSet()
	if err := set.Insert(entry("Readme.md")); err != nil {
		t.Fatal(err)
	}
	if err := set.Insert(entry("other.md")); err != nil {
		t.Fatal(err)
	}
	if err := set.Insert(entry("README.md")); err == nil {
		t.Fatal("expected case collision on README.md")
	}
	if set.Len() != 2 || set.TotalBytes() != 2 {
		t.Fatalf("set stats = (%d, %d)", set.Len(), set.TotalBytes())
	}
	if err := set.Insert(entry("Docs/a.html")); err != nil {
		t.Fatal(err)
	}
	if err := set.Insert(entry("Docs/sub/b.html")); err != nil {
		t.Fatal(err)
	}
	if err := set.Insert(entry("docs/c.html")); err == nil || !strings.Contains(err.Error(), "differ only in case") {
		t.Fatalf("expected folder case collision, got %v", err)
	}
	if err := set.Insert(entry("Docs/SUB/c.html")); err == nil {
		t.Fatal("expected nested folder case collision")
	}
	if err := set.Insert(entry("readme.md/x.html")); err == nil {
		t.Fatal("expected file/folder collision")
	}
	if err := set.Insert(entry("docs")); err == nil {
		t.Fatal("expected folder/file collision")
	}
	if err := set.Insert(entry("DOCS/SUB")); err == nil {
		t.Fatal("expected nested folder/file collision")
	}
	if err := set.Insert(entry("Docs/sub/c.html")); err != nil {
		t.Fatal(err)
	}
	if set.Len() != 5 {
		t.Fatalf("set.Len() = %d, want 5", set.Len())
	}

	// Public versions & rollback.
	v1, _ := NewVersionNo(1)
	v2, _ := NewVersionNo(2)
	v3, _ := NewVersionNo(3)
	art := Artifact{Slug: "x", Title: "X", Visibility: VisibilityPrivate}
	art.WentLive(v1)
	art.Visibility = VisibilityPublic
	if !art.ServesPublicly(v1) {
		t.Fatal("live version should serve publicly")
	}
	art.NotePublicLive()
	art.WentLive(v2)
	art.Preview = &v3
	if !art.ServesPublicly(v1) || !art.ServesPublicly(v2) || art.ServesPublicly(v3) {
		t.Fatal("preview must not serve publicly")
	}
	art.WentLive(v3)
	if !art.ServesPublicly(v3) {
		t.Fatal("v3 live must serve publicly")
	}
	art.WentLive(v1)
	if !slices.Equal(art.PublicVersions, []VersionNo{v1}) || art.ServesPublicly(v2) || art.ServesPublicly(v3) {
		t.Fatalf("rollback must drop v2/v3: %+v", art.PublicVersions)
	}
}

func TestBlobIDDomainsAndWireJSON(t *testing.T) {
	var id BlobID
	for i := range id {
		id[i] = 0xab
	}
	if len(id.Hex()) != 64 {
		t.Fatalf("hex len = %d", len(id.Hex()))
	}
	parsed, err := ParseBlobID(id.Hex())
	if err != nil || parsed != id {
		t.Fatalf("ParseBlobID = (%v, %v)", parsed, err)
	}
	raw, err := json.Marshal(id)
	if err != nil {
		t.Fatal(err)
	}
	var back BlobID
	if err = json.Unmarshal(raw, &back); err != nil || back != id {
		t.Fatalf("BlobID JSON roundtrip = (%v, %v)", back, err)
	}

	dn, err := ParseDomainName("Docs.Example.org.")
	if err != nil || dn.Value != (DomainExact{Name: "docs.example.org"}) {
		t.Fatalf("ParseDomainName exact = (%+v, %v)", dn, err)
	}
	w, err := ParseDomainName("*.sites.example.org")
	if err != nil || w.Display() != "*.sites.example.org" {
		t.Fatalf("ParseDomainName wildcard = (%+v, %v)", w, err)
	}
	for _, bad := range []string{"localhost", "a..b", "-a.b", "a_b.c", "*.", "x.*.y"} {
		if _, err = ParseDomainName(bad); err == nil {
			t.Errorf("ParseDomainName(%q) expected error", bad)
		}
	}
	dom := Domain{
		Name:      w,
		Challenge: "c",
		Status:    DomainStatus{Value: DomainPendingDNS{}},
		Target:    DomainTarget{Value: DomainTargetArtifact{Slug: "x"}},
	}
	if err = dom.Check(); err == nil {
		t.Fatal("wildcard domain targeting single artifact must fail Check")
	}

	v2, _ := NewVersionNo(2)
	exp10 := uint64(10)
	share := ShareLink{
		ID:        "s1",
		TokenHash: Hex32{7, 7, 7},
		Version:   &v2,
		ExpiresAt: &exp10,
		Password:  &PasswordHash{Salt: Hex16{1}, Iters: 600_000, Hash: Hex32{2}},
		PwEpoch:   1,
		Label:     "team",
		CreatedAt: 1,
	}
	sb, err := json.Marshal(share)
	if err != nil {
		t.Fatal(err)
	}
	var shareBack ShareLink
	if err = json.Unmarshal(sb, &shareBack); err != nil || shareBack.ID != share.ID || shareBack.TokenHash != share.TokenHash {
		t.Fatalf("ShareLink roundtrip = (%+v, %v)", shareBack, err)
	}
	if !share.Live(9) || share.Live(10) {
		t.Fatal("ShareLink.Live boundary mismatch")
	}

	pb, err := json.Marshal(AgentPublisher("box"))
	if err != nil || string(pb) != `{"kind":"agent","machine":"box"}` {
		t.Fatalf("AgentPublisher json = (%s, %v)", pb, err)
	}

	startJSON := `{"slug":"x","files":[{"path":"index.html","sha256":"` + strings.Repeat("ab", 32) + `","size":3}]}`
	var ps PublishStart
	if err = json.Unmarshal([]byte(startJSON), &ps); err != nil || ps.Target != TargetLive || ps.Files[0].Size != 3 {
		t.Fatalf("PublishStart unmarshal = (%+v, %v)", ps, err)
	}
}

func TestConfigJSONCMIMEAndRouting(t *testing.T) {
	cfg, warn, err := ParseSiteConfigJSONC(`{}`)
	if err != nil || !cfg.CleanURLs || cfg.Listing || cfg.Fallback != nil || len(warn) != 0 {
		t.Fatalf("default config = (%+v, %v, %v)", cfg, warn, err)
	}
	cfg, warn, err = ParseSiteConfigJSONC(`{
	  // Spacefast names
	  "cleanUrls": false, /* inline */
	  "spa": true,
	  "directoryListing": true,
	  "redirects": [{"source": "/old/:id", "destination": "/new/:id", "type": 301},],
	  "headers": [{"source": "/assets/*", "headers": [{"key": "Cache-Control", "value": "max-age=60"}]}],
	  "meta": {"title": "T", "favicon": "/fav.png"},
	  "url": "http://x//y",
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CleanURLs || !cfg.Listing || cfg.Fallback == nil || *cfg.Fallback != "index.html" ||
		len(cfg.Redirects) != 1 || cfg.Redirects[0].Status != 301 ||
		len(cfg.Headers) != 1 || cfg.Headers[0].Headers[0].Header != HeaderCacheControl ||
		cfg.Meta.Favicon == nil || *cfg.Meta.Favicon != "fav.png" {
		t.Fatalf("spacefast config mismatch: %+v", cfg)
	}
	if !slices.Equal(warn, []string{"Unknown config key url was ignored."}) {
		t.Fatalf("warnings = %v", warn)
	}

	if got := StripJSONC(`{"a": "// not a comment", "b": "/* nor */",}`); got != `{"a": "// not a comment", "b": "/* nor */"}` {
		t.Fatalf("StripJSONC = %q", got)
	}

	// Non-object top-level JSON (including null) and trailing tokens must be rejected.
	for _, bad := range []string{`null`, "// comment\nnull", `[]`, `123`, `"hi"`, `true`, ``, `{} {}`} {
		if _, _, err = ParseSiteConfigJSONC(bad); err == nil {
			t.Errorf("ParseSiteConfigJSONC(%q) expected error", bad)
		}
	}

	// Nesting depth cap: 128 containers allowed, 129 rejected (even inside unknown keys).
	depth128 := `{"unknown":` + strings.Repeat(`[`, 127) + `1` + strings.Repeat(`]`, 127) + `}`
	if _, _, err = ParseSiteConfigJSONC(depth128); err != nil {
		t.Fatalf("ParseSiteConfigJSONC depth 128 unexpected error: %v", err)
	}
	depth129 := `{"unknown":` + strings.Repeat(`[`, 128) + `1` + strings.Repeat(`]`, 128) + `}`
	if _, _, err = ParseSiteConfigJSONC(depth129); err == nil {
		t.Fatalf("ParseSiteConfigJSONC depth 129 expected error")
	}
	// Braces inside a string literal must not trip the nesting depth cap.
	deepString := `{"meta":{"title":"` + strings.Repeat("{", 200) + `"}}`
	if _, _, err = ParseSiteConfigJSONC(deepString); err != nil {
		t.Fatalf("ParseSiteConfigJSONC braces in string unexpected error: %v", err)
	}

	// MIME types.
	if MIMEForPath("a/index.HTML") != "text/html; charset=utf-8" ||
		MIMEForPath("x.js") != "text/javascript; charset=utf-8" ||
		MIMEForPath("img.webp") != "image/webp" ||
		MIMEForPath("noext") != "application/octet-stream" ||
		!IsTextMIME(MIMEForPath("a.svg")) || !IsTextMIME(MIMEForPath("a.json")) || IsTextMIME(MIMEForPath("a.png")) {
		t.Fatal("MIME mapping mismatch")
	}

	// Routing precedence.
	mkFiles := func(paths ...string) map[FilePath]FileEntry {
		m := make(map[FilePath]FileEntry, len(paths))
		for _, p := range paths {
			fp, fpErr := NewFilePath(p)
			if fpErr != nil {
				t.Fatal(fpErr)
			}
			m[fp] = FileEntry{Path: fp}
		}
		return m
	}
	files := mkFiles("index.html", "about.html", "app.js", "docs/index.md", "guide/index.html", "notes.md", "a b.txt")
	rcfg := DefaultSiteConfig()
	pat, err := NewPattern("/app.js")
	if err != nil {
		t.Fatal(err)
	}
	rcfg.Redirects = append(rcfg.Redirects, Redirect{From: pat, To: "/new.js", Status: 301})

	if got := Resolve(files, rcfg, "/app.js", true); got != (ResolutionRedirect{Status: 301, Location: "/new.js"}) {
		t.Fatalf("/app.js = %#v", got)
	}
	if got := Resolve(files, rcfg, "/", true); got != (ResolutionFile{Path: "index.html", Status: 200}) {
		t.Fatalf("/ = %#v", got)
	}
	if got := Resolve(files, rcfg, "/about", true); got != (ResolutionFile{Path: "about.html", Status: 200}) {
		t.Fatalf("/about = %#v", got)
	}
	if got := Resolve(files, rcfg, "/about.html", true); got != (ResolutionRedirect{Status: 308, Location: "/about"}) {
		t.Fatalf("/about.html = %#v", got)
	}
	if got := Resolve(files, rcfg, "/index.html", true); got != (ResolutionRedirect{Status: 308, Location: "/"}) {
		t.Fatalf("/index.html = %#v", got)
	}
	if got := Resolve(files, rcfg, "/guide/index.html", true); got != (ResolutionRedirect{Status: 308, Location: "/guide/"}) {
		t.Fatalf("/guide/index.html = %#v", got)
	}
	if got := Resolve(files, rcfg, "/docs/", true); got != (ResolutionMarkdown{Path: "docs/index.md"}) {
		t.Fatalf("/docs/ = %#v", got)
	}
	if got := Resolve(files, rcfg, "/notes", true); got != (ResolutionMarkdown{Path: "notes.md"}) {
		t.Fatalf("/notes = %#v", got)
	}
	if got := Resolve(files, rcfg, "/a%20b.txt", true); got != (ResolutionFile{Path: "a b.txt", Status: 200}) {
		t.Fatalf("/a%%20b.txt = %#v", got)
	}
	if got := Resolve(files, rcfg, "/guide", true); got != (ResolutionRedirect{Status: 308, Location: "/guide/"}) {
		t.Fatalf("/guide = %#v", got)
	}
	if got := Resolve(files, rcfg, "/%2e%2e/etc/passwd", true); got != (ResolutionNotFound{}) {
		t.Fatalf("traversal = %#v", got)
	}

	no404 := mkFiles("assets/a.js", "assets/b/c.css")
	listCfg := DefaultSiteConfig()
	listCfg.Listing = true
	if got := Resolve(no404, listCfg, "/assets/", true); got != (ResolutionListing{Dir: "assets/"}) {
		t.Fatalf("listing = %#v", got)
	}
	if got := Listing(no404, "assets/"); !slices.Equal(got, []ListingEntry{{Name: "b", IsFolder: true}, {Name: "a.js", IsFolder: false}}) {
		t.Fatalf("Listing = %+v", got)
	}
}

func TestPolicyMatrix(t *testing.T) {
	agent := AgentPublisher("box")
	priv := Artifact{Slug: "x", Title: "X", Visibility: VisibilityPrivate}
	pub := Artifact{Slug: "x", Title: "X", Visibility: VisibilityPublic}
	delTS := uint64(1)
	gone := Artifact{Slug: "x", Title: "X", Visibility: VisibilityPrivate, DeletedAt: &delTS}
	live := ActionPublish{Target: TargetLive}

	for _, by := range []Publisher{OwnerPublisher(), CLIPublisher()} {
		if eff, err := May(by, live, &pub, 3); err != nil || eff != (EffectivePublish{Target: TargetLive}) {
			t.Fatalf("owner publish live = (%#v, %v)", eff, err)
		}
		if eff, err := May(by, ActionRestore{}, &gone, 0); err != nil || eff != (EffectiveAllowed{}) {
			t.Fatalf("owner restore = (%#v, %v)", eff, err)
		}
	}

	if eff, err := May(agent, live, nil, 0); err != nil || eff != (EffectivePublish{Target: TargetLive}) {
		t.Fatalf("agent new publish = (%#v, %v)", eff, err)
	}
	if eff, err := May(agent, live, &priv, 0); err != nil || eff != (EffectivePublish{Target: TargetLive}) {
		t.Fatalf("agent private publish = (%#v, %v)", eff, err)
	}
	if eff, err := May(agent, live, &priv, 1); err != nil || eff != (EffectivePublish{Target: TargetPreview}) {
		t.Fatalf("agent shared publish must land in preview: (%#v, %v)", eff, err)
	}
	if eff, err := May(agent, live, &pub, 0); err != nil || eff != (EffectivePublish{Target: TargetPreview}) {
		t.Fatalf("agent public publish must land in preview: (%#v, %v)", eff, err)
	}
	if _, err := May(agent, ActionPromote{}, &pub, 0); err == nil {
		t.Fatal("agent must not promote public artifact")
	}
	if _, err := May(agent, ActionDelete{}, &priv, 0); err == nil {
		t.Fatal("agent must not delete artifact")
	}
	var ref Refusal
	if _, err := May(OwnerPublisher(), live, &gone, 0); !errors.As(err, &ref) || ref.Kind != RefusalDeleted {
		t.Fatalf("expected RefusalDeleted, got %v", err)
	}
	if _, err := May(OwnerPublisher(), ActionPromote{}, nil, 0); !errors.As(err, &ref) || ref.Kind != RefusalMissing {
		t.Fatalf("expected RefusalMissing, got %v", err)
	}
}

func TestDNSCodec(t *testing.T) {
	q, err := EncodeQuery(0x1234, "_mixtape-challenge.example.org", QTypeTXT)
	if err != nil {
		t.Fatal(err)
	}
	if q[0] != 0x12 || q[1] != 0x34 || q[12] != 18 {
		t.Fatalf("bad query header: %x", q[:14])
	}
	for _, bad := range []string{"", "a..b", strings.Repeat("a", 64)} {
		if _, err = EncodeQuery(1, bad, QTypeA); err == nil {
			t.Errorf("EncodeQuery(%q) expected error", bad)
		}
	}

	buildResp := func(id uint16, name string, qt QType, answers []struct {
		rtype uint16
		data  []byte
	}) []byte {
		buf, encErr := EncodeQuery(id, name, qt)
		if encErr != nil {
			t.Fatal(encErr)
		}
		buf[2] = 0x81
		buf[3] = 0x80
		buf[7] = byte(len(answers) & 0xff)
		for _, a := range answers {
			buf = append(buf, 0xC0, 12)
			buf = binary.BigEndian.AppendUint16(buf, a.rtype)
			buf = append(buf, 0, 1, 0, 0, 0, 60)
			buf = binary.BigEndian.AppendUint16(buf, uint16(len(a.data)&0xffff))
			buf = append(buf, a.data...)
		}
		return buf
	}

	txt := append([]byte{5}, []byte("hello")...)
	txt = append(txt, 6)
	txt = append(txt, []byte(" world")...)
	resp := buildResp(7, "x.example.org", QTypeTXT, []struct {
		rtype uint16
		data  []byte
	}{
		{16, txt},
		{1, []byte{192, 0, 2, 1}},
		{99, []byte{1, 2}},
	})
	recs, err := ParseAnswer(resp, 7, "X.example.org.")
	if err != nil || len(recs) != 2 || recs[0] != (RecordTXT{Value: "hello world"}) || recs[1] != (RecordA{Addr: IPv4{192, 0, 2, 1}}) {
		t.Fatalf("ParseAnswer = (%#v, %v)", recs, err)
	}

	// Wrong id / name / truncation / pointer loop / NXDOMAIN / SERVFAIL.
	aResp := buildResp(7, "x.example.org", QTypeA, []struct {
		rtype uint16
		data  []byte
	}{{1, []byte{1, 2, 3, 4}}})
	var de DNSError
	if _, err = ParseAnswer(aResp, 8, "x.example.org"); !errors.As(err, &de) || de.Kind != DNSErrMismatch {
		t.Fatalf("expected Mismatch for id, got %v", err)
	}
	if _, err = ParseAnswer(aResp, 7, "y.example.org"); !errors.As(err, &de) || de.Kind != DNSErrMismatch {
		t.Fatalf("expected Mismatch for name, got %v", err)
	}
	for cut := range len(aResp) {
		if _, err = ParseAnswer(aResp[:cut], 7, "x.example.org"); err == nil {
			t.Fatalf("cut %d should fail", cut)
		}
	}
	looped := slices.Clone(aResp)
	at := len(looped) - 16
	looped[at] = 0xC0
	looped[at+1] = byte(at & 0xff)
	if _, err = ParseAnswer(looped, 7, "x.example.org"); !errors.As(err, &de) || de.Kind != DNSErrLoop {
		t.Fatalf("expected Loop, got %v", err)
	}
	nx := slices.Clone(aResp)
	nx[3] = 0x83
	if got, nxErr := ParseAnswer(nx, 7, "x.example.org"); nxErr != nil || len(got) != 0 {
		t.Fatalf("NXDOMAIN = (%#v, %v)", got, nxErr)
	}
	servfail := slices.Clone(aResp)
	servfail[3] = 0x82
	if _, err = ParseAnswer(servfail, 7, "x.example.org"); !errors.As(err, &de) || de.Kind != DNSErrRcode || de.Rcode != 2 {
		t.Fatalf("expected Rcode(2), got %v", err)
	}

	// Truncated question footer (QTYPE/QCLASS) with an == 0 must return DNSErrTruncated.
	emptyResp := buildResp(7, "x.example.org", QTypeA, nil)
	if recs, emptyErr := ParseAnswer(emptyResp, 7, "x.example.org"); emptyErr != nil || len(recs) != 0 {
		t.Fatalf("valid an==0 response = (%#v, %v)", recs, emptyErr)
	}
	for drop := 1; drop <= 4; drop++ {
		if _, err = ParseAnswer(emptyResp[:len(emptyResp)-drop], 7, "x.example.org"); !errors.As(err, &de) || de.Kind != DNSErrTruncated {
			t.Fatalf("truncated question footer (-%d bytes): expected DNSErrTruncated, got %v", drop, err)
		}
	}
}
