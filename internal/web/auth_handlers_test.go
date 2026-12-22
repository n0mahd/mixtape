package web

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/hubapi"
)

func TestBuildsWaitingCountDecodesRawURLManifest(t *testing.T) {
	srv, st, _, _ := newWhiteBoxTestServer(t)

	// Stage a binary for the first supported target in <stateDir>/dist/ so hubapi.ClientBuilds finds it.
	target := hubapi.ClientTargets[0]
	distDir := filepath.Join(st.Writer.StateDir, "dist")
	if err := os.MkdirAll(distDir, 0o750); err != nil {
		t.Fatalf("mkdir dist: %v", err)
	}
	binData := []byte("fake-mxtp-binary-payload-v1")
	binPath := filepath.Join(distDir, "mxtp-"+target)
	if err := os.WriteFile(binPath, binData, 0o600); err != nil {
		t.Fatalf("write dist binary: %v", err)
	}
	sum := sha256.Sum256(binData)
	buildSHA := hex.EncodeToString(sum[:])

	// Build a manifest encoded with RawURLEncoding (unpadded base64url) whose length is NOT a
	// multiple of 4 so base64.StdEncoding.DecodeString fails while hubapi.DecodeManifest succeeds.
	m := mcrypto.Manifest{
		Format:  mcrypto.ReleaseFormat,
		Number:  1,
		Created: 1_700_000_000,
		Hub:     st.HubName,
		ClientBuilds: map[string]mcrypto.ClientBuild{
			target: {SHA256: buildSHA},
		},
	}
	rawJSON, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(rawJSON)
	if len(encoded)%4 == 0 {
		rawJSON = append(rawJSON, ' ')
		encoded = base64.RawURLEncoding.EncodeToString(rawJSON)
	}
	if _, stdErr := base64.StdEncoding.DecodeString(encoded); stdErr == nil {
		t.Fatalf("test setup: expected StdEncoding.DecodeString to reject unpadded RawURLEncoding %q", encoded)
	}

	rel := mcrypto.SignedRelease{
		Number:   1,
		Manifest: encoded,
	}
	relBytes, err := json.Marshal(rel)
	if err != nil {
		t.Fatalf("marshal signed release: %v", err)
	}
	releasesDir := filepath.Join(st.Writer.StateDir, "releases")
	if err := os.MkdirAll(releasesDir, 0o750); err != nil {
		t.Fatalf("mkdir releases: %v", err)
	}
	if err := os.WriteFile(filepath.Join(releasesDir, "00000001.json"), relBytes, 0o600); err != nil {
		t.Fatalf("write release 00000001.json: %v", err)
	}
	if st.Writer.Releases.Latest() == nil {
		t.Fatalf("test setup: expected Releases.Latest() to find 00000001.json")
	}

	// Because the latest release ALREADY matches the staged build, buildsWaitingCount MUST be 0.
	if got := srv.buildsWaitingCount(); got != 0 {
		t.Fatalf("buildsWaitingCount() = %d want 0 (manifest should decode via RawURLEncoding)", got)
	}

	// Now update the staged binary on disk -> buildsWaitingCount MUST be 1.
	if err := os.WriteFile(binPath, []byte(strings.Repeat("v2", 20)), 0o600); err != nil {
		t.Fatalf("update dist binary: %v", err)
	}
	if got := srv.buildsWaitingCount(); got != 1 {
		t.Fatalf("buildsWaitingCount() = %d want 1 after staged binary changed", got)
	}
}
