package agents

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

func TestWritePortableBundleZipDeterministicNonExecAndSecretFree(t *testing.T) {
	fakeTok := "ghp_" + "0123456789abcdefghij" + "1234567890"
	ws := coreagents.WorkspaceView{
		Config: coreagents.WorkspaceConfig{
			Slug:        kernel.Slug("ops-agent"),
			Provider:    coreagents.ProviderOpenBot,
			DisplayName: "Ops Agent",
			Mode:        coreagents.SyncModeBackup,
		},
		Instructions: &coreagents.WorkspaceFile{
			RelPath: "INSTRUCTIONS.md",
			Kind:    coreagents.FileKindInstruction,
			Body:    kernel.NewUntrusted(kernel.Markdown("# Instructions\n\nStay calm.\n")),
		},
		Memory: []coreagents.WorkspaceFile{
			{
				RelPath: "memory/z.md",
				Kind:    coreagents.FileKindMemory,
				Body:    kernel.NewUntrusted(kernel.Markdown("# Z\n\nLast note.\n")),
			},
			{
				RelPath: "memory/a.md",
				Kind:    coreagents.FileKindMemory,
				Body:    kernel.NewUntrusted(kernel.Markdown("# A\n\nFirst note.\n")),
			},
			{
				RelPath: "memory/leaked.md",
				Kind:    coreagents.FileKindMemory,
				Body:    kernel.NewUntrusted(kernel.Markdown("TOKEN=" + fakeTok + "\n")),
			},
		},
		Routines: []coreagents.WorkspaceFile{
			{
				RelPath: "routines/check.md",
				Kind:    coreagents.FileKindRoutine,
				Body:    kernel.NewUntrusted(kernel.Markdown("# Check\n\nVerify backups.\n")),
			},
		},
		MCPServers: &coreagents.WorkspaceFile{
			RelPath: "mcp-servers.md",
			Kind:    coreagents.FileKindMCP,
			Body:    kernel.NewUntrusted(kernel.Markdown("# MCP Servers\n\n| Name |\n|---|\n| docs |\n")),
		},
	}

	var buf1, buf2 bytes.Buffer
	m1, err := WritePortableBundleZip(&buf1, ws, coreagents.AllMigrationCategories())
	if err != nil {
		t.Fatalf("WritePortableBundleZip(1): %v", err)
	}

	// Reorder memory slice and verify byte-for-byte identical zip archive.
	wsRev := ws
	wsRev.Memory = []coreagents.WorkspaceFile{ws.Memory[2], ws.Memory[1], ws.Memory[0]}
	m2, err := WritePortableBundleZip(&buf2, wsRev, coreagents.AllMigrationCategories())
	if err != nil {
		t.Fatalf("WritePortableBundleZip(2): %v", err)
	}
	if !bytes.Equal(buf1.Bytes(), buf2.Bytes()) {
		t.Fatalf("portable bundle zip output was not byte-for-byte deterministic (len1=%d len2=%d)", buf1.Len(), buf2.Len())
	}
	if m1.BundleHash == "" || m1.BundleHash != m2.BundleHash {
		t.Fatalf("BundleHash mismatch: %q vs %q", m1.BundleHash, m2.BundleHash)
	}
	if len(m1.SecretBlocks) != 1 || m1.SecretBlocks[0] != "memory/leaked.md" {
		t.Fatalf("expected memory/leaked.md in SecretBlocks, got %+v", m1.SecretBlocks)
	}

	zr, err := zip.NewReader(bytes.NewReader(buf1.Bytes()), int64(buf1.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}

	var names []string
	var manifestFound bool
	for _, f := range zr.File {
		names = append(names, f.Name)
		if !f.Modified.Equal(portableBundleEpoch) {
			t.Fatalf("entry %s timestamp = %v, want %v", f.Name, f.Modified, portableBundleEpoch)
		}
		if f.Mode().Perm() != 0o644 {
			t.Fatalf("entry %s mode = %o, want 0644", f.Name, f.Mode().Perm())
		}
		if f.Name == "memory/leaked.md" {
			t.Fatal("secret-bearing file memory/leaked.md leaked into zip archive")
		}
		rc, openErr := f.Open()
		if openErr != nil {
			t.Fatalf("open %s: %v", f.Name, openErr)
		}
		raw, readErr := io.ReadAll(rc)
		if closeErr := rc.Close(); closeErr != nil {
			t.Fatalf("close %s: %v", f.Name, closeErr)
		}
		if readErr != nil {
			t.Fatalf("read %s: %v", f.Name, readErr)
		}
		if strings.Contains(string(raw), fakeTok) {
			t.Fatalf("entry %s leaked secret token", f.Name)
		}
		if line, hasSecret := secret.FirstLine(string(raw)); hasSecret {
			t.Fatalf("entry %s triggered secret.FirstLine at line %d", f.Name, line)
		}
		if f.Name == PortableBundleManifestFile {
			manifestFound = true
			var decoded coreagents.PortableBundleManifest
			if uErr := json.Unmarshal(raw, &decoded); uErr != nil {
				t.Fatalf("decode manifest.json: %v", uErr)
			}
			if decoded.BundleHash != m1.BundleHash || decoded.SourceSlug != "ops-agent" || len(decoded.Entries) != 5 {
				t.Fatalf("unexpected decoded manifest: %+v", decoded)
			}
		}
	}
	if !manifestFound {
		t.Fatalf("manifest.json missing from zip entries: %v", names)
	}

	// Nil writer is rejected.
	if _, err := WritePortableBundleZip(nil, ws, coreagents.AllMigrationCategories()); err == nil {
		t.Fatal("WritePortableBundleZip accepted nil writer")
	}
}
