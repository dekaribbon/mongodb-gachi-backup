package hasher

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, path string, data []byte, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestHashDirIgnoresTimestampsAndPermissions(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()

	t1 := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 28, 12, 34, 56, 0, time.UTC)

	writeFile(t, filepath.Join(d1, "growi", "pages.bson"), []byte("hello"), t1)
	writeFile(t, filepath.Join(d1, "growi", "pages.metadata.json"), []byte(`{"indexes":[]}`), t1)

	writeFile(t, filepath.Join(d2, "growi", "pages.metadata.json"), []byte(`{"indexes":[]}`), t2)
	writeFile(t, filepath.Join(d2, "growi", "pages.bson"), []byte("hello"), t2)
	if err := os.Chmod(filepath.Join(d2, "growi", "pages.bson"), 0o600); err != nil {
		t.Fatal(err)
	}

	r1, err := HashDir(d1)
	if err != nil {
		t.Fatalf("HashDir(d1) failed: %v", err)
	}
	r2, err := HashDir(d2)
	if err != nil {
		t.Fatalf("HashDir(d2) failed: %v", err)
	}

	if r1.SHA256 != r2.SHA256 {
		t.Errorf("hashes differ: %s vs %s", r1.SHA256, r2.SHA256)
	}
	if r1.FileCount != 2 || r2.FileCount != 2 {
		t.Errorf("unexpected file counts: %d, %d", r1.FileCount, r2.FileCount)
	}
}

func TestHashDirDetectsContentRenameAndBoundaryShifts(t *testing.T) {
	now := time.Now()

	base := t.TempDir()
	writeFile(t, filepath.Join(base, "a"), []byte("12"), now)
	writeFile(t, filepath.Join(base, "b"), []byte("34"), now)
	rBase, err := HashDir(base)
	if err != nil {
		t.Fatal(err)
	}

	changed := t.TempDir()
	writeFile(t, filepath.Join(changed, "a"), []byte("12"), now)
	writeFile(t, filepath.Join(changed, "b"), []byte("35"), now)
	rChanged, err := HashDir(changed)
	if err != nil {
		t.Fatal(err)
	}
	if rBase.SHA256 == rChanged.SHA256 {
		t.Error("content change was not detected")
	}

	shifted := t.TempDir()
	writeFile(t, filepath.Join(shifted, "a"), []byte("1"), now)
	writeFile(t, filepath.Join(shifted, "b"), []byte("234"), now)
	rShifted, err := HashDir(shifted)
	if err != nil {
		t.Fatal(err)
	}
	if rBase.SHA256 == rShifted.SHA256 {
		t.Error("boundary shift across files was not detected")
	}

	renamed := t.TempDir()
	writeFile(t, filepath.Join(renamed, "a"), []byte("12"), now)
	writeFile(t, filepath.Join(renamed, "c"), []byte("34"), now)
	rRenamed, err := HashDir(renamed)
	if err != nil {
		t.Fatal(err)
	}
	if rBase.SHA256 == rRenamed.SHA256 {
		t.Error("file rename was not detected")
	}
}

func TestHashDirRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.bson")
	writeFile(t, target, []byte("data"), time.Now())
	if err := os.Symlink(target, filepath.Join(dir, "link.bson")); err != nil {
		t.Fatal(err)
	}
	if _, err := HashDir(dir); err == nil {
		t.Error("expected error on symlink")
	}
}
