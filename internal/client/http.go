package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/n0mahd/mixtape/internal/board"
	"github.com/n0mahd/mixtape/internal/cookies"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/dream"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
)

const (
	defaultAPITimeout    = 30 * time.Second
	longTransferTimeout  = 10 * time.Minute
	gatewayBridgeTimeout = 5 * time.Minute
	maxJSONResponseBytes = 16 * 1024 * 1024
	maxErrorBodyBytes    = 8 * 1024
)

// NoRedirectCheck prevents net/http from following HTTP redirects so bearer
// tokens and authenticated Hub calls are never forwarded to another origin.
func NoRedirectCheck(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// NewHardenedTransport returns an *http.Transport configured with bounded dial
// timeouts and TLS 1.3+ (which enables Go stdlib PQ X25519MLKEM768 key exchange
// by default).
func NewHardenedTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13,
		},
	}
}

// NewNoRedirectHTTPClient constructs a hardened, non-redirecting *http.Client
// with timeout.
func NewNoRedirectHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport:     NewHardenedTransport(),
		Timeout:       timeout,
		CheckRedirect: NoRedirectCheck,
	}
}

// NewCookieTransport constructs a cookies.HTTPHubTransport backed by Mixtape's
// strict non-redirecting HTTP client (REV-173 Nit #1).
func NewCookieTransport() *cookies.HTTPHubTransport {
	return &cookies.HTTPHubTransport{
		Client: NewNoRedirectHTTPClient(defaultAPITimeout),
	}
}

// NewBoardHubClient constructs a board.HubClient backed by Mixtape's strict
// non-redirecting HTTP client.
func NewBoardHubClient(hubURL string, token SecretString) *board.HubClient {
	return board.NewHubClient(
		hubURL,
		board.NewSecretToken(token.Expose()),
		NewNoRedirectHTTPClient(defaultAPITimeout),
	)
}

// HubHTTPClient wraps hardened non-redirecting HTTP clients for Hub API calls.
type HubHTTPClient struct {
	api  *http.Client
	long *http.Client
}

// NewHubHTTPClient returns a HubHTTPClient with strict non-redirecting transports.
func NewHubHTTPClient() *HubHTTPClient {
	return &HubHTTPClient{
		api:  NewNoRedirectHTTPClient(defaultAPITimeout),
		long: NewNoRedirectHTTPClient(longTransferTimeout),
	}
}

// NewHubHTTPClientWith returns a HubHTTPClient wrapping custom clients (tests).
// Any provided client gets NoRedirectCheck enforced on a shallow copy.
func NewHubHTTPClientWith(base *http.Client) *HubHTTPClient {
	cp := *base
	cp.CheckRedirect = NoRedirectCheck
	return &HubHTTPClient{api: &cp, long: &cp}
}

var defaultHubHTTP = NewHubHTTPClient()

func setCommonHeaders(req *http.Request, token SecretString) {
	req.Header.Set("User-Agent", UserAgent())
	req.Header.Set(catalog.ProtocolHeader, strconv.FormatUint(uint64(catalog.ProtocolVersion), 10))
	if !token.IsEmpty() {
		req.Header.Set("Authorization", "Bearer "+token.Expose())
	}
}

// Unreachable describes a network or HTTP failure reaching the hub in stable
// wording so standing problems do not churn logs.
type Unreachable struct {
	Cause  catalog.NetErrorKind
	Said   string
	Detail string
}

// ClassifyNetError maps a Go transport error to catalog.NetErrorKind.
func ClassifyNetError(err error) catalog.NetErrorKind {
	if err == nil {
		return catalog.NetErrOther
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return catalog.NetErrTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return catalog.NetErrTimeout
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return catalog.NetErrDNS
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return catalog.NetErrRefused
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "no such host"), strings.Contains(low, "dns"), strings.Contains(low, "lookup "):
		return catalog.NetErrDNS
	case strings.Contains(low, "tls"), strings.Contains(low, "x509"), strings.Contains(low, "certificate"), strings.Contains(low, "handshake"):
		return catalog.NetErrTLS
	case strings.Contains(low, "connection refused"):
		return catalog.NetErrRefused
	case strings.Contains(low, "timeout"), strings.Contains(low, "timed out"), strings.Contains(low, "deadline exceeded"):
		return catalog.NetErrTimeout
	default:
		return catalog.NetErrOther
	}
}

