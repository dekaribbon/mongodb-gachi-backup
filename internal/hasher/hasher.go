package hasher

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// Result contains the deterministic hash and statistics of a dump directory.
type Result struct {
	SHA256     string
	FileCount  int
	TotalBytes int64
}

// HashDir computes a deterministic SHA-256 digest over all regular files inside rootDir.
// Only relative file paths (slash-separated, lexicographically sorted), file sizes,
// and file contents are fed into the hash; filesystem metadata such as timestamps,
// ownership, and permissions are ignored.
func HashDir(rootDir string) (*Result, error) {
	info, err := os.Stat(rootDir)
	if err != nil {
		return nil, fmt.Errorf("stat dump directory %s: %w", rootDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("dump path %s is not a directory", rootDir)
	}

	type entry struct {
		relPath string
		absPath string
	}

	var entries []entry
	err = filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("unexpected symlink in dump directory: %s", path)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected non-regular file in dump directory: %s", path)
		}
		rel, err := filepath.Rel(rootDir, path)
		if err != nil {
			return err
		}
		entries = append(entries, entry{
			relPath: filepath.ToSlash(rel),
			absPath: path,
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk dump directory %s: %w", rootDir, err)
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].relPath < entries[j].relPath
	})

	h := sha256.New()
	var lenBuf [8]byte
	var totalBytes int64

	for _, e := range entries {
		f, err := os.Open(e.absPath)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", e.relPath, err)
		}
		fi, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("stat %s: %w", e.relPath, err)
		}

		// Length-prefix path and content so boundary shifts cannot collide.
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(e.relPath)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(e.relPath))

		binary.BigEndian.PutUint64(lenBuf[:], uint64(fi.Size()))
		_, _ = h.Write(lenBuf[:])

		written, err := io.Copy(h, f)
		closeErr := f.Close()
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", e.relPath, err)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close %s: %w", e.relPath, closeErr)
		}
		if written != fi.Size() {
			return nil, fmt.Errorf("file size changed while hashing %s: expected %d, read %d", e.relPath, fi.Size(), written)
		}
		totalBytes += written
	}

	return &Result{
		SHA256:     hex.EncodeToString(h.Sum(nil)),
		FileCount:  len(entries),
		TotalBytes: totalBytes,
	}, nil
}
