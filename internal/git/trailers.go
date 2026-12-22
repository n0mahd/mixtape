//go:build unix

package git

import (
	"fmt"
	"strings"
	"unicode"
)

const (
	// MixtapeTrailerKey is the git trailer key marking commits made by Mixtape.
	MixtapeTrailerKey = "Mixtape-Change"
	// MixtapeTrailer is the trailer appended to commits made by the hub.
	MixtapeTrailer = "Mixtape-Change: hub"
	// MixtapeMCPTrailer is the trailer carried by commits made through the built-in MCP server.
	MixtapeMCPTrailer = "Mixtape-Change: mcp"
	// MixtapeAutoUpdateTrailer is the trailer carried by hub skill auto-updater commits.
	MixtapeAutoUpdateTrailer = "Mixtape-Change: auto-update"
	// MixtapeCLITrailer is the trailer carried by owner CLI (mxtp) commits.
	MixtapeCLITrailer = "Mixtape-Change: cli"
	// MixtapeProposalTrailer is the trailer carried by commits importing machine proposals.
	MixtapeProposalTrailer = "Mixtape-Change: proposal"
	// ChangeAgentSync is the Mixtape-Change value for external agent workspace sync commits.
	ChangeAgentSync = "agent-sync"
	// MixtapeAgentSyncTrailer is the trailer carried by commits produced by agent workspace sync.
	MixtapeAgentSyncTrailer = "Mixtape-Change: " + ChangeAgentSync
	// MixtapeCLITokenTrailerKey records which CLI token ID (never the token secret) made a commit.
	//nolint:gosec // G101: git commit trailer key name, never a secret credential.
	MixtapeCLITokenTrailerKey = "Mixtape-Cli-Token"
	// MixtapeMachineTrailerKey records which paired machine submitted an MCP commit.
	MixtapeMachineTrailerKey = "Mixtape-Machine"
	// TrailerAgent records which agent workspace slug produced an agent-sync commit.
	TrailerAgent = "Mixtape-Agent"
)

func hasMixtapeTrailer(message string) bool {
	prefix := MixtapeTrailerKey + ":"
	for _, line := range strings.Split(message, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			return true
		}
	}
	return false
}

func trimEndSpace(s string) string {
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

// WithMixtapeTrailer returns message with MixtapeTrailer as its last paragraph
// (once), preserving any existing Mixtape-Change trailer.
func WithMixtapeTrailer(message string) string {
	if hasMixtapeTrailer(message) {
		return message
	}
	return fmt.Sprintf("%s\n\n%s", trimEndSpace(message), MixtapeTrailer)
}

// WithAutoUpdateTrailer returns message with MixtapeAutoUpdateTrailer as its
// last paragraph (once).
func WithAutoUpdateTrailer(message string) string {
	if hasMixtapeTrailer(message) {
		return message
	}
	return fmt.Sprintf("%s\n\n%s", trimEndSpace(message), MixtapeAutoUpdateTrailer)
}

// WithProposalTrailer returns message with MixtapeProposalTrailer as its last
// paragraph (once).
func WithProposalTrailer(message string) string {
	if hasMixtapeTrailer(message) {
		return message
	}
	return fmt.Sprintf("%s\n\n%s", trimEndSpace(message), MixtapeProposalTrailer)
}

// WithCLITrailer returns message with MixtapeCLITrailer and the sanitized CLI
// token ID as its last paragraph (once).
func WithCLITrailer(message, tokenID string) string {
	if hasMixtapeTrailer(message) {
		return message
	}
	var b strings.Builder
	for i := range len(tokenID) {
		c := tokenID[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		if isDigit || isLower || isUpper {
			b.WriteByte(c)
			if b.Len() == 32 {
				break
			}
		}
	}
	id := b.String()
	if id == "" {
		return fmt.Sprintf("%s\n\n%s", trimEndSpace(message), MixtapeCLITrailer)
	}
	return fmt.Sprintf("%s\n\n%s\n%s: %s", trimEndSpace(message), MixtapeCLITrailer, MixtapeCLITokenTrailerKey, id)
}

// WithMCPTrailer returns message with MixtapeMCPTrailer and the sanitized
// calling machine name as its last paragraph (once).
func WithMCPTrailer(message, machine string) string {
	if hasMixtapeTrailer(message) {
		return message
	}
	var b strings.Builder
	count := 0
	for _, r := range machine {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count == 64 {
			break
		}
	}
	cleanMachine := strings.TrimSpace(b.String())
	if cleanMachine == "" {
		return fmt.Sprintf("%s\n\n%s", trimEndSpace(message), MixtapeMCPTrailer)
	}
	return fmt.Sprintf("%s\n\n%s\n%s: %s", trimEndSpace(message), MixtapeMCPTrailer, MixtapeMachineTrailerKey, cleanMachine)
}

// WithAgentSyncTrailer returns message with MixtapeAgentSyncTrailer and the
// sanitized workspace agent slug as its last paragraph (once).
func WithAgentSyncTrailer(message, agentSlug string) string {
	if hasMixtapeTrailer(message) {
		return message
	}
	var b strings.Builder
	count := 0
	for _, r := range agentSlug {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count == 64 {
			break
		}
	}
	cleanAgent := strings.TrimSpace(b.String())
	if cleanAgent == "" {
		return fmt.Sprintf("%s\n\n%s", trimEndSpace(message), MixtapeAgentSyncTrailer)
	}
	return fmt.Sprintf("%s\n\n%s\n%s: %s", trimEndSpace(message), MixtapeAgentSyncTrailer, TrailerAgent, cleanAgent)
}
