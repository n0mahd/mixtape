//go:build unix

package board

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const maxClientConfigBytes int64 = 1024 * 1024

// ClientSettings holds the subset of ~/.config/mixtape/client.toml fields used by board operations.
type ClientSettings struct {
	Hub                string
	Token              SecretToken
	Machine            string
	BoardRemoteActions bool
}

// ReadClientSettings reads hub, token, machine, and board_remote_actions from client.toml
// without following symlinks and enforcing a 1 MiB cap.
func ReadClientSettings(configPath string) (ClientSettings, error) {
	data, err := safefs.ReadBoundedRegular(configPath, maxClientConfigBytes)
	if err != nil {
		return ClientSettings{}, err
	}
	return ParseClientSettings(string(data)), nil
}

// ParseClientSettings parses the top-level fields of client.toml used by Work Board sync.
func ParseClientSettings(tomlText string) ClientSettings {
	var out ClientSettings
	inTopLevel := true
	for line := range strings.SplitSeq(tomlText, "\n") {
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			inTopLevel = false
			continue
		}
		if !inTopLevel {
			continue
		}
		key, rawVal, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		k := strings.TrimSpace(key)
		v := strings.TrimSpace(rawVal)
		switch k {
		case "hub":
			if s, okStr := unquoteTOMLString(v); okStr {
				out.Hub = s
			}
		case "token":
			if s, okStr := unquoteTOMLString(v); okStr {
				out.Token = NewSecretToken(s)
			}
		case "machine":
			if s, okStr := unquoteTOMLString(v); okStr {
				out.Machine = s
			}
		case "board_remote_actions":
			switch v {
			case "true":
				out.BoardRemoteActions = true
			case "false":
				out.BoardRemoteActions = false
			}
		}
	}
	return out
}

// UpdateBoardRemoteActions atomically updates top-level `board_remote_actions = true|false`
// in client.toml while preserving all comments, other keys, and sections verbatim.
// Refuses symlinks and non-regular files, and writes with mode 0600 via safefs.WriteAtomicPath.
func UpdateBoardRemoteActions(configPath string, enabled bool) (bool, error) {
	if err := safefs.CheckNoSymlinksAlong(configPath); err != nil {
		return false, err
	}
	data, err := safefs.ReadBoundedRegular(configPath, maxClientConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("client config not found at %s (pair this machine first)", configPath)
		}
		return false, err
	}

	next := setTopLevelTOMLBool(string(data), "board_remote_actions", enabled)
	if next == string(data) {
		return enabled, nil
	}
	if err := safefs.WriteAtomicPath(configPath, []byte(next), 0o600); err != nil {
		return false, fmt.Errorf("can't write %s: %w", configPath, err)
	}
	return enabled, nil
}

func setTopLevelTOMLBool(text, key string, val bool) string {
	valStr := "false"
	if val {
		valStr = "true"
	}
	desiredLine := fmt.Sprintf("%s = %s", key, valStr)

	lines := strings.Split(text, "\n")
	trailingNL := strings.HasSuffix(text, "\n")
	if trailingNL {
		lines = lines[:len(lines)-1]
	}

	firstSectionIdx := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if strings.HasPrefix(trimmed, "[") {
			firstSectionIdx = i
			break
		}
		if k, _, ok := strings.Cut(trimmed, "="); ok && strings.TrimSpace(k) == key {
			lines[i] = desiredLine
			out := strings.Join(lines, "\n")
			if trailingNL || out != "" {
				out += "\n"
			}
			return out
		}
	}

	// Insert before the first [section] header (or at end of top-level keys).
	insertAt := firstSectionIdx
	for insertAt > 0 && strings.TrimSpace(lines[insertAt-1]) == "" {
		insertAt--
	}
	outLines := make([]string, 0, len(lines)+1)
	outLines = append(outLines, lines[:insertAt]...)
	outLines = append(outLines, desiredLine)
	outLines = append(outLines, lines[insertAt:]...)
	return strings.Join(outLines, "\n") + "\n"
}

func stripTOMLComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := range len(line) {
		b := line[i]
		if escaped {
			escaped = false
			continue
		}
		switch {
		case inDouble:
			switch b {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
		case inSingle:
			if b == '\'' {
				inSingle = false
			}
		default:
			switch b {
			case '"':
				inDouble = true
			case '\'':
				inSingle = true
			case '#':
				return line[:i]
			}
		}
	}
	return line
}

func unquoteTOMLString(raw string) (string, bool) {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		var b strings.Builder
		inner := raw[1 : len(raw)-1]
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) {
				i++
				switch inner[i] {
				case '"', '\\':
					b.WriteByte(inner[i])
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte('\\')
					b.WriteByte(inner[i])
				}
			} else {
				b.WriteByte(inner[i])
			}
		}
		return b.String(), true
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return raw[1 : len(raw)-1], true
	}
	return "", false
}

// ResolveMachineForThread queries the hub board snapshot to locate the unique machine
// owning threadID. Returns an actionable error if ambiguous or unknown.
func ResolveMachineForThread(ctx context.Context, admin AdminTransport, threadID string) (string, error) {
	if !coreboard.IsValidT3ID(threadID) {
		return "", fmt.Errorf("invalid thread id `%s`", threadID)
	}
	snap, err := admin.GetAdminSnapshot(ctx)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, r := range snap.Reports {
		found := false
		for _, t := range r.Threads {
			if t.ThreadID == threadID {
				found = true
				break
			}
		}
		if !found {
			for _, n := range r.WaitingOnYou {
				if n.ThreadID == threadID {
					found = true
					break
				}
			}
		}
		if found {
			matches = append(matches, r.MachineID)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		if len(snap.Machines) == 1 {
			return snap.Machines[0].MachineID, nil
		}
		return "", fmt.Errorf("couldn't determine which machine owns thread `%s`; pass --machine <name>", threadID)
	default:
		return "", fmt.Errorf("thread `%s` appears on multiple machines (%s); pass --machine <name>", threadID, strings.Join(matches, ", "))
	}
}

// ReplyToThread validates a thread reply action, resolves the target machine if machine is empty,
// and enqueues it on the hub via AdminTransport.
func ReplyToThread(ctx context.Context, admin AdminTransport, threadID, message, machine string) (coreboard.ActionEnqueueResponse, error) {
	if !coreboard.IsValidT3ID(threadID) {
		return coreboard.ActionEnqueueResponse{}, fmt.Errorf("invalid thread id `%s`", threadID)
	}
	action := coreboard.Action{
		Value: coreboard.ActionReplyThread{
			ThreadID: threadID,
			Message:  message,
		},
	}
	if err := action.Validate(); err != nil {
		return coreboard.ActionEnqueueResponse{}, err
	}

	targetMachineID := ""
	if strings.TrimSpace(machine) != "" {
		targetMachineID = coreboard.SanitizeMachineSlug(machine)
	} else {
		resolved, err := ResolveMachineForThread(ctx, admin, threadID)
		if err != nil {
			return coreboard.ActionEnqueueResponse{}, err
		}
		targetMachineID = resolved
	}

	return admin.EnqueueAdminAction(ctx, coreboard.ActionEnqueueRequest{
		TargetMachineID: targetMachineID,
		Action:          action,
	})
}
