package dumper

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
)

// MongoDumper executes mongodump to produce a directory dump.
type MongoDumper struct {
	Binary             string
	URI                string
	DB                 string
	ExcludeCollections []string
}

// New creates a MongoDumper using the standard mongodump binary.
func New(uri, db string, excludeCollections []string) *MongoDumper {
	return &MongoDumper{
		Binary:             "mongodump",
		URI:                uri,
		DB:                 db,
		ExcludeCollections: excludeCollections,
	}
}

// Dump runs mongodump --uri ... --db ... --out <outDir> [--excludeCollection ...].
func (d *MongoDumper) Dump(ctx context.Context, outDir string) error {
	args := d.BuildArgs(outDir)
	bin := d.Binary
	if bin == "" {
		bin = "mongodump"
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	var stderr bytes.Buffer
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := sanitizeOutput(stderr.String(), d.URI)
		if msg == "" {
			msg = sanitizeOutput(stdout.String(), d.URI)
		}
		if msg != "" {
			return fmt.Errorf("mongodump failed: %w: %s", err, msg)
		}
		return fmt.Errorf("mongodump failed: %w", err)
	}
	return nil
}

// BuildArgs constructs the command-line arguments passed to mongodump.
func (d *MongoDumper) BuildArgs(outDir string) []string {
	args := []string{
		"--uri", d.URI,
		"--db", d.DB,
		"--out", outDir,
	}
	for _, col := range d.ExcludeCollections {
		args = append(args, "--excludeCollection", col)
	}
	return args
}

func sanitizeOutput(out, rawURI string) string {
	s := strings.TrimSpace(out)
	if s == "" {
		return ""
	}
	if rawURI != "" {
		s = strings.ReplaceAll(s, rawURI, RedactURI(rawURI))
		if u, err := url.Parse(rawURI); err == nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				s = strings.ReplaceAll(s, pass, "***")
			}
		}
	}
	const maxLen = 2000
	if len(s) > maxLen {
		s = s[:maxLen] + "...(truncated)"
	}
	return s
}

// RedactURI masks any password embedded in a MongoDB URI.
func RedactURI(rawURI string) string {
	u, err := url.Parse(rawURI)
	if err != nil {
		return "<invalid-uri>"
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			u.User = url.UserPassword(u.User.Username(), "***")
		}
	}
	return u.String()
}