// UnreachableFromError constructs an Unreachable from a transport error.
func UnreachableFromError(err error) Unreachable {
	cause := ClassifyNetError(err)
	var said string
	switch cause {
	case catalog.NetErrDNS:
		said = "its name doesn't resolve (DNS)"
	case catalog.NetErrTLS:
		said = "the TLS connection failed"
	case catalog.NetErrRefused:
		said = "connection refused"
	case catalog.NetErrTimeout:
		said = "it didn't answer in time"
	case catalog.NetErrOther:
		said = "network error"
	default:
		said = "network error"
	}
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	return Unreachable{Cause: cause, Said: said, Detail: detail}
}

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("the hub sent more than %d bytes", limit)
	}
	return data, nil
}

func readErrorBody(r io.Reader) []byte {
	body, err := readBoundedBody(r, maxErrorBodyBytes)
	if err != nil {
		return nil
	}
	return body
}

func formatRefused(status string, body []byte) string {
	text := strings.TrimSpace(string(body))
	if text == "" {
		return fmt.Sprintf("the hub answered %s", status)
	}
	return fmt.Sprintf("the hub answered %s: %s", status, text)
}

// Pair redeems a one-time pairing code against POST /api/pair.
func (c *HubHTTPClient) Pair(ctx context.Context, hub string, reqBody catalog.PairRequest) (catalog.PairResponse, error) {
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return catalog.PairResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/pair", bytes.NewReader(payload))
	if err != nil {
		return catalog.PairResponse{}, err
	}
	setCommonHeaders(req, SecretString{})
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return catalog.PairResponse{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return catalog.PairResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return catalog.PairResponse{}, errors.New(formatRefused(resp.Status, body))
	}
	var out catalog.PairResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return catalog.PairResponse{}, fmt.Errorf("the hub's answer isn't valid: %w", err)
	}
	return out, nil
}

// ReleaseAnswer holds the response from GET /api/release.
type ReleaseAnswer struct {
	Release *crypto.SignedRelease
	Latest  *uint64
	Gateway string
}

// ErrUnpaired indicates the hub returned 401 Unauthorized for a machine token.
var ErrUnpaired = errors.New("unpaired")

// Release fetches the latest applicable signed release from GET /api/release.
func (c *HubHTTPClient) Release(ctx context.Context, hub string, token SecretString, applied *uint64) (ReleaseAnswer, *Unreachable, error) {
	appliedStr := "none"
	if applied != nil {
		appliedStr = strconv.FormatUint(*applied, 10)
	}
	url := fmt.Sprintf("%s/api/release?applied=%s", strings.TrimRight(hub, "/"), appliedStr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		u := Unreachable{Cause: catalog.NetErrOther, Said: err.Error()}
		return ReleaseAnswer{}, &u, err
	}
	setCommonHeaders(req, token)
	resp, err := c.api.Do(req)
	if err != nil {
		u := UnreachableFromError(err)
		return ReleaseAnswer{}, &u, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	var ans ReleaseAnswer
	if v := strings.TrimSpace(resp.Header.Get("X-Mixtape-Latest")); v != "" {
		if n, parseErr := strconv.ParseUint(v, 10, 64); parseErr == nil {
			ans.Latest = &n
		}
	}
	ans.Gateway = strings.TrimSpace(resp.Header.Get("X-Mixtape-Gateway"))

	if resp.StatusCode == http.StatusNoContent {
		return ans, nil, nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return ReleaseAnswer{}, nil, ErrUnpaired
	}
	body, readErr := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if readErr != nil {
		u := Unreachable{Cause: catalog.NetErrOther, Said: readErr.Error()}
		return ReleaseAnswer{}, &u, readErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := formatRefused(resp.Status, body)
		u := Unreachable{Cause: catalog.NetErrOther, Said: msg}
		return ReleaseAnswer{}, &u, errors.New(msg)
	}
	var signed crypto.SignedRelease
	if err := json.Unmarshal(body, &signed); err != nil {
		msg := fmt.Sprintf("the hub's update isn't valid: %v", err)
		u := Unreachable{Cause: catalog.NetErrOther, Said: msg}
		return ReleaseAnswer{}, &u, errors.New(msg)
	}
	ans.Release = &signed
	return ans, nil, nil
}

// Report posts a machine sync report to POST /api/report.
func (c *HubHTTPClient) Report(ctx context.Context, hub string, token SecretString, rep catalog.Report) error {
	payload, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/report", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	setCommonHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxErrorBodyBytes)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New(formatRefused(resp.Status, body))
	}
	return nil
}

