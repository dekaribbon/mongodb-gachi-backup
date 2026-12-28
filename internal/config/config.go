package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultStateDir        = "/state"
	DefaultWorkDir         = "/work"
	DefaultTZ              = "Asia/Tokyo"
	DefaultZstdLevel       = 19
	DefaultZstdLong        = 27
	DefaultR2Region        = "auto"
	DefaultMinArchiveBytes = int64(32)
)

// Config holds all validated runtime configuration.
type Config struct {
	MongoDBURI                string
	MongoDBDB                 string
	MongoDBExcludeCollections []string

	R2EndpointURL     string
	R2Bucket          string
	R2Prefix          string
	R2Region          string
	R2AccessKeyID     string
	R2SecretAccessKey string

	StateDir        string
	WorkDir         string
	TZ              string
	Location        *time.Location
	ZstdLevel       int
	ZstdLong        int
	MinArchiveBytes int64

	ForceUploadIntervalDays int
	WebhookURL              string
}

// LoadFromEnv loads and validates configuration from environment variables.
func LoadFromEnv() (*Config, error) {
	return Load(os.LookupEnv)
}

// Load loads and validates configuration using the provided lookup function.
func Load(lookup func(string) (string, bool)) (*Config, error) {
	get := func(key string) string {
		v, _ := lookup(key)
		return strings.TrimSpace(v)
	}
	getDefault := func(key, def string) string {
		v := get(key)
		if v == "" {
			return def
		}
		return v
	}

	var errs []string

	mongoURI := get("MONGODB_URI")
	if mongoURI == "" {
		errs = append(errs, "MONGODB_URI is required")
	} else {
		u, err := url.Parse(mongoURI)
		if err != nil || (u.Scheme != "mongodb" && u.Scheme != "mongodb+srv") || u.Host == "" {
			errs = append(errs, "MONGODB_URI must be a valid mongodb:// or mongodb+srv:// URI")
		}
	}

	mongoDB := get("MONGODB_DB")
	if mongoDB == "" {
		errs = append(errs, "MONGODB_DB is required")
	} else if strings.ContainsAny(mongoDB, "/\\ \t\r\n") {
		errs = append(errs, "MONGODB_DB must not contain whitespace or path separators")
	}

	excludeCols := parseCSV(get("MONGODB_EXCLUDE_COLLECTIONS"))
	for _, col := range excludeCols {
		if strings.ContainsAny(col, " \t\r\n") {
			errs = append(errs, fmt.Sprintf("MONGODB_EXCLUDE_COLLECTIONS contains invalid collection name %q", col))
		}
	}

	r2Endpoint := get("R2_ENDPOINT_URL")
	if r2Endpoint == "" {
		errs = append(errs, "R2_ENDPOINT_URL is required")
	} else {
		u, err := url.Parse(r2Endpoint)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, "R2_ENDPOINT_URL must be a valid http(s):// URL")
		}
	}

	r2Bucket := get("R2_BUCKET")
	if r2Bucket == "" {
		errs = append(errs, "R2_BUCKET is required")
	} else if strings.ContainsAny(r2Bucket, "/\\ \t\r\n") {
		errs = append(errs, "R2_BUCKET must not contain whitespace or path separators")
	}

	r2Prefix := strings.Trim(get("R2_PREFIX"), "/")
	r2Region := getDefault("R2_REGION", DefaultR2Region)

	r2AccessKeyID := get("R2_ACCESS_KEY_ID")
	if r2AccessKeyID == "" {
		errs = append(errs, "R2_ACCESS_KEY_ID is required")
	}

	r2SecretAccessKey := get("R2_SECRET_ACCESS_KEY")
	if r2SecretAccessKey == "" {
		errs = append(errs, "R2_SECRET_ACCESS_KEY is required")
	}

	stateDir := getDefault("STATE_DIR", DefaultStateDir)
	workDir := getDefault("WORK_DIR", DefaultWorkDir)

	tz := getDefault("TZ", DefaultTZ)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		errs = append(errs, fmt.Sprintf("TZ %q is invalid: %v", tz, err))
	}

	zstdLevel := DefaultZstdLevel
	if raw := get("ZSTD_LEVEL"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 22 {
			errs = append(errs, fmt.Sprintf("ZSTD_LEVEL %q must be an integer between 1 and 22", raw))
		} else {
			zstdLevel = n
		}
	}

	zstdLong := DefaultZstdLong
	if raw := get("ZSTD_LONG"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || (n != 0 && (n < 10 || n > 31)) {
			errs = append(errs, fmt.Sprintf("ZSTD_LONG %q must be 0 or an integer between 10 and 31", raw))
		} else {
			zstdLong = n
		}
	}

	minArchiveBytes := DefaultMinArchiveBytes
	if raw := get("MIN_ARCHIVE_BYTES"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Sprintf("MIN_ARCHIVE_BYTES %q must be a positive integer", raw))
		} else {
			minArchiveBytes = n
		}
	}

	forceUploadIntervalDays := 0
	if raw := get("FORCE_UPLOAD_INTERVAL_DAYS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			errs = append(errs, fmt.Sprintf("FORCE_UPLOAD_INTERVAL_DAYS %q must be a non-negative integer", raw))
		} else {
			forceUploadIntervalDays = n
		}
	}

	webhookURL := get("WEBHOOK_URL")
	if webhookURL != "" {
		u, err := url.Parse(webhookURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, "WEBHOOK_URL must be a valid http(s):// URL")
		}
	}

	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n- %s", strings.Join(errs, "\n- "))
	}

	return &Config{
		MongoDBURI:                mongoURI,
		MongoDBDB:                 mongoDB,
		MongoDBExcludeCollections: excludeCols,
		R2EndpointURL:             r2Endpoint,
		R2Bucket:                  r2Bucket,
		R2Prefix:                  r2Prefix,
		R2Region:                  r2Region,
		R2AccessKeyID:             r2AccessKeyID,
		R2SecretAccessKey:         r2SecretAccessKey,
		StateDir:                  filepath.Clean(stateDir),
		WorkDir:                   filepath.Clean(workDir),
		TZ:                        tz,
		Location:                  loc,
		ZstdLevel:                 zstdLevel,
		ZstdLong:                  zstdLong,
		MinArchiveBytes:           minArchiveBytes,
		ForceUploadIntervalDays:   forceUploadIntervalDays,
		WebhookURL:                webhookURL,
	}, nil
}

