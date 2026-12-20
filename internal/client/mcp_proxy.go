package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
)

const (
	// MCPProxyMaxLineBytes is the maximum newline-delimited JSON-RPC stdin frame (4 MiB).
	MCPProxyMaxLineBytes = 4 * 1024 * 1024
	// MCPProxyMaxResponseBytes is the maximum HTTP response body accepted from the gateway (16 MiB).
	MCPProxyMaxResponseBytes = 16 * 1024 * 1024
	mcpMaxErrorDetailBytes   = 1024
)

// ValidateMCPServerName validates a gateway server name strictly as a lowercase slug.
func ValidateMCPServerName(server string) (kernel.Slug, error) {
	slug, err := kernel.NewSlug(server)
	if err != nil {
		return "", errors.New("server must be a lowercase slug (such as `mixtape`, `all`, or a server from mcp.toml)")
	}
	return slug, nil
}

// RunMCPStdioCLI handles `mxtp mcp-stdio [--server <name>]`.
func RunMCPStdioCLI(ctx context.Context, paths Paths, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	server := harness.BuiltinServer
	switch len(args) {
	case 0:
	case 1:
		val, ok := strings.CutPrefix(args[0], "--server=")
		if !ok {
			return errors.New("usage: mxtp mcp-stdio [--server <name>]")
		}
		server = val
	case 2:
		if args[0] != "--server" {
			return errors.New("usage: mxtp mcp-stdio [--server <name>]")
		}
		server = args[1]
	default:
		return errors.New("usage: mxtp mcp-stdio [--server <name>]")
	}
	return RunMCPProxy(ctx, paths, server, stdin, stdout, stderr)
}

// RunMCPProxy runs the stdio-to-Streamable-HTTP MCP bridge against `<hub>/gateway/<server>`.
func RunMCPProxy(ctx context.Context, paths Paths, server string, stdin io.Reader, stdout, stderr io.Writer) error {
	slug, err := ValidateMCPServerName(server)
	if err != nil {
		return err
	}
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return errors.New("this machine isn't paired with a Mixtape hub yet; run `mxtp pair` first")
	}
	tok, err := ReadGatewayToken(paths.Home)
	if err != nil {
		return err
	}
	url := GatewayBase(cfg.Hub) + slug.String()
	httpClient := NewNoRedirectHTTPClient(gatewayBridgeTimeout)
	return RunMCPProxyLoop(ctx, httpClient, url, tok, stdin, stdout, stderr, MCPProxyMaxLineBytes)
}

// RunMCPProxyLoop bridges newline-delimited JSON-RPC lines from input to the
// Streamable HTTP MCP endpoint at targetURL using bearer token auth.
func RunMCPProxyLoop(
	ctx context.Context,
	httpClient *http.Client,
	targetURL string,
	token SecretString,
	input io.Reader,
	output io.Writer,
	errOut io.Writer,
	maxLineBytes int,
) error {
	if maxLineBytes <= 0 {
		maxLineBytes = MCPProxyMaxLineBytes
	}
	if httpClient == nil {
		httpClient = NewNoRedirectHTTPClient(gatewayBridgeTimeout)
	}
	// Enforce no-redirect on a shallow copy so bearer tokens never follow redirects.
	safeClient := *httpClient
	safeClient.CheckRedirect = NoRedirectCheck

	br := bufio.NewReaderSize(input, 64*1024)
	var sessionID string

	for {
		if ctx.Err() != nil {
			return nil //nolint:nilerr // clean EOF exit on context cancel
		}
		line, tooLong, eof, rErr := readBoundedLine(br, maxLineBytes)
		if rErr != nil {
			return fmt.Errorf("stdin read failed: %w", rErr)
		}
		if eof {
			return nil
		}
		if tooLong {
			writeFmt(errOut, "mxtp mcp-stdio: rejected stdin message exceeding %d bytes\n", maxLineBytes)
			if wErr := writeJSONRPCError(output, nil, -32600, "JSON-RPC message exceeds the maximum allowed line size."); wErr != nil {
				return wErr
			}
			continue
		}
		if !utf8.Valid(line) {
			writeLine(errOut, "mxtp mcp-stdio: invalid UTF-8 on stdin")
			if wErr := writeJSONRPCError(output, nil, -32700, "Invalid UTF-8 on stdin."); wErr != nil {
				return wErr
			}
			continue
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var parsed map[string]any
		if jErr := json.Unmarshal([]byte(trimmed), &parsed); jErr != nil {
			writeLine(errOut, "mxtp mcp-stdio: invalid JSON on stdin")
			if wErr := writeJSONRPCError(output, nil, -32700, "Invalid JSON on stdin."); wErr != nil {
				return wErr
			}
			continue
		}
		reqID, hasID := parsed["id"]

		nextSession, fErr := forwardMCPMessage(ctx, &safeClient, targetURL, token, sessionID, trimmed, reqID, hasID, output, errOut)
		if nextSession != "" {
			sessionID = nextSession
		}
		if fErr != nil {
			return fErr
		}
	}
}

func forwardMCPMessage(
	ctx context.Context,
	httpClient *http.Client,
	targetURL string,
	token SecretString,
	sessionID string,
	payload string,
	reqID any,
	hasID bool,
	output io.Writer,
	errOut io.Writer,
) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader(payload))
	if err != nil {
		return sessionID, err
	}
	setCommonHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		clean := UnreachableFromError(err).Said
		writeFmt(errOut, "mxtp mcp-stdio: gateway unreachable: %s\n", clean)
		if hasID {
			if wErr := writeJSONRPCError(output, reqID, -32603, "Gateway unreachable: "+clean); wErr != nil {
				return sessionID, wErr
			}
		}
		return sessionID, nil
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		sessionID = sid
	}
	isSSE := strings.HasPrefix(strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type"))), "text/event-stream")

	bodyBytes, rErr := io.ReadAll(io.LimitReader(resp.Body, MCPProxyMaxResponseBytes+1))
	if rErr != nil {
		writeFmt(errOut, "mxtp mcp-stdio: failed reading gateway response: %v\n", rErr)
		if hasID {
			if wErr := writeJSONRPCError(output, reqID, -32603, "Failed reading gateway response."); wErr != nil {
				return sessionID, wErr
			}
		}
		return sessionID, nil
	}
	if len(bodyBytes) > MCPProxyMaxResponseBytes {
		writeFmt(errOut, "mxtp mcp-stdio: gateway response exceeded %d bytes\n", MCPProxyMaxResponseBytes)
		if hasID {
			if wErr := writeJSONRPCError(output, reqID, -32603, "Gateway response exceeded the size limit."); wErr != nil {
				return sessionID, wErr
			}
		}
		return sessionID, nil
	}

	body := string(bodyBytes)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(body)
		detail := fmt.Sprintf("Gateway returned HTTP %s", resp.Status)
		if msg != "" {
			detail = truncateUTF8(msg, mcpMaxErrorDetailBytes)
		}
		writeFmt(errOut, "mxtp mcp-stdio: HTTP %s\n", resp.Status)
		if hasID {
			if wErr := writeJSONRPCError(output, reqID, -32603, detail); wErr != nil {
				return sessionID, wErr
			}
		}
		return sessionID, nil
	}

	if resp.StatusCode == http.StatusAccepted || strings.TrimSpace(body) == "" {
		return sessionID, nil
	}

	for _, msg := range ExtractMCPMessages(body, isSSE) {
		if _, wErr := fmt.Fprintln(output, msg); wErr != nil {
			return sessionID, wErr
		}
	}
	return sessionID, nil
}

