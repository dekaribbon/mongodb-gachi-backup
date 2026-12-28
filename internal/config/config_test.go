package config

import (
	"slices"
	"strings"
	"testing"
)

func baseEnv() map[string]string {
	return map[string]string{
		"MONGODB_URI":          "mongodb://mongo:27017/?replicaSet=rs0",
		"MONGODB_DB":           "growi",
		"R2_ENDPOINT_URL":      "https://example.r2.cloudflarestorage.com",
		"R2_BUCKET":            "growi-backup",
		"R2_ACCESS_KEY_ID":     "test-access-key",
		"R2_SECRET_ACCESS_KEY": "test-secret-key",
	}
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(mapLookup(baseEnv()))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.StateDir != DefaultStateDir {
		t.Errorf("StateDir = %q, want %q", cfg.StateDir, DefaultStateDir)
	}
	if cfg.WorkDir != DefaultWorkDir {
		t.Errorf("WorkDir = %q, want %q", cfg.WorkDir, DefaultWorkDir)
	}
	if cfg.TZ != DefaultTZ {
		t.Errorf("TZ = %q, want %q", cfg.TZ, DefaultTZ)
	}
	if cfg.ZstdLevel != DefaultZstdLevel {
		t.Errorf("ZstdLevel = %d, want %d", cfg.ZstdLevel, DefaultZstdLevel)
	}
	if cfg.ZstdLong != DefaultZstdLong {
		t.Errorf("ZstdLong = %d, want %d", cfg.ZstdLong, DefaultZstdLong)
	}
	if cfg.R2Region != DefaultR2Region {
		t.Errorf("R2Region = %q, want %q", cfg.R2Region, DefaultR2Region)
	}
	if cfg.ForceUploadIntervalDays != 0 || cfg.ForceUploadInterval() != 0 {
		t.Errorf("ForceUploadIntervalDays = %d, want 0", cfg.ForceUploadIntervalDays)
	}
	if cfg.WebhookURL != "" {
		t.Errorf("WebhookURL = %q, want empty", cfg.WebhookURL)
	}
	if got := cfg.ObjectKey("backup-20260101030000.tar.zst"); got != "backup-20260101030000.tar.zst" {
		t.Errorf("ObjectKey = %q", got)
	}
	wantOpts := []string{"--db", "growi"}
	if !slices.Equal(cfg.DumpOptions(), wantOpts) {
		t.Errorf("DumpOptions = %v, want %v", cfg.DumpOptions(), wantOpts)
	}
}

func TestLoadOptionsAndPrefix(t *testing.T) {
	env := baseEnv()
	env["MONGODB_EXCLUDE_COLLECTIONS"] = " sessions , logs,sessions, "
	env["R2_PREFIX"] = "/growi/daily/"
	env["ZSTD_LEVEL"] = "15"
	env["ZSTD_LONG"] = "0"
	env["TZ"] = "UTC"
	env["MIN_ARCHIVE_BYTES"] = "128"
	env["FORCE_UPLOAD_INTERVAL_DAYS"] = "7"
	env["WEBHOOK_URL"] = "https://hooks.example.com/notify"

	cfg, err := Load(mapLookup(env))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantCols := []string{"logs", "sessions"}
	if !slices.Equal(cfg.MongoDBExcludeCollections, wantCols) {
		t.Errorf("ExcludeCollections = %v, want %v", cfg.MongoDBExcludeCollections, wantCols)
	}
	wantOpts := []string{"--db", "growi", "--excludeCollection", "logs", "--excludeCollection", "sessions"}
	if !slices.Equal(cfg.DumpOptions(), wantOpts) {
		t.Errorf("DumpOptions = %v, want %v", cfg.DumpOptions(), wantOpts)
	}
	if got := cfg.ObjectKey("backup.tar.zst"); got != "growi/daily/backup.tar.zst" {
		t.Errorf("ObjectKey = %q, want growi/daily/backup.tar.zst", got)
	}
	if cfg.ZstdLevel != 15 || cfg.ZstdLong != 0 || cfg.MinArchiveBytes != 128 {
		t.Errorf("unexpected zstd/min config: level=%d long=%d min=%d", cfg.ZstdLevel, cfg.ZstdLong, cfg.MinArchiveBytes)
	}
	if cfg.ForceUploadIntervalDays != 7 || cfg.ForceUploadInterval().Hours() != 7*24 {
		t.Errorf("unexpected force upload interval: days=%d dur=%s", cfg.ForceUploadIntervalDays, cfg.ForceUploadInterval())
	}
	if cfg.WebhookURL != "https://hooks.example.com/notify" {
		t.Errorf("WebhookURL = %q", cfg.WebhookURL)
	}
}

