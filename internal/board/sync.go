//go:build unix

package board

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
)

// Daemon WAL-debounced Live Work Board sync intervals and backoff ladder.
const (
	// WALDebounce is the delay after a statev2.sqlite-wal change before collecting & uploading.
	WALDebounce = 2 * time.Second
	// WALCheckInterval is the poll granularity for checking statev2.sqlite-wal metadata.
	WALCheckInterval = 1 * time.Second
	// HeartbeatInterval is the periodic upload interval when remote actions are off.
	HeartbeatInterval = 60 * time.Second
	// RemoteActionsPollInterval is the faster poll interval when board_remote_actions is true.
	RemoteActionsPollInterval = 10 * time.Second
)

// ErrorBackoffSecs defines the exponential backoff ladder after consecutive sync errors
// (10s -> 30s -> 60s -> 300s, capped at 300s, reset to 0 on success).
var ErrorBackoffSecs = [4]int64{10, 30, 60, 300}

// FileStamp holds size and mtime for one regular file.
type FileStamp struct {
	Size    int64
	ModTime time.Time
}

// WalStamp is a cheap non-following metadata stamp for statev2.sqlite and statev2.sqlite-wal.
type WalStamp struct {
	DB  *FileStamp
	WAL *FileStamp
}

// Equal reports whether w and other represent the same DB/WAL metadata state.
func (w WalStamp) Equal(other WalStamp) bool {
	return fileStampEqual(w.DB, other.DB) && fileStampEqual(w.WAL, other.WAL)
}

func fileStampEqual(a, b *FileStamp) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Size == b.Size && a.ModTime.Equal(b.ModTime)
}

// HasT3DB reports whether statev2.sqlite exists as a regular file on this machine.
func (w WalStamp) HasT3DB() bool {
	return w.DB != nil
}

// ReadWalStamp reads non-following metadata (size + mtime) for statev2.sqlite and
// statev2.sqlite-wal without opening SQLite or traversing symlinks.
func ReadWalStamp(t3UserdataDir string) WalStamp {
	norm, ok := normalizeDirPath(t3UserdataDir)
	if !ok {
		return WalStamp{}
	}
	dirInfo, err := os.Lstat(norm)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return WalStamp{}
	}
	readMeta := func(name string) *FileStamp {
		info, statErr := os.Lstat(filepath.Join(norm, name))
		if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil
		}
		return &FileStamp{Size: info.Size(), ModTime: info.ModTime()}
	}
	return WalStamp{
		DB:  readMeta("statev2.sqlite"),
		WAL: readMeta("statev2.sqlite-wal"),
	}
}

// ReadProjectBoardsStamp computes a cheap non-following metadata fingerprint over
// tracked project `.t3-project/{coord.db,coord.db-wal,coord.db-journal,board.md}` files using os.Lstat.
// Never opens files, runs SQLite, or follows symlinks.
func ReadProjectBoardsStamp(roots []string) [32]byte {
	buf := make([]byte, 0, len(roots)*128)
	for _, root := range roots {
		norm, ok := normalizeDirPath(root)
		if !ok {
			continue
		}
		buf = append(buf, norm...)
		buf = append(buf, 0)
		rootInfo, rootErr := os.Lstat(norm)
		if rootErr != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
			buf = append(buf, '!', 0)
			continue
		}
		t3Dir := filepath.Join(norm, ".t3-project")
		dirInfo, err := os.Lstat(t3Dir)
		if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
			buf = append(buf, '!', 0)
			continue
		}
		for _, name := range [...]string{"coord.db", "coord.db-wal", "coord.db-journal", "board.md"} {
			buf = append(buf, name...)
			buf = append(buf, 0)
			info, statErr := os.Lstat(filepath.Join(t3Dir, name))
			if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				buf = append(buf, '-', 0)
				continue
			}
			buf = strconv.AppendInt(buf, info.Size(), 10)
			buf = append(buf, ':')
			buf = strconv.AppendInt(buf, info.ModTime().UnixNano(), 10)
			buf = append(buf, 0)
		}
	}
	return sha256.Sum256(buf)
}

// SyncState holds in-memory deduplication, debounce, and error-backoff state for mxtp daemon.
type SyncState struct {
	LastReport          *coreboard.MachineReport
	LastUploadedAt      time.Time
	HasLastUploaded     bool
	LastWalStamp        *WalStamp
	TrackedProjectRoots []string
	LastAttemptAt       time.Time
	HasLastAttempt      bool
	ConsecutiveErrors   uint32
}

// BackoffDuration returns the backoff wait for the current ConsecutiveErrors count
// (0s when healthy, then 10s -> 30s -> 60s -> 300s capped at 300s).
func (s *SyncState) BackoffDuration() time.Duration {
	if s == nil || s.ConsecutiveErrors == 0 {
		return 0
	}
	idx := int(s.ConsecutiveErrors - 1)
	if idx >= len(ErrorBackoffSecs) {
		idx = len(ErrorBackoffSecs) - 1
	}
	return time.Duration(ErrorBackoffSecs[idx]) * time.Second
}

