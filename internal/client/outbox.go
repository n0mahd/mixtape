package client

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// OutboxItem is one queued proposal stored in ~/.local/state/mixtape-client/outbox/<key>.json.
type OutboxItem struct {
	Proposal catalog.NewProposal `json:"proposal"`
	QueuedAt uint64              `json:"queued_at"`
}

// OutboxBackoff tracks per-proposal retry backoff across daemon passes.
type OutboxBackoff struct {
	entries map[string]backoffEntry
}

type backoffEntry struct {
	failures uint32
	nextTry  time.Time
}

// HubBack clears all pending retry timers when connectivity to the hub returns.
func (b *OutboxBackoff) HubBack() {
	if b == nil {
		return
	}
	b.entries = nil
}

func (b *OutboxBackoff) ready(key string, now time.Time) bool {
	if b == nil || b.entries == nil {
		return true
	}
	e, ok := b.entries[key]
	if !ok {
		return true
	}
	return !now.Before(e.nextTry)
}

func (b *OutboxBackoff) failed(key string, now time.Time) {
	if b == nil {
		return
	}
	if b.entries == nil {
		b.entries = make(map[string]backoffEntry)
	}
	e := b.entries[key]
	shift := min(e.failures, 6)
	wait := time.Duration(30<<shift) * time.Second
	if wait > 30*time.Minute {
		wait = 30 * time.Minute
	}
	e.failures++
	e.nextTry = now.Add(wait)
	b.entries[key] = e
}

func (b *OutboxBackoff) clear(key string) {
	if b == nil || b.entries == nil {
		return
	}
	delete(b.entries, key)
}

// QueueOutbox writes a validated proposal to outboxDir/<key>.json (mode 0600).
func QueueOutbox(outboxDir string, prop catalog.NewProposal, now uint64) error {
	if !kernel.IsHex(prop.Key, 32) {
		return fmt.Errorf("invalid proposal key %q", prop.Key)
	}
	item := OutboxItem{
		Proposal: prop,
		QueuedAt: now,
	}
	data, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writePrivateConfig(filepath.Join(outboxDir, prop.Key+".json"), data)
}

// ListOutbox reads all queued outbox items sorted by QueuedAt ascending.
func ListOutbox(outboxDir string) []OutboxItem {
	entries, err := os.ReadDir(outboxDir)
	if err != nil {
		return nil
	}
	var items []OutboxItem
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, rErr := safefs.ReadBoundedRegular(filepath.Join(outboxDir, e.Name()), catalog.ProposalMaxBody)
		if rErr != nil {
			continue
		}
		var it OutboxItem
		if jErr := json.Unmarshal(raw, &it); jErr != nil || !kernel.IsHex(it.Proposal.Key, 32) {
			continue
		}
		items = append(items, it)
	}
	slices.SortFunc(items, func(a, b OutboxItem) int {
		if a.QueuedAt != b.QueuedAt {
			if a.QueuedAt < b.QueuedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Proposal.Key, b.Proposal.Key)
	})
	return items
}

// RemoveOutbox deletes one queued proposal by its 32-hex key.
func RemoveOutbox(outboxDir, key string) error {
	if !kernel.IsHex(key, 32) {
		return fmt.Errorf("invalid proposal key %q", key)
	}
	path := filepath.Join(outboxDir, key+".json")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// FlushResult summarizes one outbox flush attempt against the hub.
type FlushResult struct {
	Sent    []catalog.NewProposal
	Refused []RefusedProposal
}

// RefusedProposal records a proposal rejected permanently by the hub.
type RefusedProposal struct {
	Name string
	Why  string
}

// FlushOutbox attempts to send all ready queued proposals to the hub.
func FlushOutbox(ctx context.Context, outboxDir string, cfg Config, httpClient *HubHTTPClient, backoff *OutboxBackoff, now time.Time) FlushResult {
	var res FlushResult
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	items := ListOutbox(outboxDir)
	for _, it := range items {
		key := it.Proposal.Key
		if !backoff.ready(key, now) {
			continue
		}
		pr := httpClient.Propose(ctx, cfg.Hub, cfg.Token, it.Proposal)
		if pr.Sent {
			backoff.clear(key)
			if rmErr := RemoveOutbox(outboxDir, key); rmErr != nil {
				_ = rmErr
			}
			res.Sent = append(res.Sent, it.Proposal)
			continue
		}
		if pr.Refused != "" {
			backoff.clear(key)
			if rmErr := RemoveOutbox(outboxDir, key); rmErr != nil {
				_ = rmErr
			}
			res.Refused = append(res.Refused, RefusedProposal{Name: it.Proposal.Name, Why: pr.Refused})
			continue
		}
		backoff.failed(key, now)
	}
	return res
}