// ForceUploadInterval returns ForceUploadIntervalDays as a time.Duration (0 if disabled).
func (c *Config) ForceUploadInterval() time.Duration {
	if c.ForceUploadIntervalDays <= 0 {
		return 0
	}
	return time.Duration(c.ForceUploadIntervalDays) * 24 * time.Hour
}

// DumpOptions returns the canonical mongodump option list stored in state.json.
// Connection credentials (MONGODB_URI) are intentionally excluded.
func (c *Config) DumpOptions() []string {
	opts := []string{"--db", c.MongoDBDB}
	for _, col := range c.MongoDBExcludeCollections {
		opts = append(opts, "--excludeCollection", col)
	}
	return opts
}

// StateFilePath returns the path to state.json inside StateDir.
func (c *Config) StateFilePath() string {
	return filepath.Join(c.StateDir, "state.json")
}

// LockFilePath returns the path to the exclusive lock file inside StateDir.
func (c *Config) LockFilePath() string {
	return filepath.Join(c.StateDir, "mongodb-gachi-backup.lock")
}

// ObjectKey joins R2Prefix and filename with a single slash.
func (c *Config) ObjectKey(filename string) string {
	if c.R2Prefix == "" {
		return filename
	}
	return c.R2Prefix + "/" + filename
}

// parseCSV splits a comma-separated list, trims entries, removes empties and duplicates, and sorts them.
func parseCSV(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		v := strings.TrimSpace(p)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	slices.Sort(out)
	if len(out) == 0 {
		return nil
	}
	return out
}
