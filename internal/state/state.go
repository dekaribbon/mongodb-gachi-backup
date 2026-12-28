package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

const CurrentVersion = 1

// State records the last successfully uploaded backup.
type State struct {
	Version         int      `json:"version"`
	ContentHash     string   `json:"contentHash"`
	LastUploadedKey string   `json:"lastUploadedKey"`
	LastUploadedAt  string   `json:"lastUploadedAt"`
	DumpOptions     []string `json:"dumpOptions"`
}

// Load reads state.json from path. Returns (nil, nil) if the file does not exist.
func Load(path string) (*State, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read state file %s: %w", path, err)
	}

	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse state file %s: %w", path, err)
	}
	if s.Version != CurrentVersion {
		return nil, fmt.Errorf("unsupported state version %d in %s (expected %d)", s.Version, path, CurrentVersion)
	}
	return &s, nil
}

// Matches returns true if s represents a completed upload for the exact same
// contentHash and dumpOptions.
func (s *State) Matches(contentHash string, dumpOptions []string) bool {
	if s == nil {
		return false
	}
	if s.Version != CurrentVersion {
		return false
	}
	if s.ContentHash == "" || s.LastUploadedKey == "" || s.LastUploadedAt == "" {
		return false
	}
	if s.ContentHash != contentHash {
		return false
	}
	return slices.Equal(s.DumpOptions, dumpOptions)
}

// Save atomically writes s as JSON to path via a temp file and rename.
func Save(path string, s *State) error {
	if s == nil {
		return errors.New("cannot save nil state")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create state directory %s: %w", dir, err)
	}

	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state file: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp state file to %s: %w", path, err)
	}
	cleanup = false

	// Best-effort directory sync so rename is durable across crashes.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
