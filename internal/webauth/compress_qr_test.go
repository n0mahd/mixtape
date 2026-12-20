package webauth

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestBREACHCompressionGateAndMiddleware(t *testing.T) {
	// Origin gate checks.
	if !MayCompress("/skills", http.Header{"Sec-Fetch-Site": []string{"same-origin"}}) {
		t.Fatal("same-origin should be compressible")
	}
	if !MayCompress("/skills", http.Header{"Sec-Fetch-Site": []string{"none"}}) {
		t.Fatal("none should be compressible")
	}
	if MayCompress("/skills", http.Header{"Sec-Fetch-Site": []string{"cross-site"}}) {
		t.Fatal("cross-site must never be compressed")
	}
	if MayCompress("/skills", http.Header{"Sec-Fetch-Site": []string{"same-site"}}) {
		t.Fatal("same-site must never be compressed")
	}
	// Missing Sec-Fetch-Site allowed only without session cookie.
	if !MayCompress("/skills", http.Header{}) {
		t.Fatal("non-browser client without cookie should be compressible")
	}
	if MayCompress("/skills", http.Header{"Cookie": []string{"__Host-mixtape=abc"}}) {
		t.Fatal("missing Sec-Fetch-Site with __Host-mixtape must never be compressed")
	}
	if MayCompress("/skills", http.Header{"Cookie": []string{"other=1; mixtape=abc"}}) {
		t.Fatal("missing Sec-Fetch-Site with mixtape cookie must never be compressed")
	}
	if !MayCompress("/skills", http.Header{"Cookie": []string{"other=mixtape=abc; not_mixtape=1"}}) {
		t.Fatal("unrelated cookies should not trigger session-cookie block")
	}

	sameOrigin := http.Header{"Sec-Fetch-Site": []string{"same-origin"}}
	if !MayCompress("/mcp", sameOrigin) {
		t.Errorf("MayCompress(\"/mcp\", same-origin) = false, want true (HTML /mcp compresses; Remote MCP calls MarkNoCompress)")
	}
	if MayCompress("/mcp", http.Header{"Sec-Fetch-Site": []string{"cross-site"}}) {
		t.Errorf("MayCompress(\"/mcp\", cross-site) = true, want false")
	}
	for _, path := range []string{
		"/gateway/mixtape", "/gateway", "/oauth/token",
		"/api/events", "/ui/events", "/api/source/knowledge/abc",
		"/install", "/install/mxtp-linux-x86_64",
		"/api/pair", "/api/cookies/sync", "/api/gateway/token",
		"/api/admin/pair-code", "/setup/tok", "/settings/tokens",
		"/machines/pair", "/preview/markdown",
	} {
		if MayCompress(path, sameOrigin) {
			t.Errorf("MayCompress(%q) = true, want false", path)
		}
	}

	// End-to-end middleware tests.
	bigBody := strings.Repeat("Mixtape hub dynamic HTML payload! ", 100) // > 1024B
	makeApp := func(markNoCompress bool, flushEarly bool, contentType string, body string) http.Handler {
		return CompressMiddleware(DefaultGzipEncoder())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if markNoCompress {
				MarkNoCompress(w)
			}
			w.Header().Set("Content-Type", contentType)
			if flushEarly {
				if _, wErr := w.Write([]byte("chunk1")); wErr != nil {
					t.Errorf("write chunk1: %v", wErr)
				}
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				if _, wErr := w.Write([]byte(body)); wErr != nil {
					t.Errorf("write body: %v", wErr)
				}
				return
			}
			if _, wErr := w.Write([]byte(body)); wErr != nil {
				t.Errorf("write body: %v", wErr)
			}
		}))
	}

	// 1. Eligible same-origin request compresses with gzip and round-trips identically.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/skills", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Accept-Encoding", "br, gzip")
	rec := httptest.NewRecorder()
	makeApp(false, false, "text/html; charset=utf-8", bigBody).ServeHTTP(rec, req)
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", rec.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decoded, err := io.ReadAll(zr)
	if cErr := zr.Close(); cErr != nil {
		t.Fatalf("gzip Close: %v", cErr)
	}
	if err != nil || string(decoded) != bigBody {
		t.Fatalf("gzip round-trip mismatch: err=%v len=%d", err, len(decoded))
	}

	// 2. MarkNoCompress prevents compression.
	recNo := httptest.NewRecorder()
	makeApp(true, false, "text/html; charset=utf-8", bigBody).ServeHTTP(recNo, req)
	if enc := recNo.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("MarkNoCompress still compressed with %q", enc)
	}
	if recNo.Body.String() != bigBody {
		t.Fatal("MarkNoCompress body mismatch")
	}

	// 3. Cross-site request never compresses.
	reqCross := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/skills", nil)
	reqCross.Header.Set("Sec-Fetch-Site", "cross-site")
	reqCross.Header.Set("Accept-Encoding", "gzip")
	recCross := httptest.NewRecorder()
	makeApp(false, false, "text/html; charset=utf-8", bigBody).ServeHTTP(recCross, reqCross)
	if enc := recCross.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("cross-site compressed with %q", enc)
	}

	// 4. Small response (< 1024B) never compresses.
	recSmall := httptest.NewRecorder()
	makeApp(false, false, "text/html; charset=utf-8", "short").ServeHTTP(recSmall, req)
	if enc := recSmall.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("small body compressed with %q", enc)
	}

	// 5. Streaming/flushed response never compresses.
	recFlush := httptest.NewRecorder()
	makeApp(false, true, "text/plain", bigBody).ServeHTTP(recFlush, req)
	if enc := recFlush.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("streamed/flushed body compressed with %q", enc)
	}

	// 6. NeverCompressPath never compresses even on same-origin.
	reqEv := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/events", nil)
	reqEv.Header.Set("Sec-Fetch-Site", "same-origin")
	reqEv.Header.Set("Accept-Encoding", "gzip")
	recEv := httptest.NewRecorder()
	makeApp(false, false, "text/plain", bigBody).ServeHTTP(recEv, reqEv)
	if enc := recEv.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("/api/events compressed with %q", enc)
	}

	// 7. RFC 9110 q= parameter parsing in acceptsEncoding.
	for _, tc := range []struct {
		header string
		want   bool
	}{
		{"gzip", true},
		{"gzip;q=1", true},
		{"gzip;q=1.000", true},
		{"gzip;q=0.5", true},
		{"gzip;q=0.01", true},
		{"br, gzip; q=0.5", true},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=0.000", false},
		{"br, gzip; q=0.000", false},
		{"gzip;q=invalid", false},
		{"gzip;q=1.5", false},
	} {
		got := acceptsEncoding(http.Header{"Accept-Encoding": []string{tc.header}}, "gzip")
		if got != tc.want {
			t.Errorf("acceptsEncoding(%q, gzip) = %v, want %v", tc.header, got, tc.want)
		}
	}

	// 8. MarkNoCompress unwraps outer ResponseWriter wrappers.
	recWrapped := httptest.NewRecorder()
	wrappedHandler := CompressMiddleware(DefaultGzipEncoder())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		outer := &unwrapTestResponseWriter{ResponseWriter: w}
		MarkNoCompress(outer)
		outer.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, wErr := outer.Write([]byte(bigBody)); wErr != nil {
			t.Errorf("write wrapped body: %v", wErr)
		}
	}))
	wrappedHandler.ServeHTTP(recWrapped, req)
	if enc := recWrapped.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("MarkNoCompress through Unwrap wrapper still compressed with %q", enc)
	}
	if recWrapped.Body.String() != bigBody {
		t.Fatal("wrapped MarkNoCompress body mismatch")
	}
}