func TestLoadPreservesMongoURIWithMultipleQueryParams(t *testing.T) {
	env := baseEnv()
	rawURI := "mongodb://user:p%40ss@mongo:27017/growi?replicaSet=rs0&ssl=false&authSource=admin"
	env["MONGODB_URI"] = rawURI

	cfg, err := Load(mapLookup(env))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MongoDBURI != rawURI {
		t.Errorf("MongoDBURI = %q, want %q", cfg.MongoDBURI, rawURI)
	}
}

func TestObjectKeySlashNormalization(t *testing.T) {
	cases := []struct {
		prefix string
		want   string
	}{
		{"", "backup-20260101030000.tar.zst"},
		{"/", "backup-20260101030000.tar.zst"},
		{"backups", "backups/backup-20260101030000.tar.zst"},
		{"backups/", "backups/backup-20260101030000.tar.zst"},
		{"/backups/daily/", "backups/daily/backup-20260101030000.tar.zst"},
	}
	for _, tc := range cases {
		env := baseEnv()
		env["R2_PREFIX"] = tc.prefix
		cfg, err := Load(mapLookup(env))
		if err != nil {
			t.Fatalf("prefix %q: unexpected error: %v", tc.prefix, err)
		}
		if got := cfg.ObjectKey("backup-20260101030000.tar.zst"); got != tc.want {
			t.Errorf("prefix %q: ObjectKey = %q, want %q", tc.prefix, got, tc.want)
		}
	}
}

func TestLoadValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(map[string]string)
		wantErr string
	}{
		{
			name:    "missing all required",
			mutate:  func(m map[string]string) { clear(m) },
			wantErr: "MONGODB_URI is required",
		},
		{
			name:    "invalid mongo uri scheme",
			mutate:  func(m map[string]string) { m["MONGODB_URI"] = "http://mongo:27017" },
			wantErr: "MONGODB_URI must be a valid",
		},
		{
			name:    "invalid db name",
			mutate:  func(m map[string]string) { m["MONGODB_DB"] = "growi/prod" },
			wantErr: "MONGODB_DB must not contain",
		},
		{
			name:    "invalid r2 endpoint",
			mutate:  func(m map[string]string) { m["R2_ENDPOINT_URL"] = "ftp://example.com" },
			wantErr: "R2_ENDPOINT_URL must be a valid",
		},
		{
			name:    "invalid tz",
			mutate:  func(m map[string]string) { m["TZ"] = "Mars/Olympus_Mons" },
			wantErr: "TZ",
		},
		{
			name:    "zstd level out of range",
			mutate:  func(m map[string]string) { m["ZSTD_LEVEL"] = "23" },
			wantErr: "ZSTD_LEVEL",
		},
		{
			name:    "zstd long out of range",
			mutate:  func(m map[string]string) { m["ZSTD_LONG"] = "5" },
			wantErr: "ZSTD_LONG",
		},
		{
			name:    "min archive bytes invalid",
			mutate:  func(m map[string]string) { m["MIN_ARCHIVE_BYTES"] = "0" },
			wantErr: "MIN_ARCHIVE_BYTES",
		},
		{
			name:    "force upload interval negative",
			mutate:  func(m map[string]string) { m["FORCE_UPLOAD_INTERVAL_DAYS"] = "-1" },
			wantErr: "FORCE_UPLOAD_INTERVAL_DAYS",
		},
		{
			name:    "webhook url invalid scheme",
			mutate:  func(m map[string]string) { m["WEBHOOK_URL"] = "ftp://hooks.example.com/notify" },
			wantErr: "WEBHOOK_URL",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := baseEnv()
			tc.mutate(env)
			_, err := Load(mapLookup(env))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}