// RecordAttempt updates LastAttemptAt and resets or advances ConsecutiveErrors.
func (s *SyncState) RecordAttempt(now time.Time, succeeded bool) {
	if s == nil {
		return
	}
	s.LastAttemptAt = now
	s.HasLastAttempt = true
	if succeeded {
		s.ConsecutiveErrors = 0
		return
	}
	if s.ConsecutiveErrors < ^uint32(0) {
		s.ConsecutiveErrors++
	}
}

// InBackoffAt reports whether the daemon is currently cooling down after a prior sync error.
func (s *SyncState) InBackoffAt(now time.Time) bool {
	wait := s.BackoffDuration()
	if wait <= 0 || !s.HasLastAttempt {
		return false
	}
	elapsed := now.Sub(s.LastAttemptAt)
	if elapsed < 0 {
		return true
	}
	return elapsed < wait
}

// SyncOutcomeKind classifies the result of one SyncOnce pass.
type SyncOutcomeKind uint8

const (
	// SyncSkipped means T3 Code is not installed on this machine (skipped with 0 faults).
	SyncSkipped SyncOutcomeKind = iota + 1
	// SyncUnchanged means content matched the previous upload and heartbeat is not due.
	SyncUnchanged
	// SyncSynced means the report was uploaded (with optional previews and remote actions).
	SyncSynced
)

// SyncOutcome describes what one SyncOnce pass did.
type SyncOutcome struct {
	Kind             SyncOutcomeKind
	Changed          bool
	PreviewsUploaded int
	ContextsUploaded int
	ActionsExecuted  int
}

// SyncConfig holds local opt-in policy for SyncOnce.
type SyncConfig struct {
	// RemoteActionsEnabled is the local fail-closed consent gate (`board_remote_actions` in client.toml).
	// Default is false: remote actions returned by the hub are NEVER executed unless explicitly true.
	RemoteActionsEnabled bool
	// Now optionally overrides wall-clock time for deterministic tests.
	Now func() time.Time
}