// ErrGatewayRevoked indicates the owner revoked this machine's gateway token (HTTP 403).
var ErrGatewayRevoked = errors.New("gateway token revoked")

// GatewayToken requests a fresh machine gateway token from POST /api/gateway/token.
func (c *HubHTTPClient) GatewayToken(ctx context.Context, hub string, token SecretString) (SecretString, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/gateway/token", nil)
	if err != nil {
		return SecretString{}, err
	}
	setCommonHeaders(req, token)
	resp, err := c.api.Do(req)
	if err != nil {
		return SecretString{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxErrorBodyBytes)
	if err != nil {
		return SecretString{}, err
	}
	if resp.StatusCode == http.StatusForbidden {
		return SecretString{}, ErrGatewayRevoked
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return SecretString{}, errors.New(formatRefused(resp.Status, body))
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &issued); err != nil || strings.TrimSpace(issued.Token) == "" {
		return SecretString{}, errors.New("the hub's gateway token answer isn't valid")
	}
	return NewSecretString(issued.Token), nil
}

// HubTrees fetches signed tree packs and artifact mirror blobs from the paired hub.
type HubTrees struct {
	Hub   string
	Token SecretString
	HTTP  *HubHTTPClient
}

func (h *HubTrees) httpClient() *HubHTTPClient {
	if h != nil && h.HTTP != nil {
		return h.HTTP
	}
	return defaultHubHTTP
}

// TreePack streams a git pack for source key and commit (optionally delta against have).
func (h *HubTrees) TreePack(ctx context.Context, key, commit, have string) (io.ReadCloser, error) {
	if key != "knowledge" && key != "public-skills" {
		return nil, fmt.Errorf("invalid source key %q", key)
	}
	if err := git.CheckOID(commit); err != nil {
		return nil, fmt.Errorf("invalid commit id %q", commit)
	}
	url := fmt.Sprintf("%s/api/source/%s/%s", strings.TrimRight(h.Hub, "/"), key, commit)
	if have != "" && git.CheckOID(have) == nil {
		url += "?have=" + have
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	setCommonHeaders(req, h.Token)
	resp, err := h.httpClient().long.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		body := readErrorBody(resp.Body)
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, errors.New(formatRefused(resp.Status, body))
	}
	if resp.ContentLength > int64(git.MaxPackBytes) {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, fmt.Errorf("the hub's tree pack exceeds the %d byte limit", git.MaxPackBytes)
	}
	return resp.Body, nil
}

// ArtifactIndex fetches GET /api/artifacts/index with optional ETag.
func (h *HubTrees) ArtifactIndex(ctx context.Context, etag string) (artifacts.ArtifactIndex, string, bool, error) {
	url := strings.TrimRight(h.Hub, "/") + "/api/artifacts/index"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return artifacts.ArtifactIndex{}, "", false, err
	}
	setCommonHeaders(req, h.Token)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := h.httpClient().long.Do(req)
	if err != nil {
		return artifacts.ArtifactIndex{}, "", false, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode == http.StatusNotModified {
		return artifacts.ArtifactIndex{}, etag, true, nil
	}
	body, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return artifacts.ArtifactIndex{}, "", false, err
	}
	if resp.StatusCode != http.StatusOK {
		return artifacts.ArtifactIndex{}, "", false, errors.New(formatRefused(resp.Status, body))
	}
	var idx artifacts.ArtifactIndex
	if err := json.Unmarshal(body, &idx); err != nil {
		return artifacts.ArtifactIndex{}, "", false, err
	}
	return idx, resp.Header.Get("ETag"), false, nil
}

