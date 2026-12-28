package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mongodb-gachi-backup/internal/archiver"
	"mongodb-gachi-backup/internal/config"
	"mongodb-gachi-backup/internal/lock"
	"mongodb-gachi-backup/internal/notifier"
	"mongodb-gachi-backup/internal/state"
)

type fakeDumper struct {
	fn func(ctx context.Context, outDir string) error
}

func (f fakeDumper) Dump(ctx context.Context, outDir string) error {
	return f.fn(ctx, outDir)
}

type fakeArchiver struct {
	calls int
	fn    func(ctx context.Context, srcDir, dstPath string) (*archiver.Result, error)
}

func (f *fakeArchiver) Archive(ctx context.Context, srcDir, dstPath string) (*archiver.Result, error) {
	f.calls++
	if f.fn != nil {
		return f.fn(ctx, srcDir, dstPath)
	}
	if err := os.WriteFile(dstPath, []byte("fake-archive-bytes-12345678901234567890"), 0o644); err != nil {
		return nil, err
	}
	return &archiver.Result{Path: dstPath, Size: 39, SHA256: "deadbeef"}, nil
}

type fakeUploader struct {
	calls int
	keys  []string
	err   error
}

func (f *fakeUploader) Upload(_ context.Context, key, _ string) error {
	f.calls++
	f.keys = append(f.keys, key)
	return f.err
}

type fakeNotifier struct {
	events []notifier.FailureEvent
	err    error
}

func (f *fakeNotifier) NotifyFailure(_ context.Context, event notifier.FailureEvent) error {
	f.events = append(f.events, event)
	return f.err
}

func newTestConfig(t *testing.T, exclude []string) *config.Config {
	t.Helper()
	base := t.TempDir()
	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	return &config.Config{
		MongoDBURI:                "mongodb://mongo:27017/?replicaSet=rs0",
		MongoDBDB:                 "growi",
		MongoDBExcludeCollections: exclude,
		R2EndpointURL:             "https://example.r2.cloudflarestorage.com",
		R2Bucket:                  "growi-backup",
		R2Prefix:                  "backups",
		R2Region:                  "auto",
		R2AccessKeyID:             "key",
		R2SecretAccessKey:         "secret",
		StateDir:                  filepath.Join(base, "state"),
		WorkDir:                   filepath.Join(base, "work"),
		TZ:                        "Asia/Tokyo",
		Location:                  loc,
		ZstdLevel:                 19,
		ZstdLong:                  27,
		MinArchiveBytes:           32,
	}
}

func writeDumpFile(outDir, rel, content string) error {
	p := filepath.Join(outDir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o644)
}

func TestRunnerUploadSkipChangeAndOptionsChange(t *testing.T) {
	cfg := newTestConfig(t, []string{"sessions"})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dumpData := "v1"
	fixedTime := time.Date(2026, 1, 2, 3, 4, 5, 0, cfg.Location)

	d := fakeDumper{fn: func(_ context.Context, outDir string) error {
		return writeDumpFile(outDir, "growi/pages.bson", dumpData)
	}}
	a := &fakeArchiver{}
	u := &fakeUploader{}
	newUpCalls := 0
	newUp := func(context.Context) (Uploader, error) {
		newUpCalls++
		return u, nil
	}

	// 1. First run uploads and saves state.
	r := NewRunner(cfg, Dependencies{
		Dumper:      d,
		Archiver:    a,
		NewUploader: newUp,
		Now:         func() time.Time { return fixedTime },
		Logger:      logger,
	})
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	if res.Status != StatusUploaded || u.calls != 1 || newUpCalls != 1 {
		t.Fatalf("run 1 unexpected: status=%s uploadCalls=%d newUpCalls=%d", res.Status, u.calls, newUpCalls)
	}
	if res.ObjectKey != "backups/backup-20260102030405.tar.zst" {
		t.Fatalf("unexpected key: %s", res.ObjectKey)
	}
	assertWorkDirEmpty(t, cfg.WorkDir)

	// 2. Second run with identical dump skips without touching uploader or R2 client.
	res, err = r.Run(context.Background())
	if err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	if res.Status != StatusSkipped || u.calls != 1 || newUpCalls != 1 {
		t.Fatalf("run 2 unexpected: status=%s uploadCalls=%d newUpCalls=%d", res.Status, u.calls, newUpCalls)
	}
	assertWorkDirEmpty(t, cfg.WorkDir)

	// 3. Third run with changed dump uploads again.
	dumpData = "v2"
	fixedTime = fixedTime.Add(time.Hour)
	res, err = r.Run(context.Background())
	if err != nil {
		t.Fatalf("run 3 failed: %v", err)
	}
	if res.Status != StatusUploaded || u.calls != 2 || newUpCalls != 2 {
		t.Fatalf("run 3 unexpected: status=%s uploadCalls=%d newUpCalls=%d", res.Status, u.calls, newUpCalls)
	}

	// 4. Fourth run with identical dump but changed exclude collections uploads again.
	cfg.MongoDBExcludeCollections = []string{"logs", "sessions"}
	fixedTime = fixedTime.Add(time.Hour)
	res, err = r.Run(context.Background())
	if err != nil {
		t.Fatalf("run 4 failed: %v", err)
	}
	if res.Status != StatusUploaded || u.calls != 3 || newUpCalls != 3 {
		t.Fatalf("run 4 unexpected: status=%s uploadCalls=%d newUpCalls=%d", res.Status, u.calls, newUpCalls)
	}
}

