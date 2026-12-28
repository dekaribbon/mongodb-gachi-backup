package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMissingReturnsNil(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s != nil {
		t.Fatalf("expected nil state, got %+v", s)
	}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	want := &State{
		Version:         CurrentVersion,
		ContentHash:     "abc123",
		LastUploadedKey: "backups/backup-20260101030000.tar.zst",
		LastUploadedAt:  "2026-01-01T03:00:00+09:00",
		DumpOptions:     []string{"--db", "growi", "--excludeCollection", "sessions"},
	}

	if err := Save(path, want); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !got.Matches(want.ContentHash, want.DumpOptions) {
		t.Fatalf("expected loaded state %+v to match", got)
	}

	// Ensure no leftover temp files remain.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("unexpected files in state dir: %v", entries)
	}
}

func TestMatchesChecksAllConditions(t *testing.T) {
	base := &State{
		Version:         CurrentVersion,
		ContentHash:     "hash1",
		LastUploadedKey: "backups/a.tar.zst",
		LastUploadedAt:  "2026-01-01T03:00:00+09:00",
		DumpOptions:     []string{"--db", "growi", "--excludeCollection", "sessions"},
	}

	var nilState *State
	if nilState.Matches("hash1", base.DumpOptions) {
		t.Error("nil state must not match")
	}
	if !base.Matches("hash1", []string{"--db", "growi", "--excludeCollection", "sessions"}) {
		t.Error("identical state must match")
	}
	if base.Matches("hash2", base.DumpOptions) {
		t.Error("different hash must not match")
	}
	if base.Matches("hash1", []string{"--db", "growi"}) {
		t.Error("different dumpOptions must not match")
	}

	incomplete := *base
	incomplete.LastUploadedKey = ""
	if incomplete.Matches("hash1", base.DumpOptions) {
		t.Error("incomplete upload state must not match")
	}
}

func TestLoadRejectsCorruptOrUnsupportedVersion(t *testing.T) {
	dir := t.TempDir()

	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(corrupt); err == nil {
		t.Error("expected error for corrupt JSON")
	}

	badVer := filepath.Join(dir, "badver.json")
	if err := os.WriteFile(badVer, []byte(`{"version":99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(badVer); err == nil {
		t.Error("expected error for unsupported version")
	}
}