// ArtifactManifest fetches GET /api/artifacts/{slug}/v/{version}.
func (h *HubTrees) ArtifactManifest(ctx context.Context, slug artifacts.SiteSlug, version artifacts.VersionNo) (artifacts.VersionManifest, error) {
	url := fmt.Sprintf("%s/api/artifacts/%s/v/%d", strings.TrimRight(h.Hub, "/"), slug.String(), version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return artifacts.VersionManifest{}, err
	}
	setCommonHeaders(req, h.Token)
	resp, err := h.httpClient().long.Do(req)
	if err != nil {
		return artifacts.VersionManifest{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return artifacts.VersionManifest{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return artifacts.VersionManifest{}, errors.New(formatRefused(resp.Status, body))
	}
	var m artifacts.VersionManifest
	if err := json.Unmarshal(body, &m); err != nil {
		return artifacts.VersionManifest{}, err
	}
	return m, nil
}

// ArtifactBlob fetches GET /api/artifacts/blob/{hex} capped at limit bytes.
func (h *HubTrees) ArtifactBlob(ctx context.Context, id artifacts.BlobID, limit uint64) ([]byte, error) {
	url := fmt.Sprintf("%s/api/artifacts/blob/%s", strings.TrimRight(h.Hub, "/"), id.Hex())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	setCommonHeaders(req, h.Token)
	resp, err := h.httpClient().long.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body := readErrorBody(resp.Body)
		return nil, errors.New(formatRefused(resp.Status, body))
	}
	const capLimit = uint64(maxJSONResponseBytes * 4)
	if limit > capLimit {
		limit = capLimit
	}
	maxRead := int64(limit) //nolint:gosec // bounded <= 64 MiB
	return readBoundedBody(resp.Body, maxRead)
}

// ClientBuild streams /install/mxtp-<target> into out, stopping past limit bytes.
func (c *HubHTTPClient) ClientBuild(ctx context.Context, hub, target string, out io.Writer, limit int64) error {
	valid := false
	for _, t := range crypto.ClientTargets {
		if t == target {
			valid = true
			break
		}
	}
	if !valid {
		return fmt.Errorf("no mxtp build is made for %s", target)
	}
	url := fmt.Sprintf("%s/install/mxtp-%s", strings.TrimRight(hub, "/"), target)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	setCommonHeaders(req, SecretString{})
	resp, err := c.long.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode != http.StatusOK {
		body := readErrorBody(resp.Body)
		return errors.New(formatRefused(resp.Status, body))
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("the hub's mxtp build is larger than %d bytes", limit)
	}
	n, err := io.Copy(out, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("the hub's mxtp build is larger than %d bytes", limit)
	}
	return nil
}

// AdminCall makes one JSON request to the Hub's /api/admin/* API.
func (c *HubHTTPClient) AdminCall(ctx context.Context, hub string, token SecretString, method, path string, body any) (map[string]any, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(hub, "/")+path, r)
	if err != nil {
		return nil, err
	}
	setCommonHeaders(req, token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	data, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	jsonErr := json.Unmarshal(data, &obj)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		said := strings.TrimSpace(string(data))
		if jsonErr == nil && obj != nil {
			if errMsg, ok := obj["error"].(string); ok && errMsg != "" {
				said = errMsg
			}
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("the hub refused the token (%s). For the CLI token, create one in Settings → CLI tokens and run `mxtp login <hub-url>`; for this machine's, pair it again", said)
		}
		if said == "" {
			return nil, fmt.Errorf("the hub answered %s", resp.Status)
		}
		return nil, errors.New(said)
	}
	if jsonErr != nil {
		return nil, errors.New("the hub's answer isn't valid JSON")
	}
	return obj, nil
}