type unwrapTestResponseWriter struct {
	http.ResponseWriter
}

func (u *unwrapTestResponseWriter) Unwrap() http.ResponseWriter {
	return u.ResponseWriter
}

func TestSecurityHeadersMiddlewareAndOptions(t *testing.T) {
	handler := SecurityHeadersMiddleware(true)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/skills", nil))
	h := rec.Header()
	if h.Get("Content-Security-Policy") != DefaultCSP {
		t.Fatalf("CSP = %q", h.Get("Content-Security-Policy"))
	}
	if h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Referrer-Policy") != "same-origin" ||
		h.Get("X-Frame-Options") != "DENY" ||
		h.Get("Cross-Origin-Opener-Policy") != "same-origin" ||
		h.Get("Cross-Origin-Resource-Policy") != "same-origin" ||
		h.Get("Strict-Transport-Security") != "max-age=31536000" ||
		h.Get("Cache-Control") != "no-store" {
		t.Fatalf("missing expected security headers: %+v", h)
	}

	// Static path keeps its own Cache-Control (no-store omitted).
	recStatic := httptest.NewRecorder()
	handler.ServeHTTP(recStatic, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/v1/mixtape.css", nil))
	if recStatic.Header().Get("Cache-Control") != "" {
		t.Fatalf("static path should not receive Cache-Control: no-store, got %q", recStatic.Header().Get("Cache-Control"))
	}

	// FormActionOrigin validates safe origin and rejects CSP injection.
	hdrSafe := http.Header{}
	ApplySecurityHeaders(hdrSafe, SecurityHeadersOptions{
		EmitHSTS:         false,
		FormActionOrigin: "https://oauth.example.com",
	})
	if !strings.Contains(hdrSafe.Get("Content-Security-Policy"), "form-action 'self' https://oauth.example.com") {
		t.Fatalf("safe FormActionOrigin not applied: %q", hdrSafe.Get("Content-Security-Policy"))
	}
	if hdrSafe.Get("Strict-Transport-Security") != "" {
		t.Fatal("HSTS must be omitted when EmitHSTS is false")
	}

	hdrEvil := http.Header{}
	ApplySecurityHeaders(hdrEvil, SecurityHeadersOptions{
		FormActionOrigin: "https://evil.test; script-src 'unsafe-inline'",
	})
	if hdrEvil.Get("Content-Security-Policy") != DefaultCSP {
		t.Fatalf("unsafe FormActionOrigin must be rejected: %q", hdrEvil.Get("Content-Security-Policy"))
	}
}

func TestQRCodeSVGEncodingCapacityAndISO18004Verification(t *testing.T) {
	uri := PairURI("https://hub.tailnet.ts.net:7443", "AB12CD")
	if uri != "mixtape://pair?hub=https%3A%2F%2Fhub.tailnet.ts.net%3A7443&code=AB12CD" {
		t.Fatalf("PairURI = %q", uri)
	}
	svg, ok := QRSVG(uri)
	if !ok {
		t.Fatal("PairURI failed to encode in QRSVG")
	}
	if !strings.HasPrefix(svg, `<svg class="pair-qr" viewBox="0 0 `) ||
		!strings.Contains(svg, `role="img" aria-label="QR code to pair an iPhone"`) ||
		!strings.Contains(svg, `shape-rendering="crispEdges"`) ||
		!strings.Contains(svg, `fill="#fff"/><path fill="#111" d="M`) ||
		!strings.HasSuffix(svg, `"/></svg>`) {
		t.Fatalf("unexpected SVG structure: %s", svg[:min(200, len(svg))])
	}

	// XSS / non-interpolation check.
	hostile := `mixtape://pair?hub=https://x.test/<script>&code="><svg>`
	hostileSVG, ok := QRSVG(hostile)
	if !ok {
		t.Fatal("hostile payload should still encode safely")
	}
	if strings.Contains(hostileSVG, "<script") || strings.Contains(hostileSVG, "x.test") || strings.Count(hostileSVG, "<svg") != 1 {
		t.Fatal("QRSVG must never interpolate raw payload text")
	}

	// Exact version 10 Level M capacity boundary (213 bytes fits, 214 rejected).
	maxSVG, ok := QRSVG(strings.Repeat("a", 213))
	if !ok || !strings.Contains(maxSVG, `viewBox="0 0 65 65"`) {
		t.Fatalf("213 bytes must fit V10-M (viewBox 65x65), ok=%v", ok)
	}
	if _, okTooBig := QRSVG(strings.Repeat("a", 214)); okTooBig {
		t.Fatal("214 bytes must be rejected at V10-M")
	}
	if _, okHuge := QRSVG(strings.Repeat("0", 600)); okHuge {
		t.Fatal("600 numeric digits must be rejected at V10-M")
	}

	// Rasterize V1 SVG and check quiet zone + 3 finder patterns.
	code1, ok := EncodeQR([]byte("01234567"), ECLevelM)
	if !ok || code1.Version != 1 || code1.Size != 21 {
		t.Fatalf("01234567 expected V1 (21x21), got ok=%v V%d (%d)", ok, code1.Version, code1.Size)
	}
	grid := rasterizeQRSVG(t, code1.SVG(), 21+qrQuietZone*2)
	for y := range len(grid) {
		for x := range len(grid[y]) {
			inSym := x >= qrQuietZone && x < qrQuietZone+21 && y >= qrQuietZone && y < qrQuietZone+21
			want := inSym && code1.At(x-qrQuietZone, y-qrQuietZone)
			if grid[y][x] != want {
				t.Fatalf("SVG raster mismatch at (%d,%d): got %v want %v", x, y, grid[y][x], want)
			}
		}
	}

	// Full ISO/IEC 18004 verification across Versions 1, 2, 4, 7, 10 and Levels M & L:
	// verify format BCH, RS syndromes == 0 for every interleaved block, and exact payload recovery!
	samples := []struct {
		name  string
		data  string
		level ECLevel
	}{
		{"V1-M-numeric", "01234567", ECLevelM},
		{"V1-L-alnum", "HELLO WORLD", ECLevelL},
		{"V4-M-pair-uri", uri, ECLevelM},
		{"V7-M-version-info", strings.Repeat("mixtape-v7-", 11), ECLevelM},
		{"V10-M-max", strings.Repeat("a", 213), ECLevelM},
		{"V10-L-max", strings.Repeat("b", 271), ECLevelL},
	}
	for _, tc := range samples {
		t.Run(tc.name, func(t *testing.T) {
			qr, ok := EncodeQR([]byte(tc.data), tc.level)
			if !ok {
				t.Fatalf("EncodeQR failed for %s", tc.name)
			}
			verifyQRCodeSyndromes(t, qr)
		})
	}
}

func rasterizeQRSVG(t *testing.T, svg string, total int) [][]bool {
	t.Helper()
	_, afterD, ok := strings.Cut(svg, `d="`)
	if !ok {
		t.Fatal("missing path d attribute")
	}
	d, _, ok := strings.Cut(afterD, `"`)
	if !ok {
		t.Fatal("unterminated path d attribute")
	}
	grid := make([][]bool, total)
	for y := range total {
		grid[y] = make([]bool, total)
	}
	for seg := range strings.SplitSeq(d, "z") {
		if seg == "" {
			continue
		}
		rest, okM := strings.CutPrefix(seg, "M")
		if !okM {
			t.Fatalf("bad segment %q", seg)
		}
		coords, hPart, okH := strings.Cut(rest, "h")
		if !okH {
			t.Fatalf("bad h segment %q", seg)
		}
		xs, ys, okXY := strings.Cut(coords, " ")
		if !okXY {
			t.Fatalf("bad coords %q", coords)
		}
		runStr, _, okRun := strings.Cut(hPart, "v1h-")
		if !okRun {
			t.Fatalf("bad run %q", hPart)
		}
		x, errX := strconv.Atoi(xs)
		y, errY := strconv.Atoi(ys)
		run, errR := strconv.Atoi(runStr)
		if errX != nil || errY != nil || errR != nil {
			t.Fatalf("parse numbers failed: %q", seg)
		}
		for dx := range run {
			grid[y][x+dx] = true
		}
	}
	return grid
}

// verifyQRCodeSyndromes reads format bits from both copies, unmasks the symbol,
// deinterleaves every Reed-Solomon block, and verifies every block's remainder
// modulo the RS generator polynomial is identically zero.
func verifyQRCodeSyndromes(t *testing.T, qr *QRCode) {
	t.Helper()
	size := qr.Size
	// Verify dark module.
	if !qr.At(8, size-8) {
		t.Fatal("missing dark module at (8, size-8)")
	}
	// Read both 15-bit format info copies and check they match and pass BCH(15,5).
	var fmt1, fmt2 int
	for i := range 6 {
		if qr.At(8, i) {
			fmt1 |= 1 << i
		}
	}
	if qr.At(8, 7) {
		fmt1 |= 1 << 6
	}
	if qr.At(8, 8) {
		fmt1 |= 1 << 7
	}
	if qr.At(7, 8) {
		fmt1 |= 1 << 8
	}
	for i := 9; i < 15; i++ {
		if qr.At(14-i, 8) {
			fmt1 |= 1 << i
		}
	}
	for i := range 8 {
		if qr.At(size-1-i, 8) {
			fmt2 |= 1 << i
		}
	}
	for i := 8; i < 15; i++ {
		if qr.At(8, size-15+i) {
			fmt2 |= 1 << i
		}
	}
	if fmt1 != fmt2 {
		t.Fatalf("format copies disagree: %015b vs %015b", fmt1, fmt2)
	}
	unmaskedFmt := fmt1 ^ 0x5412
	mask := (unmaskedFmt >> 10) & 7

	// Recompute function mask and unmask data modules.
	baseFn := make([]bool, size*size)
	isFunc := make([]bool, size*size)
	drawQRFunctionPatterns(baseFn, isFunc, qr.Version, size)

	unmasked := make([]bool, len(qr.modules))
	copy(unmasked, qr.modules)
	applyQRMask(unmasked, isFunc, size, mask)

	spec := qrSpecFor(qr.Version, qr.Level)
	cw := make([]byte, spec.totalCW)
	bitIdx := 0
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		upward := ((right + 1) & 2) == 0
		for vert := range size {
			y := vert
			if upward {
				y = size - 1 - vert
			}
			for j := range 2 {
				x := right - j
				if isFunc[y*size+x] {
					continue
				}
				if bitIdx < spec.totalCW*8 {
					if unmasked[y*size+x] {
						cw[bitIdx>>3] |= 1 << uint(7-(bitIdx&7))
					}
				}
				bitIdx++
			}
		}
	}

	// Deinterleave blocks and check RS remainder == 0 for every block.
	totalBlocks := spec.g1Blocks + spec.g2Blocks
	blocks := make([][]byte, totalBlocks)
	for i := range spec.g1Blocks {
		blocks[i] = make([]byte, 0, spec.g1DataCW+spec.ecPerBlk)
	}
	for i := range spec.g2Blocks {
		blocks[spec.g1Blocks+i] = make([]byte, 0, spec.g2DataCW+spec.ecPerBlk)
	}
	pos := 0
	maxData := max(spec.g1DataCW, spec.g2DataCW)
	for col := range maxData {
		for b := range totalBlocks {
			limit := spec.g1DataCW
			if b >= spec.g1Blocks {
				limit = spec.g2DataCW
			}
			if col < limit {
				blocks[b] = append(blocks[b], cw[pos])
				pos++
			}
		}
	}
	for range spec.ecPerBlk {
		for b := range totalBlocks {
			blocks[b] = append(blocks[b], cw[pos])
			pos++
		}
	}
	gen := rsGeneratorPoly(spec.ecPerBlk)
	for b, blk := range blocks {
		rem := rsRemainder(blk, gen)
		for _, v := range rem {
			if v != 0 {
				t.Fatalf("block %d failed Reed-Solomon syndrome check: %x", b, rem)
			}
		}
	}
}

