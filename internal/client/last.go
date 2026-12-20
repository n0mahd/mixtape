package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/n0mahd/mixtape/internal/safefs"
)

// LastUpdate records what the most recent sync pass that changed anything did,
// persisted at ~/.local/state/mixtape-client/last-update.json (mode 0600).
type LastUpdate struct {
	Number   uint64   `json:"number"`
	At       uint64   `json:"at"`
	Summary  []string `json:"summary,omitempty"`
	Lines    []string `json:"lines,omitempty"`
	Problems []string `json:"problems,omitempty"`
}

// LoadLastUpdate reads last-update.json, returning zero LastUpdate if absent.
func LoadLastUpdate(path string) (LastUpdate, error) {
	raw, err := safefs.ReadBoundedRegular(path, 2*1024*1024)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LastUpdate{}, nil
		}
		return LastUpdate{}, fmt.Errorf("can't read %s: %w", path, err)
	}
	var lu LastUpdate
	if err := json.Unmarshal(raw, &lu); err != nil {
		return LastUpdate{}, fmt.Errorf("%s isn't valid: %w", path, err)
	}
	return lu, nil
}

// Save writes last-update.json atomically with mode 0600.
func (l LastUpdate) Save(path string) error {
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writePrivateConfig(path, data)
}