// BytesCall sends/receives raw bytes against a Hub API path (e.g. Artifacts blobs/zips).
func (c *HubHTTPClient) BytesCall(ctx context.Context, hub string, token SecretString, method, path, contentType string, body []byte, limit int64) ([]byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(hub, "/")+path, r)
	if err != nil {
		return nil, err
	}
	setCommonHeaders(req, token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.long.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errData := readErrorBody(resp.Body)
		var obj map[string]any
		if json.Unmarshal(errData, &obj) == nil {
			if msg, ok := obj["error"].(string); ok && msg != "" {
				return nil, errors.New(msg)
			}
		}
		text := strings.TrimSpace(string(errData))
		if text == "" {
			return nil, fmt.Errorf("the hub answered %s", resp.Status)
		}
		return nil, errors.New(text)
	}
	return readBoundedBody(resp.Body, limit)
}

// AdminMachines fetches GET /api/admin/machines.
func (c *HubHTTPClient) AdminMachines(ctx context.Context, hub string, token SecretString) (catalog.MachinesListResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hub, "/")+"/api/admin/machines", nil)
	if err != nil {
		return catalog.MachinesListResponse{}, err
	}
	setCommonHeaders(req, token)
	resp, err := c.api.Do(req)
	if err != nil {
		return catalog.MachinesListResponse{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return catalog.MachinesListResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return catalog.MachinesListResponse{}, errors.New(formatRefused(resp.Status, body))
	}
	var out catalog.MachinesListResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return catalog.MachinesListResponse{}, fmt.Errorf("the hub's answer isn't valid: %w", err)
	}
	return out, nil
}

// AdminPairCode requests a one-time pairing code from POST /api/admin/pair-code.
func (c *HubHTTPClient) AdminPairCode(ctx context.Context, hub string, token SecretString) (catalog.PairCodeResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/admin/pair-code", nil)
	if err != nil {
		return catalog.PairCodeResponse{}, err
	}
	setCommonHeaders(req, token)
	resp, err := c.api.Do(req)
	if err != nil {
		return catalog.PairCodeResponse{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxErrorBodyBytes)
	if err != nil {
		return catalog.PairCodeResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return catalog.PairCodeResponse{}, errors.New(formatRefused(resp.Status, body))
	}
	var out catalog.PairCodeResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return catalog.PairCodeResponse{}, fmt.Errorf("the hub's answer isn't valid: %w", err)
	}
	return out, nil
}

// AdminAddMachine adds a tracked machine name via POST /api/admin/machines.
func (c *HubHTTPClient) AdminAddMachine(ctx context.Context, hub string, token SecretString, name string) (string, error) {
	payload, err := json.Marshal(catalog.AddMachineRequest{Name: name})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/admin/machines", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	setCommonHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxErrorBodyBytes)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", errors.New(formatRefused(resp.Status, body))
	}
	var added struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &added); err != nil || added.Name == "" {
		return name, nil
	}
	return added.Name, nil
}

// AdminRemoveMachine removes a machine or client id via DELETE /api/admin/machines/{target}.
func (c *HubHTTPClient) AdminRemoveMachine(ctx context.Context, hub string, token SecretString, target string) (catalog.RemoveMachineResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, strings.TrimRight(hub, "/")+"/api/admin/machines/"+target, nil)
	if err != nil {
		return catalog.RemoveMachineResponse{}, err
	}
	setCommonHeaders(req, token)
	resp, err := c.api.Do(req)
	if err != nil {
		return catalog.RemoveMachineResponse{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxErrorBodyBytes)
	if err != nil {
		return catalog.RemoveMachineResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return catalog.RemoveMachineResponse{}, errors.New(formatRefused(resp.Status, body))
	}
	var out catalog.RemoveMachineResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return catalog.RemoveMachineResponse{}, fmt.Errorf("the hub's answer isn't valid: %w", err)
	}
	return out, nil
}

// ProposeResult indicates whether a proposal submission succeeded, was permanently
// refused by the hub, or encountered a transient transport/5xx failure.
type ProposeResult struct {
	Sent    bool
	Refused string
	Retry   string
}

