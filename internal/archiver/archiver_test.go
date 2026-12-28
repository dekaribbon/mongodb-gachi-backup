package archiver

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFormatFilenameUsesTimezone(t *testing.T) {
	utc := time.Date(2026, 1, 1, 18, 5, 9, 0, time.UTC)
	jst, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if got := FormatFilename(utc, jst); got != "backup-20260102030509.tar.zst" {
		t.Errorf("FormatFilename(JST) = %q, want backup-20260102030509.tar.zst", got)
	}
	if got := FormatFilename(utc, time.UTC); got != "backup-20260101180509.tar.zst" {
		t.Errorf("FormatFilename(UTC) = %q, want backup-20260101180509.tar.zst", got)
	}
}

func TestArchiveRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd not available")
	}

	tmp := t.TempDir()
	dumpDir := filepath.Join(tmp, "dump")
	if err := os.MkdirAll(filepath.Join(dumpDir, "growi"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantContent := strings.Repeat("growi page content\n", 100)
	if err := os.WriteFile(filepath.Join(dumpDir, "growi", "pages.bson"), []byte(wantContent), 0o644); err != nil {
		t.Fatal(err)
	}

	archivePath := filepath.Join(tmp, "backup-test.tar.zst")
	a := New(3, 0, 32)
	res, err := a.Archive(context.Background(), dumpDir, archivePath)
	if err != nil {
		t.Fatalf("Archive failed: %v", err)
	}
	if res.Size < 32 {
		t.Errorf("unexpectedly small archive: %d", res.Size)
	}
	if len(res.SHA256) != 64 {
		t.Errorf("unexpected sha256 length: %q", res.SHA256)
	}

	extractDir := filepath.Join(tmp, "extract")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "zstd -dc \"$1\" | tar -xf - -C \"$2\"", "_", archivePath, extractDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("extract failed: %v: %s", err, out)
	}

	got, err := os.ReadFile(filepath.Join(extractDir, "dump", "growi", "pages.bson"))
	if err != nil {
		t.Fatalf("read extracted file: %v", err)
	}
	if string(got) != wantContent {
		t.Fatalf("extracted content mismatch")
	}
}

func TestArchiveRejectsTooSmallOutput(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd not available")
	}

	tmp := t.TempDir()
	dumpDir := filepath.Join(tmp, "dump")
	if err := os.MkdirAll(dumpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(tmp, "tiny.tar.zst")
	a := New(3, 0, 1024*1024)
	if _, err := a.Archive(context.Background(), dumpDir, archivePath); err == nil {
		t.Fatal("expected error for archive smaller than MinBytes")
	}
}
