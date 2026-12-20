//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/n0mahd/mixtape/desktop-go/internal/passkeyhelper"
)

func TestPasskeyHelperBinaryRejectsInvalidPkexecUID(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "mixtape-passkey-helper")

	ctx := context.Background()
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, ".") // #nosec G204 -- test binary build in temp dir
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build mixtape-passkey-helper failed: %v\n%s", err, out)
	}

	cases := []struct {
		name string
		set  bool
		val  string
	}{
		{name: "missing", set: false},
		{name: "root_zero", set: true, val: "0"},
		{name: "traversal", set: true, val: "../root"},
		{name: "alpha", set: true, val: "root"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(ctx, bin) // #nosec G204 -- test binary execution
			env := make([]string, 0, len(os.Environ()))
			for _, kv := range os.Environ() {
				if len(kv) >= 11 && kv[:11] == "PKEXEC_UID=" {
					continue
				}
				env = append(env, kv)
			}
			if tc.set {
				env = append(env, "PKEXEC_UID="+tc.val)
			}
			cmd.Env = env
			cmd.Stdin = bytes.NewReader(nil)
			out, err := cmd.Output()
			if err == nil {
				t.Fatalf("expected non-zero exit for PKEXEC_UID=%q, got stdout=%s", tc.val, out)
			}
			var resp passkeyhelper.HelperResponse
			if jerr := json.Unmarshal(out, &resp); jerr != nil {
				t.Fatalf("expected JSON error on stdout, got %q (%v)", out, jerr)
			}
			if resp.Status != "error" || resp.Code != "not_allowed" || resp.DOMName != "NotAllowedError" {
				t.Fatalf("unexpected error response: %+v", resp)
			}
		})
	}
}