// SyncOnce runs one Work Board sync pass against transport.
// Enforces the fail-closed RemoteActionsEnabled gate even if the server returns actions.
func SyncOnce(
	ctx context.Context,
	cfg SyncConfig,
	transport SyncTransport,
	state *SyncState,
	collectorCfg CollectorConfig,
	runnerCfg ActionRunnerConfig,
	force bool,
) (SyncOutcome, error) {
	if state == nil {
		state = &SyncState{}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	stamp := ReadWalStamp(collectorCfg.T3UserdataDir)
	if !stamp.HasT3DB() {
		return SyncOutcome{Kind: SyncSkipped}, nil
	}

	collected, err := CollectMachineBoardWithContexts(ctx, collectorCfg)
	if err != nil {
		return SyncOutcome{}, err
	}
	state.TrackedProjectRoots = slices.Clone(collected.ProjectRoots)
	report := collected.Report
	report.RemoteActionsEnabled = cfg.RemoteActionsEnabled

	heartbeat := HeartbeatInterval
	if cfg.RemoteActionsEnabled {
		heartbeat = RemoteActionsPollInterval
	}
	sameContent := state.LastReport != nil && state.LastReport.ContentEq(report)
	now := nowFn()
	dueHeartbeat := !state.HasLastUploaded || now.Sub(state.LastUploadedAt) >= heartbeat

	if !force && sameContent && !dueHeartbeat {
		stampCopy := stamp
		state.LastWalStamp = &stampCopy
		return SyncOutcome{Kind: SyncUnchanged}, nil
	}

	answer, err := transport.PostReport(ctx, report)
	if err != nil {
		return SyncOutcome{}, err
	}
	reportCopy := report
	state.LastReport = &reportCopy
	state.LastUploadedAt = nowFn()
	state.HasLastUploaded = true
	stampCopy := stamp
	state.LastWalStamp = &stampCopy

	attDir := AttachmentsDir(collectorCfg.T3UserdataDir)
	previewsUploaded := 0
	for _, filename := range answer.MissingPreviews {
		stem, ext, _, ok := ParsePreviewFilename(filename)
		if !ok {
			continue
		}
		data, ok := ReadAttachmentBytes(attDir, stem, ext)
		if !ok {
			continue
		}
		if putErr := transport.PutPreview(ctx, filename, data); putErr == nil {
			previewsUploaded++
		}
	}

	contextsUploaded := 0
	for _, sha := range answer.MissingContexts {
		key := strings.ToLower(strings.TrimSpace(sha))
		if !coreboard.IsValidSHA256Hex(key) {
			continue
		}
		data, ok := collected.Contexts[key]
		if !ok || len(data) == 0 {
			continue
		}
		if putErr := transport.PutContext(ctx, key, data); putErr == nil {
			contextsUploaded++
		}
	}

	// OPT-IN LOCAL CONSENT GATE (fail-closed): NEVER execute remote actions unless
	// local cfg.RemoteActionsEnabled == true, even if the hub returned actions.
	actionsExecuted := 0
	if cfg.RemoteActionsEnabled && len(answer.Actions) > 0 {
		for _, req := range answer.Actions {
			result, execErr := ExecuteBoardAction(ctx, runnerCfg, req.ID, req.Action)
			if execErr != nil {
				result = coreboard.ActionResult{
					ID:         req.ID,
					OK:         false,
					Message:    execErr.Error(),
					FinishedAt: nowUnixSecs(),
				}
				result.Sanitize()
			}
			if postErr := transport.PostActionResult(ctx, req.ID, result); postErr != nil {
				_ = postErr
			}
			actionsExecuted++
		}
		// Re-collect and push an updated report shortly after executing remote actions.
		if updated, colErr := CollectMachineBoardWithContexts(ctx, collectorCfg); colErr == nil {
			state.TrackedProjectRoots = slices.Clone(updated.ProjectRoots)
			updated.Report.RemoteActionsEnabled = cfg.RemoteActionsEnabled
			if repAns, repErr := transport.PostReport(ctx, updated.Report); repErr == nil {
				uCopy := updated.Report
				state.LastReport = &uCopy
				state.LastUploadedAt = nowFn()
				state.HasLastUploaded = true
				for _, sha := range repAns.MissingContexts {
					key := strings.ToLower(strings.TrimSpace(sha))
					if data, ok := updated.Contexts[key]; ok && len(data) > 0 {
						if putErr := transport.PutContext(ctx, key, data); putErr == nil {
							contextsUploaded++
						}
					}
				}
			}
		}
	}

	return SyncOutcome{
		Kind:             SyncSynced,
		Changed:          answer.Changed,
		PreviewsUploaded: previewsUploaded,
		ContextsUploaded: contextsUploaded,
		ActionsExecuted:  actionsExecuted,
	}, nil
}

// Serve runs the long-lived WAL-debounced Work Board sync loop until ctx is cancelled.
// loadConfig is invoked only when statev2.sqlite exists and config file metadata changes.
func Serve(
	ctx context.Context,
	t3UserdataDir string,
	loadState func() (SyncConfig, SyncTransport, CollectorConfig, ActionRunnerConfig, bool),
) {
	var state SyncState
	var pendingSince time.Time
	hasPending := false
	var lastSeenStamp WalStamp
	var lastProjStamp [32]byte
	hasLastProjStamp := false

	ticker := time.NewTicker(WALCheckInterval)
	defer ticker.Stop()

	for {
		stamp := ReadWalStamp(t3UserdataDir)
		if stamp.HasT3DB() {
			if cfg, transport, collectorCfg, runnerCfg, ok := loadState(); ok && transport != nil {
				now := time.Now()
				firstRun := !state.HasLastUploaded
				changed := false
				if !stamp.Equal(lastSeenStamp) {
					lastSeenStamp = stamp
					changed = true
				}
				if len(state.TrackedProjectRoots) > 0 {
					projStamp := ReadProjectBoardsStamp(state.TrackedProjectRoots)
					if !hasLastProjStamp {
						lastProjStamp = projStamp
						hasLastProjStamp = true
					} else if projStamp != lastProjStamp {
						lastProjStamp = projStamp
						changed = true
					}
				}
				if changed && !firstRun {
					pendingSince = now
					hasPending = true
				}
				debounceReady := hasPending && now.Sub(pendingSince) >= WALDebounce
				interval := HeartbeatInterval
				if cfg.RemoteActionsEnabled {
					interval = RemoteActionsPollInterval
				}
				heartbeatDue := !state.HasLastUploaded || now.Sub(state.LastUploadedAt) >= interval
				retryDue := state.ConsecutiveErrors > 0

				if (firstRun || debounceReady || heartbeatDue || retryDue) && !state.InBackoffAt(now) {
					hasPending = false
					force := firstRun || debounceReady || retryDue
					prevRoots := state.TrackedProjectRoots
					_, err := SyncOnce(ctx, cfg, transport, &state, collectorCfg, runnerCfg, force)
					state.RecordAttempt(time.Now(), err == nil)
					if err == nil {
						if len(state.TrackedProjectRoots) == 0 {
							lastProjStamp = [32]byte{}
							hasLastProjStamp = false
						} else if !hasLastProjStamp || !slices.Equal(prevRoots, state.TrackedProjectRoots) {
							lastProjStamp = ReadProjectBoardsStamp(state.TrackedProjectRoots)
							hasLastProjStamp = true
						}
					}
				}
			}
		} else {
			hasPending = false
			lastSeenStamp = WalStamp{}
			lastProjStamp = [32]byte{}
			hasLastProjStamp = false
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
