package backup

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"mongodb-gachi-backup/internal/archiver"
	"mongodb-gachi-backup/internal/config"
	"mongodb-gachi-backup/internal/hasher"
	"mongodb-gachi-backup/internal/lock"
	"mongodb-gachi-backup/internal/notifier"
	"mongodb-gachi-backup/internal/state"
)

// Status describes the outcome of a backup run.
type Status string

const (
	StatusUploaded Status = "uploaded"
	StatusSkipped  Status = "skipped"
)

// Dumper executes a MongoDB dump into outDir.
type Dumper interface {
	Dump(ctx context.Context, outDir string) error
}

// Archiver compresses srcDir into dstPath and returns metadata.
type Archiver interface {
	Archive(ctx context.Context, srcDir, dstPath string) (*archiver.Result, error)
}

// Uploader uploads filePath to the configured object store under key.
type Uploader interface {
	Upload(ctx context.Context, key, filePath string) error
}

// Notifier sends notifications when a backup fails.
type Notifier interface {
	NotifyFailure(ctx context.Context, event notifier.FailureEvent) error
}

// Result summarizes a completed backup run.
type Result struct {
	Status        Status
	ContentHash   string
	ObjectKey     string
	ArchiveSize   int64
	ArchiveSHA256 string
	FileCount     int
	RawBytes      int64
	Duration      time.Duration
}

// Dependencies holds injectable components for Runner.
type Dependencies struct {
	Dumper      Dumper
	Archiver    Archiver
	NewUploader func(ctx context.Context) (Uploader, error)
	Notifier    Notifier
	Now         func() time.Time
	Logger      *slog.Logger
}

// Runner executes a single backup cycle.
type Runner struct {
	cfg  *config.Config
	deps Dependencies
}

// NewRunner creates a Runner with the given config and dependencies.
func NewRunner(cfg *config.Config, deps Dependencies) *Runner {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return &Runner{cfg: cfg, deps: deps}
}

// Run executes the full backup workflow:
// lock -> temp dir -> dump -> hash -> compare state -> (skip OR archive -> upload -> save state) -> cleanup.
// If deps.Notifier is configured, any failure triggers a best-effort webhook notification.
func (r *Runner) Run(ctx context.Context) (*Result, error) {
	start := r.deps.Now()
	res, err := r.run(ctx, start)
	if err != nil && r.deps.Notifier != nil {
		now := r.deps.Now().In(r.cfg.Location)
		event := notifier.FailureEvent{
			Status:    "failed",
			DB:        r.cfg.MongoDBDB,
			Error:     err.Error(),
			Timestamp: now.Format(time.RFC3339),
			Duration:  now.Sub(start).String(),
		}
		if notifyErr := r.deps.Notifier.NotifyFailure(ctx, event); notifyErr != nil {
			r.deps.Logger.Warn("failed to send failure webhook notification", "error", notifyErr)
		}
	}
	return res, err
}