// ExtractMCPMessages extracts compact single-line JSON-RPC payloads from either
// a plain JSON response or an SSE event stream.
func ExtractMCPMessages(body string, isSSE bool) []string {
	if !isSSE {
		trimmed := strings.TrimSpace(body)
		if trimmed == "" {
			return nil
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(trimmed)); err == nil {
			return []string{compact.String()}
		}
		return []string{strings.NewReplacer("\r", " ", "\n", " ").Replace(trimmed)}
	}
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	var out []string
	for block := range strings.SplitSeq(normalized, "\n\n") {
		var dataLines []string
		for line := range strings.SplitSeq(block, "\n") {
			if rest, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimPrefix(rest, " "))
			}
		}
		if len(dataLines) == 0 {
			continue
		}
		joined := strings.TrimSpace(strings.Join(dataLines, "\n"))
		if joined == "" {
			continue
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(joined)); err == nil {
			out = append(out, compact.String())
		}
	}
	return out
}

func readBoundedLine(br *bufio.Reader, maxBytes int) (line []byte, tooLong, eof bool, err error) {
	var buf []byte
	exceeded := false
	for {
		frag, rErr := br.ReadSlice('\n')
		if errors.Is(rErr, bufio.ErrBufferFull) {
			if !exceeded {
				if len(buf)+len(frag) > maxBytes {
					exceeded = true
					buf = nil
				} else {
					buf = append(buf, frag...)
				}
			}
			continue
		}
		if len(frag) > 0 && !exceeded {
			if len(buf)+len(frag) > maxBytes {
				exceeded = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if rErr == nil {
			return buf, exceeded, false, nil
		}
		if errors.Is(rErr, io.EOF) {
			if exceeded {
				return nil, true, false, nil
			}
			if len(buf) == 0 {
				return nil, false, true, nil
			}
			return buf, false, false, nil
		}
		return nil, false, false, rErr
	}
}

func writeJSONRPCError(w io.Writer, id any, code int, message string) error {
	payload := struct {
		JSONRPC string `json:"jsonrpc"`
		ID      any    `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
	}
	payload.Error.Code = code
	payload.Error.Message = message
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(raw))
	return err
}

func truncateUTF8(msg string, maxBytes int) string {
	if len(msg) <= maxBytes {
		return msg
	}
	const ellipsis = "…"
	keep := max(maxBytes-len(ellipsis), 0)
	end := min(keep, len(msg))
	for end > 0 && !utf8.RuneStart(msg[end]) {
		end--
	}
	return msg[:end] + ellipsis
}
