package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata"

	"mongodb-gachi-backup/internal/archiver"
	"mongodb-gachi-backup/internal/backup"
	"mongodb-gachi-backup/internal/config"
	"mongodb-gachi-backup/internal/dumper"
	"mongodb-gachi-backup/internal/notifier"
	"mongodb-gachi-backup/internal/uploader"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	cfg, err := config.LoadFromEnv()
	if err != nil {
		logger.Error("configuration error", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var failNotifier backup.Notifier
	if cfg.WebhookURL != "" {
		failNotifier = notifier.NewWebhook(cfg.WebhookURL)
	}

	runner := backup.NewRunner(cfg, backup.Dependencies{
		Dumper:   dumper.New(cfg.MongoDBURI, cfg.MongoDBDB, cfg.MongoDBExcludeCollections),
		Archiver: archiver.New(cfg.ZstdLevel, cfg.ZstdLong, cfg.MinArchiveBytes),
		NewUploader: func(ctx context.Context) (backup.Uploader, error) {
			return uploader.New(ctx, uploader.Options{
				EndpointURL:     cfg.R2EndpointURL,
				Bucket:          cfg.R2Bucket,
				Region:          cfg.R2Region,
				AccessKeyID:     cfg.R2AccessKeyID,
				SecretAccessKey: cfg.R2SecretAccessKey,
			})
		},
		Notifier: failNotifier,
		Logger:   logger,
	})

	if _, err := runner.Run(ctx); err != nil {
		logger.Error("backup failed", "error", err)
		os.Exit(1)
	}
}