func TestRunnerForceUploadInterval(t *testing.T) {
	cfg := newTestConfig(t, nil)
	cfg.ForceUploadIntervalDays = 7
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Date(2026, 1, 1, 3, 0, 0, 0, cfg.Location)

	d := fakeDumper{fn: func(_ context.Context, outDir string) error {
		return writeDumpFile(outDir, "growi/pages.bson", "unchanged")
	}}
	a := &fakeArchiver{}
	u := &fakeUploader{}
	r := NewRunner(cfg, Dependencies{
		Dumper:      d,
		Archiver:    a,
		NewUploader: func(context.Context) (Uploader, error) { return u, nil },
		Now:         func() time.Time { return now },
		Logger:      logger,
	})

	// 1. Initial upload.
	res, err := r.Run(context.Background())
	if err != nil || res.Status != StatusUploaded || u.calls != 1 {
		t.Fatalf("run 1 unexpected: res=%+v err=%v calls=%d", res, err, u.calls)
	}

	// 2. 6 days later: still skipped.
	now = now.Add(6 * 24 * time.Hour)
	res, err = r.Run(context.Background())
	if err != nil || res.Status != StatusSkipped || u.calls != 1 {
		t.Fatalf("run 2 (6d) unexpected: res=%+v err=%v calls=%d", res, err, u.calls)
	}

	// 3. 7 days after initial upload: forced re-upload despite identical hash.
	now = now.Add(24 * time.Hour)
	res, err = r.Run(context.Background())
	if err != nil || res.Status != StatusUploaded || u.calls != 2 {
		t.Fatalf("run 3 (7d) unexpected: res=%+v err=%v calls=%d", res, err, u.calls)
	}

	// 4. 1 day later: skipped again because lastUploadedAt was refreshed.
	now = now.Add(24 * time.Hour)
	res, err = r.Run(context.Background())
	if err != nil || res.Status != StatusSkipped || u.calls != 2 {
		t.Fatalf("run 4 (8d) unexpected: res=%+v err=%v calls=%d", res, err, u.calls)
	}

	// 5. Unparseable lastUploadedAt forces upload safely.
	st, err := state.Load(cfg.StateFilePath())
	if err != nil {
		t.Fatal(err)
	}
	st.LastUploadedAt = "not-a-timestamp"
	if err := state.Save(cfg.StateFilePath(), st); err != nil {
		t.Fatal(err)
	}
	res, err = r.Run(context.Background())
	if err != nil || res.Status != StatusUploaded || u.calls != 3 {
		t.Fatalf("run 5 (bad timestamp) unexpected: res=%+v err=%v calls=%d", res, err, u.calls)
	}
}

func TestRunnerWebhookNotification(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("not called on upload or skip", func(t *testing.T) {
		cfg := newTestConfig(t, nil)
		n := &fakeNotifier{}
		r := NewRunner(cfg, Dependencies{
			Dumper: fakeDumper{fn: func(_ context.Context, outDir string) error {
				return writeDumpFile(outDir, "growi/pages.bson", "data")
			}},
			Archiver:    &fakeArchiver{},
			NewUploader: func(context.Context) (Uploader, error) { return &fakeUploader{}, nil },
			Notifier:    n,
			Logger:      logger,
		})
		if _, err := r.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(n.events) != 0 {
			t.Fatalf("expected 0 failure notifications, got %d", len(n.events))
		}
	})

	t.Run("called on failure and notifier error does not mask backup error", func(t *testing.T) {
		cfg := newTestConfig(t, nil)
		n := &fakeNotifier{err: errors.New("webhook down")}
		origErr := errors.New("dump boom")
		r := NewRunner(cfg, Dependencies{
			Dumper:      fakeDumper{fn: func(context.Context, string) error { return origErr }},
			Archiver:    &fakeArchiver{},
			NewUploader: func(context.Context) (Uploader, error) { return &fakeUploader{}, nil },
			Notifier:    n,
			Logger:      logger,
		})
		err := func() error {
			_, e := r.Run(context.Background())
			return e
		}()
		if !errors.Is(err, origErr) {
			t.Fatalf("expected original error %v, got %v", origErr, err)
		}
		if len(n.events) != 1 || n.events[0].DB != "growi" || n.events[0].Status != "failed" {
			t.Fatalf("unexpected notification events: %+v", n.events)
		}
	})
}