// Propose submits a machine proposal to POST /api/proposals.
func (c *HubHTTPClient) Propose(ctx context.Context, hub string, token SecretString, p catalog.NewProposal) ProposeResult {
	payload, err := json.Marshal(p)
	if err != nil {
		return ProposeResult{Refused: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/proposals", bytes.NewReader(payload))
	if err != nil {
		return ProposeResult{Retry: err.Error()}
	}
	setCommonHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return ProposeResult{Retry: UnreachableFromError(err).Said}
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body := readErrorBody(resp.Body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return ProposeResult{Sent: true}
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return ProposeResult{Retry: formatRefused(resp.Status, body)}
	}
	return ProposeResult{Refused: formatRefused(resp.Status, body)}
}

// ProposalStatuses fetches GET /api/proposals for this machine.
func (c *HubHTTPClient) ProposalStatuses(ctx context.Context, hub string, token SecretString) ([]catalog.ProposalStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hub, "/")+"/api/proposals", nil)
	if err != nil {
		return nil, err
	}
	setCommonHeaders(req, token)
	resp, err := c.api.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errors.New(formatRefused(resp.Status, body))
	}
	var out []catalog.ProposalStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DreamStatus fetches GET /api/dream/status using the machine token.
func (c *HubHTTPClient) DreamStatus(ctx context.Context, hub string, token SecretString) (dream.Status, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hub, "/")+"/api/dream/status", nil)
	if err != nil {
		return dream.Status{}, err
	}
	setCommonHeaders(req, token)
	resp, err := c.api.Do(req)
	if err != nil {
		return dream.Status{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return dream.Status{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return dream.Status{}, errors.New(formatRefused(resp.Status, body))
	}
	var out dream.Status
	if err := json.Unmarshal(body, &out); err != nil {
		return dream.Status{}, err
	}
	return out, nil
}

// DreamReport submits a Dreaming run report to POST /api/dream/report.
func (c *HubHTTPClient) DreamReport(ctx context.Context, hub string, token SecretString, rep dream.RunReport) error {
	payload, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/dream/report", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	setCommonHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxErrorBodyBytes)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New(formatRefused(resp.Status, body))
	}
	return nil
}

// AgentSyncResult is the JSON response returned by POST /api/agents/sync.
type AgentSyncResult struct {
	OK            bool                  `json:"ok"`
	Slug          string                `json:"slug"`
	Committed     bool                  `json:"committed"`
	CommitSHA     string                `json:"commit_sha,omitempty"`
	Written       int                   `json:"written"`
	Skipped       int                   `json:"skipped"`
	Conflicted    int                   `json:"conflicted"`
	Removed       int                   `json:"removed"`
	SecretBlocked int                   `json:"secret_blocked"`
	LocalDrift    int                   `json:"local_drift"`
	Warnings      []string              `json:"warnings,omitempty"`
	Conflicts     []coreagents.Conflict `json:"conflicts,omitempty"`
}

// SyncAgentWorkspace pushes a read-only collected agent snapshot to POST /api/agents/sync
// authenticated with this machine's paired bearer token.
func (c *HubHTTPClient) SyncAgentWorkspace(ctx context.Context, hub string, token SecretString, slug string, snap coreagents.RemoteSnapshot) (AgentSyncResult, error) {
	payload, err := json.Marshal(struct {
		Slug     string                    `json:"slug"`
		Snapshot coreagents.RemoteSnapshot `json:"snapshot"`
	}{
		Slug:     slug,
		Snapshot: snap,
	})
	if err != nil {
		return AgentSyncResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/agents/sync", bytes.NewReader(payload))
	if err != nil {
		return AgentSyncResult{}, err
	}
	setCommonHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return AgentSyncResult{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return AgentSyncResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return AgentSyncResult{}, errors.New(formatRefused(resp.Status, body))
	}
	var out AgentSyncResult
	if uErr := json.Unmarshal(body, &out); uErr != nil {
		return AgentSyncResult{}, fmt.Errorf("the hub's agent sync answer isn't valid: %w", uErr)
	}
	return out, nil
}

// PendingAgentPushItem matches one queued push payload from GET /api/agents/pending-pushes.
type PendingAgentPushItem struct {
	PushID     string                  `json:"push_id"`
	Slug       string                  `json:"slug"`
	Provider   coreagents.ProviderKind `json:"provider"`
	Machine    string                  `json:"machine"`
	ExternalID string                  `json:"external_id,omitempty"`
	PlanHash   string                  `json:"plan_hash"`
	CreatedAt  int64                   `json:"created_at"`
	ExpiresAt  int64                   `json:"expires_at"`
	Files      []coreagents.RemoteFile `json:"files"`
}

// FetchPendingAgentPushes fetches pending two-way pushes scoped to this paired machine.
func (c *HubHTTPClient) FetchPendingAgentPushes(ctx context.Context, hub string, token SecretString) ([]PendingAgentPushItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hub, "/")+"/api/agents/pending-pushes", nil)
	if err != nil {
		return nil, err
	}
	setCommonHeaders(req, token)
	resp, err := c.api.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, 4<<20)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errors.New(formatRefused(resp.Status, body))
	}
	var env struct {
		Pushes []PendingAgentPushItem `json:"pushes"`
	}
	if uErr := json.Unmarshal(body, &env); uErr != nil {
		return nil, fmt.Errorf("the hub's pending-pushes answer isn't valid: %w", uErr)
	}
	return env.Pushes, nil
}