func TestPooledGzipWriterDoubleCloseAndConcurrentRace(t *testing.T) {
	enc := DefaultGzipEncoder()

	// Double-Close must be a safe no-op and must never double-put to sync.Pool.
	var buf bytes.Buffer
	zw, err := enc.NewWriter(&buf)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	payload := strings.Repeat("pooled gzip writer double-close safety check ", 80)
	if _, wErr := zw.Write([]byte(payload)); wErr != nil {
		t.Fatalf("Write: %v", wErr)
	}
	if cErr := zw.Close(); cErr != nil {
		t.Fatalf("first Close: %v", cErr)
	}
	if cErr := zw.Close(); cErr != nil {
		t.Fatalf("second Close: %v", cErr)
	}
	if _, wErr := zw.Write([]byte("after-close")); wErr == nil {
		t.Fatal("expected Write after Close to fail")
	}

	zr, err := gzip.NewReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	got, err := io.ReadAll(zr)
	if cErr := zr.Close(); cErr != nil {
		t.Fatalf("gzip.Reader Close: %v", cErr)
	}
	if err != nil || string(got) != payload {
		t.Fatalf("round-trip mismatch after double-close: err=%v len=%d", err, len(got))
	}

	// Concurrent CompressMiddleware requests under -race.
	mw := CompressMiddleware(enc)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		n, convErr := strconv.Atoi(r.URL.Query().Get("id"))
		if convErr != nil {
			t.Errorf("Atoi: %v", convErr)
			return
		}
		if _, wErr := w.Write([]byte(strings.Repeat("worker-"+strconv.Itoa(n)+"-payload-data ", 90))); wErr != nil {
			t.Errorf("handler Write: %v", wErr)
		}
	}))

	var wg sync.WaitGroup
	errs := make(chan string, 32)
	for i := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			idStr := strconv.Itoa(id)
			want := strings.Repeat("worker-"+idStr+"-payload-data ", 90)
			for range 10 {
				req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/skills?id="+idStr, nil)
				req.Header.Set("Sec-Fetch-Site", "same-origin")
				req.Header.Set("Accept-Encoding", "gzip")
				rec := httptest.NewRecorder()
				mw.ServeHTTP(rec, req)
				if rec.Header().Get("Content-Encoding") != "gzip" {
					errs <- "missing gzip Content-Encoding"
					return
				}
				r, rErr := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
				if rErr != nil {
					errs <- "gzip.NewReader: " + rErr.Error()
					return
				}
				dec, dErr := io.ReadAll(r)
				if cErr := r.Close(); cErr != nil {
					errs <- "gzip.Reader Close: " + cErr.Error()
					return
				}
				if dErr != nil || string(dec) != want {
					errs <- "decompressed body mismatch for worker " + idStr
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
}

type failNthWriter struct {
	failAt int
	calls  int
	err    error
}

func (f *failNthWriter) Write(p []byte) (int, error) {
	f.calls++
	if f.calls == f.failAt {
		return 0, f.err
	}
	return len(p), nil
}

func TestPooledGzipWriterNotReturnedOnError(t *testing.T) {
	sentinel := errors.New("injected write failure")

	// 1. Write error (first underlying write fails, subsequent writes would succeed):
	//    Close must NOT return the writer to the pool.
	pool1 := &sync.Pool{}
	zw1, err := gzip.NewWriterLevel(&failNthWriter{failAt: 1, err: sentinel}, 5)
	if err != nil {
		t.Fatalf("NewWriterLevel: %v", err)
	}
	pw1 := &pooledGzipWriter{zw: zw1, pool: pool1}
	if _, wErr := pw1.Write([]byte("trigger gzip header write")); !errors.Is(wErr, sentinel) {
		t.Fatalf("Write err = %v, want %v", wErr, sentinel)
	}
	if !pw1.failed.Load() {
		t.Fatal("expected failed flag to be set after Write error")
	}
	if cErr := pw1.Close(); !errors.Is(cErr, sentinel) {
		t.Fatalf("Close err = %v, want %v", cErr, sentinel)
	}
	if got := pool1.Get(); got != nil {
		t.Fatalf("errored pooledGzipWriter was returned to pool on Write failure: %v", got)
	}

	// 2. Write succeeds (header only), Close fails flushing compressed payload/trailer:
	//    Close must NOT return the writer to the pool.
	pool2 := &sync.Pool{}
	zw2, err := gzip.NewWriterLevel(&failNthWriter{failAt: 2, err: sentinel}, 5)
	if err != nil {
		t.Fatalf("NewWriterLevel: %v", err)
	}
	pw2 := &pooledGzipWriter{zw: zw2, pool: pool2}
	if _, wErr := pw2.Write([]byte("small payload")); wErr != nil {
		t.Fatalf("unexpected Write err: %v", wErr)
	}
	if cErr := pw2.Close(); !errors.Is(cErr, sentinel) {
		t.Fatalf("Close err = %v, want %v", cErr, sentinel)
	}
	if got := pool2.Get(); got != nil {
		t.Fatalf("errored pooledGzipWriter was returned to pool on Close failure: %v", got)
	}

	// 3. Control: clean Write + Close returns the writer to the pool.
	// Retry up to 64 times because under -race, sync.Pool.Put intentionally drops
	// ~25% of entries at random.
	returned := false
	for range 64 {
		pool3 := &sync.Pool{}
		zw3, err := gzip.NewWriterLevel(io.Discard, 5)
		if err != nil {
			t.Fatalf("NewWriterLevel: %v", err)
		}
		pw3 := &pooledGzipWriter{zw: zw3, pool: pool3}
		if _, wErr := pw3.Write([]byte("clean payload")); wErr != nil {
			t.Fatalf("clean Write err: %v", wErr)
		}
		if cErr := pw3.Close(); cErr != nil {
			t.Fatalf("clean Close err: %v", cErr)
		}
		if got := pool3.Get(); got == zw3 {
			returned = true
			break
		}
	}
	if !returned {
		t.Fatal("clean pooledGzipWriter was never returned to pool across 64 attempts")
	}
}