func TestRunnerFailuresDoNotUpdateStateAndCleanWorkDir(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("dump failure", func(t *testing.T) {
		cfg := newTestConfig(t, nil)
		a := &fakeArchiver{}
		u := &fakeUploader{}
		r := NewRunner(cfg, Dependencies{
			Dumper:      fakeDumper{fn: func(context.Context, string) error { return errors.New("boom") }},
			Archiver:    a,
			NewUploader: func(context.Context) (Uploader, error) { return u, nil },
			Logger:      logger,
		})
		if _, err := r.Run(context.Background()); err == nil {
			t.Fatal("expected error")
		}
		if a.calls != 0 || u.calls != 0 {
			t.Errorf("archive/upload should not run: archive=%d upload=%d", a.calls, u.calls)
		}
		if s, err := state.Load(cfg.StateFilePath()); err != nil || s != nil {
			t.Errorf("state must not exist, got s=%+v err=%v", s, err)
		}
		assertWorkDirEmpty(t, cfg.WorkDir)
	})

	t.Run("archive failure", func(t *testing.T) {
		cfg := newTestConfig(t, nil)
		u := &fakeUploader{}
		r := NewRunner(cfg, Dependencies{
			Dumper: fakeDumper{fn: func(_ context.Context, outDir string) error {
				return writeDumpFile(outDir, "growi/pages.bson", "data")
			}},
			Archiver: &fakeArchiver{fn: func(context.Context, string, string) (*archiver.Result, error) {
				return nil, errors.New("zstd failed")
			}},
			NewUploader: func(context.Context) (Uploader, error) { return u, nil },
			Logger:      logger,
		})
		if _, err := r.Run(context.Background()); err == nil {
			t.Fatal("expected error")
		}
		if u.calls != 0 {
			t.Errorf("upload should not run, got %d", u.calls)
		}
		if s, err := state.Load(cfg.StateFilePath()); err != nil || s != nil {
			t.Errorf("state must not exist, got s=%+v err=%v", s, err)
		}
		assertWorkDirEmpty(t, cfg.WorkDir)
	})

	t.Run("upload failure preserves previous state", func(t *testing.T) {
		cfg := newTestConfig(t, nil)
		orig := &state.State{
			Version:         state.CurrentVersion,
			ContentHash:     "old-hash",
			LastUploadedKey: "backups/old.tar.zst",
			LastUploadedAt:  "2026-01-01T00:00:00+09:00",
			DumpOptions:     cfg.DumpOptions(),
		}
		if err := state.Save(cfg.StateFilePath(), orig); err != nil {
			t.Fatal(err)
		}
		u := &fakeUploader{err: errors.New("network error")}
		r := NewRunner(cfg, Dependencies{
			Dumper: fakeDumper{fn: func(_ context.Context, outDir string) error {
				return writeDumpFile(outDir, "growi/pages.bson", "new-data")
			}},
			Archiver:    &fakeArchiver{},
			NewUploader: func(context.Context) (Uploader, error) { return u, nil },
			Logger:      logger,
		})
		if _, err := r.Run(context.Background()); err == nil {
			t.Fatal("expected error")
		}
		got, err := state.Load(cfg.StateFilePath())
		if err != nil {
			t.Fatal(err)
		}
		if got.ContentHash != "old-hash" || got.LastUploadedKey != "backups/old.tar.zst" {
			t.Errorf("state was modified on failed upload: %+v", got)
		}
		assertWorkDirEmpty(t, cfg.WorkDir)
	})

	t.Run("lock contention aborts before dump or upload", func(t *testing.T) {
		cfg := newTestConfig(t, nil)
		held, err := lock.Acquire(cfg.LockFilePath())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Release() }()

		dumpCalled := false
		a := &fakeArchiver{}
		u := &fakeUploader{}
		r := NewRunner(cfg, Dependencies{
			Dumper: fakeDumper{fn: func(context.Context, string) error {
				dumpCalled = true
				return nil
			}},
			Archiver:    a,
			NewUploader: func(context.Context) (Uploader, error) { return u, nil },
			Logger:      logger,
		})
		if _, err := r.Run(context.Background()); !errors.Is(err, lock.ErrLocked) {
			t.Fatalf("expected ErrLocked, got %v", err)
		}
		if dumpCalled || a.calls != 0 || u.calls != 0 {
			t.Errorf("unexpected calls while locked: dump=%v archive=%d upload=%d", dumpCalled, a.calls, u.calls)
		}
	})
}

func assertWorkDirEmpty(t *testing.T, workDir string) {
	t.Helper()
	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatalf("ReadDir(%s) failed: %v", workDir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty workDir, found: %v", entries)
	}
}