// AgentPushAckEntry reports one successfully applied file back to POST /api/agents/push-ack.
type AgentPushAckEntry struct {
	RelPath   string `json:"rel_path"`
	SHA256    string `json:"sha256,omitempty"`
	RemoteRev string `json:"remote_rev,omitempty"`
}

// AckAgentPush acknowledges a queued two-way push to POST /api/agents/push-ack.
func (c *HubHTTPClient) AckAgentPush(
	ctx context.Context,
	hub string,
	token SecretString,
	pushID string,
	ok bool,
	errMsg string,
	appliedFiles []AgentPushAckEntry,
) error {
	bodyMap := map[string]any{
		"push_id": pushID,
		"ok":      ok,
	}
	if strings.TrimSpace(errMsg) != "" {
		bodyMap["error"] = strings.TrimSpace(errMsg)
	}
	if len(appliedFiles) > 0 {
		bodyMap["applied_files"] = appliedFiles
	}
	payload, err := json.Marshal(bodyMap)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/agents/push-ack", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	setCommonHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxErrorBodyBytes)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New(formatRefused(resp.Status, body))
	}
	return nil
}

// RoutineSyncResult is the JSON response returned by POST /api/routines/sync.
type RoutineSyncResult struct {
	OK            bool                    `json:"ok"`
	SourceKey     string                  `json:"source_key"`
	Source        string                  `json:"source"`
	Machine       string                  `json:"machine"`
	Committed     bool                    `json:"committed"`
	CommitSHA     string                  `json:"commit_sha,omitempty"`
	Written       int                     `json:"written"`
	Skipped       int                     `json:"skipped"`
	Conflicted    int                     `json:"conflicted"`
	Removed       int                     `json:"removed"`
	SecretBlocked int                     `json:"secret_blocked"`
	LocalDrift    int                     `json:"local_drift"`
	Warnings      []string                `json:"warnings,omitempty"`
	Conflicts     []coreroutines.Conflict `json:"conflicts,omitempty"`
}

// SyncRoutines pushes a read-only collected routines snapshot to POST /api/routines/sync
// authenticated with this machine's paired bearer token.
func (c *HubHTTPClient) SyncRoutines(ctx context.Context, hub string, token SecretString, snap coreroutines.RemoteSnapshot) (RoutineSyncResult, error) {
	payload, err := json.Marshal(struct {
		Snapshot coreroutines.RemoteSnapshot `json:"snapshot"`
	}{
		Snapshot: snap,
	})
	if err != nil {
		return RoutineSyncResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/routines/sync", bytes.NewReader(payload))
	if err != nil {
		return RoutineSyncResult{}, err
	}
	setCommonHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return RoutineSyncResult{}, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	body, err := readBoundedBody(resp.Body, maxJSONResponseBytes)
	if err != nil {
		return RoutineSyncResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return RoutineSyncResult{}, errors.New(formatRefused(resp.Status, body))
	}
	var out RoutineSyncResult
	if uErr := json.Unmarshal(body, &out); uErr != nil {
		return RoutineSyncResult{}, fmt.Errorf("the hub's routines sync answer isn't valid: %w", uErr)
	}
	return out, nil
}
