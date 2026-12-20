//go:build unix

// Command mixtape-passkey-helper is the pure-Go (CGO_ENABLED=0) root-isolated Linux Polkit
// WebAuthn passkey helper invoked via pkexec /usr/local/libexec/mixtape-passkey-helper.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/n0mahd/mixtape/desktop-go/internal/passkeyhelper"
)

func main() {
	resp, ok := run()
	out, err := json.Marshal(resp)
	if err == nil {
		if _, werr := os.Stdout.Write(out); werr != nil {
			os.Exit(1)
		}
	}
	if !ok {
		os.Exit(1)
	}
}

func run() (passkeyhelper.HelperResponse, bool) {
	rawUID, ok := os.LookupEnv("PKEXEC_UID")
	if !ok {
		return errResp("mixtape-passkey-helper must be invoked via pkexec."), false
	}
	uid, err := passkeyhelper.ParsePkexecUID(rawUID)
	if err != nil {
		return errResp(err.Error()), false
	}

	input, err := io.ReadAll(io.LimitReader(os.Stdin, passkeyhelper.MaxRequestBytes+1))
	if err != nil {
		return errResp(fmt.Sprintf("couldn't read helper request: %v", err)), false
	}
	if len(input) > passkeyhelper.MaxRequestBytes {
		return errResp("Helper request exceeds 64 KiB limit."), false
	}

	var req passkeyhelper.HelperRequest
	if err := json.Unmarshal(input, &req); err != nil {
		return errResp("Malformed helper JSON request."), false
	}

	resp := passkeyhelper.ProcessRequestOwned(passkeyhelper.DefaultVaultRoot, uid, [2]uint32{0, 0}, req)
	return resp, true
}

func errResp(msg string) passkeyhelper.HelperResponse {
	return passkeyhelper.HelperResponse{
		Status:  "error",
		Error:   msg,
		Code:    "not_allowed",
		DOMName: "NotAllowedError",
	}
}
