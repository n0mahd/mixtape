//go:build unix

package cookies

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	keyringTimeout   = 10 * time.Second
	maxKeyringStdout = 4096
)

// Keyring identifies where a Chromium browser stores its Safe Storage password.
type Keyring struct {
	// MacOS holds candidate macOS Keychain (service, account) pairs tried in order.
	MacOS [][2]string
	// LinuxApps holds candidate secret-tool "application" attributes tried in order on Linux.
	LinuxApps []string
	// KWallet holds candidate KDE KWallet (folder, entry) pairs tried in order on Linux.
	KWallet [][2]string
}

type toolResultKind uint8

const (
	toolFound toolResultKind = iota
	toolNotInstalled
	toolEmptyOrFailed
)

type toolResult struct {
	kind   toolResultKind
	secret *crypto.SecretBytes
}

// KeyringLookup is the outcome of looking up a browser's Safe Storage password.
type KeyringLookup struct {
	Found  bool
	Secret *crypto.SecretBytes
	Issue  KeyringIssue
}

// Zero wipes any secret password held by KeyringLookup.
func (l *KeyringLookup) Zero() {
	if l == nil {
		return
	}
	l.Secret.Zero()
	l.Secret = nil
	l.Found = false
}

// String redacts KeyringLookup so passwords can never be logged.
func (l KeyringLookup) String() string {
	if l.Found {
		return "KeyringLookup{Found}"
	}
	return "KeyringLookup{Issue=" + string(l.Issue) + "}"
}

func secretFromCommand(ctx context.Context, name string, args ...string) toolResult {
	cmdCtx, cancel := context.WithTimeout(ctx, keyringTimeout)
	defer cancel()

	//nolint:gosec // G204: callers pass fixed OS keyring binaries (/usr/bin/security, secret-tool, kwallet-query) with static arguments.
	cmd := exec.CommandContext(cmdCtx, name, args...)
	cmd.Stdin = nil
	cmd.Stderr = io.Discard

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return toolResult{kind: toolEmptyOrFailed}
	}
	if startErr := cmd.Start(); startErr != nil {
		if errors.Is(startErr, exec.ErrNotFound) || errors.Is(startErr, os.ErrNotExist) {
			return toolResult{kind: toolNotInstalled}
		}
		return toolResult{kind: toolEmptyOrFailed}
	}

	raw, readErr := io.ReadAll(io.LimitReader(stdout, maxKeyringStdout))
	defer clear(raw)

	waitErr := cmd.Wait()
	if readErr != nil || waitErr != nil {
		return toolResult{kind: toolEmptyOrFailed}
	}
	trimmed := bytes.TrimRight(raw, "\r\n")
	if len(trimmed) == 0 || !utf8.Valid(trimmed) {
		return toolResult{kind: toolEmptyOrFailed}
	}
	return toolResult{
		kind:   toolFound,
		secret: crypto.NewSecretBytes(trimmed),
	}
}

// LookupKeyring retrieves the Safe Storage password for kr on osKind.
func LookupKeyring(ctx context.Context, kr Keyring, osKind OS) KeyringLookup {
	switch osKind {
	case OSMacOS:
		for _, pair := range kr.MacOS {
			res := secretFromCommand(
				ctx,
				"/usr/bin/security",
				"find-generic-password", "-w", "-s", pair[0], "-a", pair[1],
			)
			if res.kind == toolFound {
				return KeyringLookup{Found: true, Secret: res.secret}
			}
		}
		return KeyringLookup{Issue: KeyringIssueKeychainDenied}
	case OSLinux:
		anyTool := false
		for _, app := range kr.LinuxApps {
			res := secretFromCommand(ctx, "secret-tool", "lookup", "application", app)
			switch res.kind {
			case toolFound:
				return KeyringLookup{Found: true, Secret: res.secret}
			case toolEmptyOrFailed:
				anyTool = true
			case toolNotInstalled:
				goto tryKWallet
			}
		}
	tryKWallet:
		for _, pair := range kr.KWallet {
			res := secretFromCommand(ctx, "kwallet-query", "-r", pair[1], "-f", pair[0], "kdewallet")
			switch res.kind {
			case toolFound:
				return KeyringLookup{Found: true, Secret: res.secret}
			case toolEmptyOrFailed:
				anyTool = true
			case toolNotInstalled:
				goto doneLinux
			}
		}
	doneLinux:
		if anyTool || (len(kr.LinuxApps) == 0 && len(kr.KWallet) == 0) {
			return KeyringLookup{Issue: KeyringIssueUnavailable}
		}
		return KeyringLookup{Issue: KeyringIssueToolMissing}
	default:
		return KeyringLookup{Issue: KeyringIssueUnavailable}
	}
}

// KeyringHint returns human-readable guidance for a KeyringIssue.
func KeyringHint(issue KeyringIssue) string {
	switch issue {
	case KeyringIssueToolMissing:
		return "install libsecret (secret-tool) or kwallet-query so mxtp can read Chromium's Safe Storage key"
	case KeyringIssueUnavailable:
		return "unlock your login keyring and open the browser once so its Safe Storage key is available"
	case KeyringIssueKeychainDenied:
		return "run `mxtp cookies doctor` while unlocked and choose Allow (not Always Allow) on the macOS Keychain prompt"
	default:
		return "unlock your login keyring and open the browser once so its Safe Storage key is available"
	}
}
