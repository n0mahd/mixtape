//go:build unix

package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	defaultHubHTTPTimeout = 30 * time.Second
	maxHubResponseBytes   = 8 * 1024 * 1024
)

// SecretToken wraps a bearer token so it is always redacted in logs/fmt output
// and refuses accidental JSON/text serialization (value receivers on all formatters).
type SecretToken struct {
	raw *crypto.SecretBytes
}

// NewSecretToken wraps token in a redacted SecretToken.
func NewSecretToken(token string) SecretToken {
	return SecretToken{raw: crypto.NewSecretBytes([]byte(token))}
}

// Expose returns the raw token string for outbound Authorization headers only.
func (s SecretToken) Expose() string {
	if s.raw == nil {
		return ""
	}
	return string(s.raw.Bytes())
}

// IsEmpty reports whether the token is empty.
func (s SecretToken) IsEmpty() bool {
	return s.raw == nil || s.raw.Len() == 0
}

// Zero clears the underlying token bytes in memory.
func (s SecretToken) Zero() {
	if s.raw != nil {
		s.raw.Zero()
	}
}

// String implements fmt.Stringer and always redacts the token.
func (s SecretToken) String() string { return "<redacted>" }

// GoString implements fmt.GoStringer and always redacts the token.
func (s SecretToken) GoString() string { return "board.SecretToken(<redacted>)" }

// MarshalJSON always refuses to serialize secret tokens.
func (s SecretToken) MarshalJSON() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// MarshalText always refuses to serialize secret tokens.
func (s SecretToken) MarshalText() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// SyncTransport abstracts Hub HTTP calls used by SyncOnce so sync logic can be tested
// deterministically without live network dependencies.
type SyncTransport interface {
	PostReport(ctx context.Context, report coreboard.MachineReport) (coreboard.ReportResponse, error)
	PutPreview(ctx context.Context, filename string, data []byte) error
	PutContext(ctx context.Context, sha256Hex string, data []byte) error
	PostActionResult(ctx context.Context, actionID string, result coreboard.ActionResult) error
}

// AdminTransport abstracts Hub `/api/admin/board*` calls used by `mxtp board status|reply`.
type AdminTransport interface {
	GetAdminSnapshot(ctx context.Context) (coreboard.AdminSnapshot, error)
	EnqueueAdminAction(ctx context.Context, req coreboard.ActionEnqueueRequest) (coreboard.ActionEnqueueResponse, error)
}

// HubClient speaks Mixtape Hub's paired-machine `/api/board/*` and CLI `/api/admin/board*` APIs.
// It never follows HTTP redirects (protecting bearer tokens) and caps all response bodies.
type HubClient struct {
	hubURL string
	token  SecretToken
	http   *http.Client
}

// NewHubClient creates a HubClient targeting hubURL with bearer token.
func NewHubClient(hubURL string, token SecretToken, httpClient *http.Client) *HubClient {
	client := httpClient
	if client == nil {
		client = &http.Client{
			Timeout: defaultHubHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &HubClient{
		hubURL: strings.TrimRight(strings.TrimSpace(hubURL), "/"),
		token:  token,
		http:   client,
	}
}

// PostReport sends POST <hub>/api/board/report and decodes ReportResponse.
func (c *HubClient) PostReport(ctx context.Context, report coreboard.MachineReport) (coreboard.ReportResponse, error) {
	body, err := json.Marshal(report)
	if err != nil {
		return coreboard.ReportResponse{}, fmt.Errorf("encode board report: %w", err)
	}
	respBytes, err := c.do(ctx, http.MethodPost, "/api/board/report", "application/json", body)
	if err != nil {
		return coreboard.ReportResponse{}, err
	}
	var out coreboard.ReportResponse
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return coreboard.ReportResponse{}, errors.New("the hub's board report answer isn't valid")
	}
	return out, nil
}

// PutPreview sends PUT <hub>/api/board/previews/<filename> with application/octet-stream body.
func (c *HubClient) PutPreview(ctx context.Context, filename string, data []byte) error {
	if _, _, _, ok := ParsePreviewFilename(filename); !ok {
		return fmt.Errorf("invalid preview filename %q", filename)
	}
	_, err := c.do(ctx, http.MethodPut, "/api/board/previews/"+url.PathEscape(filename), "application/octet-stream", data)
	return err
}

// PutContext sends PUT <hub>/api/board/contexts/<sha256> with application/json body.
func (c *HubClient) PutContext(ctx context.Context, sha256Hex string, data []byte) error {
	if !coreboard.IsValidSHA256Hex(sha256Hex) {
		return fmt.Errorf("invalid context sha256 %q", sha256Hex)
	}
	_, err := c.do(ctx, http.MethodPut, "/api/board/contexts/"+url.PathEscape(strings.ToLower(sha256Hex)), "application/json", data)
	return err
}

// PostActionResult sends POST <hub>/api/board/actions/<actionID>/result.
func (c *HubClient) PostActionResult(ctx context.Context, actionID string, result coreboard.ActionResult) error {
	if !coreboard.IsValidT3ID(actionID) {
		return fmt.Errorf("invalid action id %q", actionID)
	}
	body, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode board action result: %w", err)
	}
	_, err = c.do(ctx, http.MethodPost, "/api/board/actions/"+url.PathEscape(actionID)+"/result", "application/json", body)
	return err
}

// GetAdminSnapshot sends GET <hub>/api/admin/board.
func (c *HubClient) GetAdminSnapshot(ctx context.Context) (coreboard.AdminSnapshot, error) {
	respBytes, err := c.do(ctx, http.MethodGet, "/api/admin/board", "", nil)
	if err != nil {
		return coreboard.AdminSnapshot{}, err
	}
	var snap coreboard.AdminSnapshot
	if err := json.Unmarshal(respBytes, &snap); err != nil {
		return coreboard.AdminSnapshot{}, fmt.Errorf("invalid board snapshot: %w", err)
	}
	return snap, nil
}

// EnqueueAdminAction sends POST <hub>/api/admin/board/action.
func (c *HubClient) EnqueueAdminAction(ctx context.Context, req coreboard.ActionEnqueueRequest) (coreboard.ActionEnqueueResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return coreboard.ActionEnqueueResponse{}, fmt.Errorf("encode board action request: %w", err)
	}
	respBytes, err := c.do(ctx, http.MethodPost, "/api/admin/board/action", "application/json", body)
	if err != nil {
		return coreboard.ActionEnqueueResponse{}, err
	}
	var out coreboard.ActionEnqueueResponse
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return coreboard.ActionEnqueueResponse{}, fmt.Errorf("invalid response: %w", err)
	}
	return out, nil
}

func (c *HubClient) do(ctx context.Context, method, path, contentType string, body []byte) ([]byte, error) {
	if c == nil || c.hubURL == "" {
		return nil, errors.New("hub URL is not configured")
	}
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.hubURL+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("build hub request: %w", err)
	}
	if !c.token.IsEmpty() {
		req.Header.Set("Authorization", "Bearer "+c.token.Expose())
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hub request failed: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHubResponseBytes+1))
	if readErr != nil {
		return nil, fmt.Errorf("read hub response: %w", readErr)
	}
	if len(data) > maxHubResponseBytes {
		return nil, errors.New("hub response exceeded size limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if msg == "" {
			return nil, fmt.Errorf("hub returned HTTP %d", resp.StatusCode)
		}
		if len(msg) > 256 {
			msg = msg[:256]
		}
		return nil, fmt.Errorf("hub returned HTTP %d: %s", resp.StatusCode, msg)
	}
	return data, nil
}