func (r *Runner) run(ctx context.Context, start time.Time) (*Result, error) {
	log := r.deps.Logger

	fileLock, err := lock.Acquire(r.cfg.LockFilePath())
	if err != nil {
		return nil, fmt.Errorf("acquire backup lock: %w", err)
	}
	defer func() {
		if relErr := fileLock.Release(); relErr != nil {
			log.Warn("failed to release lock", "error", relErr)
		}
	}()

	if err := os.MkdirAll(r.cfg.WorkDir, 0o755); err != nil {
		return nil, fmt.Errorf("create work directory %s: %w", r.cfg.WorkDir, err)
	}
	tmpDir, err := os.MkdirTemp(r.cfg.WorkDir, "mongodb-gachi-backup-*")
	if err != nil {
		return nil, fmt.Errorf("create temp directory in %s: %w", r.cfg.WorkDir, err)
	}
	defer func() {
		if rmErr := os.RemoveAll(tmpDir); rmErr != nil {
			log.Warn("failed to remove temp directory", "path", tmpDir, "error", rmErr)
		}
	}()

	dumpDir := filepath.Join(tmpDir, "dump")
	dumpOpts := r.cfg.DumpOptions()

	log.Info("starting mongodump", "db", r.cfg.MongoDBDB, "exclude_collections", r.cfg.MongoDBExcludeCollections)
	if err := r.deps.Dumper.Dump(ctx, dumpDir); err != nil {
		return nil, err
	}

	hashResult, err := hasher.HashDir(dumpDir)
	if err != nil {
		return nil, fmt.Errorf("hash dump directory: %w", err)
	}
	log.Info("dump completed",
		"content_hash", hashResult.SHA256,
		"file_count", hashResult.FileCount,
		"raw_bytes", hashResult.TotalBytes,
	)

	statePath := r.cfg.StateFilePath()
	prevState, err := state.Load(statePath)
	if err != nil {
		return nil, fmt.Errorf("load previous state: %w", err)
	}

	uploadReason := "changed"
	if prevState == nil {
		uploadReason = "initial"
	} else if prevState.Matches(hashResult.SHA256, dumpOpts) {
		forceInterval := r.cfg.ForceUploadInterval()
		if forceInterval <= 0 {
			dur := r.deps.Now().Sub(start)
			log.Info("backup skipped: no changes detected",
				"content_hash", hashResult.SHA256,
				"last_uploaded_key", prevState.LastUploadedKey,
				"last_uploaded_at", prevState.LastUploadedAt,
				"duration", dur.String(),
			)
			return &Result{
				Status:      StatusSkipped,
				ContentHash: hashResult.SHA256,
				ObjectKey:   prevState.LastUploadedKey,
				FileCount:   hashResult.FileCount,
				RawBytes:    hashResult.TotalBytes,
				Duration:    dur,
			}, nil
		}

		lastUploadedAt, parseErr := time.Parse(time.RFC3339, prevState.LastUploadedAt)
		now := r.deps.Now()
		if parseErr != nil {
			log.Warn("forcing upload: failed to parse lastUploadedAt",
				"last_uploaded_at", prevState.LastUploadedAt,
				"error", parseErr,
			)
			uploadReason = "forced_interval"
		} else if elapsed := now.Sub(lastUploadedAt); elapsed >= forceInterval {
			log.Info("forcing upload: interval since last upload exceeded",
				"last_uploaded_at", prevState.LastUploadedAt,
				"elapsed", elapsed.String(),
				"force_upload_interval", forceInterval.String(),
			)
			uploadReason = "forced_interval"
		} else {
			dur := now.Sub(start)
			log.Info("backup skipped: no changes detected",
				"content_hash", hashResult.SHA256,
				"last_uploaded_key", prevState.LastUploadedKey,
				"last_uploaded_at", prevState.LastUploadedAt,
				"force_upload_interval", forceInterval.String(),
				"elapsed", elapsed.String(),
				"duration", dur.String(),
			)
			return &Result{
				Status:      StatusSkipped,
				ContentHash: hashResult.SHA256,
				ObjectKey:   prevState.LastUploadedKey,
				FileCount:   hashResult.FileCount,
				RawBytes:    hashResult.TotalBytes,
				Duration:    dur,
			}, nil
		}
	} else if prevState.ContentHash == hashResult.SHA256 {
		uploadReason = "options_changed"
	}

	runTime := r.deps.Now().In(r.cfg.Location)
	filename := archiver.FormatFilename(runTime, r.cfg.Location)
	objectKey := r.cfg.ObjectKey(filename)
	archivePath := filepath.Join(tmpDir, filename)

	log.Info("archiving dump", "archive", filename, "zstd_level", r.cfg.ZstdLevel, "zstd_long", r.cfg.ZstdLong)
	archResult, err := r.deps.Archiver.Archive(ctx, dumpDir, archivePath)
	if err != nil {
		return nil, fmt.Errorf("archive dump: %w", err)
	}
	log.Info("archive created",
		"archive", filename,
		"archive_bytes", archResult.Size,
		"archive_sha256", archResult.SHA256,
	)

	up, err := r.deps.NewUploader(ctx)
	if err != nil {
		return nil, fmt.Errorf("initialize uploader: %w", err)
	}

	log.Info("uploading backup", "bucket", r.cfg.R2Bucket, "key", objectKey, "archive_bytes", archResult.Size)
	if err := up.Upload(ctx, objectKey, archResult.Path); err != nil {
		return nil, fmt.Errorf("upload backup: %w", err)
	}

	newState := &state.State{
		Version:         state.CurrentVersion,
		ContentHash:     hashResult.SHA256,
		LastUploadedKey: objectKey,
		LastUploadedAt:  runTime.Format(time.RFC3339),
		DumpOptions:     dumpOpts,
	}
	if err := state.Save(statePath, newState); err != nil {
		return nil, fmt.Errorf("save state after upload succeeded for key %s: %w", objectKey, err)
	}

	dur := r.deps.Now().Sub(start)
	log.Info("backup uploaded",
		"reason", uploadReason,
		"bucket", r.cfg.R2Bucket,
		"key", objectKey,
		"content_hash", hashResult.SHA256,
		"archive_bytes", archResult.Size,
		"archive_sha256", archResult.SHA256,
		"duration", dur.String(),
	)

	return &Result{
		Status:        StatusUploaded,
		ContentHash:   hashResult.SHA256,
		ObjectKey:     objectKey,
		ArchiveSize:   archResult.Size,
		ArchiveSHA256: archResult.SHA256,
		FileCount:     hashResult.FileCount,
		RawBytes:      hashResult.TotalBytes,
		Duration:      dur,
	}, nil
}
