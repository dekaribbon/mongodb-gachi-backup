package archiver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Result holds metadata for the generated compressed archive.
type Result struct {
	Path   string
	Size   int64
	SHA256 string
}

// TarZstdArchiver creates .tar.zst archives using tar and zstd CLI tools.
type TarZstdArchiver struct {
	TarBinary  string
	ZstdBinary string
	Level      int
	Long       int
	MinBytes   int64
}

// New creates a TarZstdArchiver with the given compression settings.
func New(level, long int, minBytes int64) *TarZstdArchiver {
	return &TarZstdArchiver{
		TarBinary:  "tar",
		ZstdBinary: "zstd",
		Level:      level,
		Long:       long,
		MinBytes:   minBytes,
	}
}

// FormatFilename formats the backup archive filename in the given timezone.
func FormatFilename(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	return fmt.Sprintf("backup-%s.tar.zst", t.In(loc).Format("20060102150405"))
}

// Archive packs srcDir (preserving its base directory name, e.g. "dump/") with tar
// and compresses it with zstd to dstPath. It validates the output size and returns
// its size and SHA-256 digest.
func (a *TarZstdArchiver) Archive(ctx context.Context, srcDir, dstPath string) (*Result, error) {
	info, err := os.Stat(srcDir)
	if err != nil {
		return nil, fmt.Errorf("stat source directory %s: %w", srcDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("source path %s is not a directory", srcDir)
	}

	tarBin := a.TarBinary
	if tarBin == "" {
		tarBin = "tar"
	}
	zstdBin := a.ZstdBinary
	if zstdBin == "" {
		zstdBin = "zstd"
	}

	cleanSrc := filepath.Clean(srcDir)
	parentDir := filepath.Dir(cleanSrc)
	baseName := filepath.Base(cleanSrc)

	tarArgs := []string{"--sort=name", "-cf", "-", "-C", parentDir, baseName}
	zstdArgs := []string{"-" + strconv.Itoa(a.Level)}
	if a.Long > 0 {
		zstdArgs = append(zstdArgs, "--long="+strconv.Itoa(a.Long))
	}
	zstdArgs = append(zstdArgs, "-f", "-o", dstPath)

	tarCmd := exec.CommandContext(ctx, tarBin, tarArgs...)
	zstdCmd := exec.CommandContext(ctx, zstdBin, zstdArgs...)

	var tarStderr, zstdStderr bytes.Buffer
	tarCmd.Stderr = &tarStderr
	zstdCmd.Stderr = &zstdStderr

	pipe, err := tarCmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("create tar stdout pipe: %w", err)
	}
	zstdCmd.Stdin = pipe

	if err := zstdCmd.Start(); err != nil {
		_ = pipe.Close()
		return nil, fmt.Errorf("start zstd: %w", err)
	}
	if err := tarCmd.Start(); err != nil {
		_ = pipe.Close()
		_ = zstdCmd.Process.Kill()
		_ = zstdCmd.Wait()
		return nil, fmt.Errorf("start tar: %w", err)
	}

	tarErr := tarCmd.Wait()
	zstdErr := zstdCmd.Wait()

	if tarErr != nil {
		return nil, fmt.Errorf("tar failed: %w: %s", tarErr, trimStderr(tarStderr.String()))
	}
	if zstdErr != nil {
		return nil, fmt.Errorf("zstd failed: %w: %s", zstdErr, trimStderr(zstdStderr.String()))
	}

	stat, err := os.Stat(dstPath)
	if err != nil {
		return nil, fmt.Errorf("stat archive %s: %w", dstPath, err)
	}
	minBytes := a.MinBytes
	if minBytes < 1 {
		minBytes = 1
	}
	if stat.Size() < minBytes {
		return nil, fmt.Errorf("archive %s is unexpectedly small: %d bytes (minimum %d bytes)", dstPath, stat.Size(), minBytes)
	}

	sum, err := hashFile(dstPath)
	if err != nil {
		return nil, fmt.Errorf("hash archive %s: %w", dstPath, err)
	}

	return &Result{
		Path:   dstPath,
		Size:   stat.Size(),
		SHA256: sum,
	}, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func trimStderr(s string) string {
	s = strings.TrimSpace(s)
	const maxLen = 2000
	if len(s) > maxLen {
		return s[:maxLen] + "...(truncated)"
	}
	return s
}
