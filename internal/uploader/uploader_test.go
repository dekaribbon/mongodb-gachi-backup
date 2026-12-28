package uploader

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestUploadSendsPutOnlyAndStreamsBody(t *testing.T) {
	var mu sync.Mutex
	var methods []string
	var paths []string
	var contentTypes []string
	var body []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		methods = append(methods, r.Method)
		paths = append(paths, r.URL.Path)
		contentTypes = append(contentTypes, r.Header.Get("Content-Type"))
		body = data
		mu.Unlock()
		w.Header().Set("ETag", `"mock-etag"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wantData := []byte("compressed-zstd-payload")
	filePath := filepath.Join(t.TempDir(), "backup.tar.zst")
	if err := os.WriteFile(filePath, wantData, 0o644); err != nil {
		t.Fatal(err)
	}

	u, err := New(context.Background(), Options{
		EndpointURL:     srv.URL,
		Bucket:          "growi-backup",
		Region:          "auto",
		AccessKeyID:     "test-ak",
		SecretAccessKey: "test-sk",
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	if err := u.Upload(context.Background(), "backups/backup.tar.zst", filePath); err != nil {
		t.Fatalf("Upload failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(methods) != 1 || methods[0] != http.MethodPut {
		t.Fatalf("expected single PUT request, got methods=%v paths=%v", methods, paths)
	}
	if paths[0] != "/growi-backup/backups/backup.tar.zst" {
		t.Errorf("path = %q, want /growi-backup/backups/backup.tar.zst", paths[0])
	}
	if contentTypes[0] != "application/zstd" {
		t.Errorf("Content-Type = %q, want application/zstd", contentTypes[0])
	}
	if string(body) != string(wantData) {
		t.Errorf("body mismatch: got %q, want %q", body, wantData)
	}
}

func TestUploadReturnsErrorOnHTTPFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<Error><Code>InternalError</Code><Message>fail</Message></Error>`))
	}))
	defer srv.Close()

	filePath := filepath.Join(t.TempDir(), "backup.tar.zst")
	if err := os.WriteFile(filePath, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	u, err := New(context.Background(), Options{
		EndpointURL:     srv.URL,
		Bucket:          "growi-backup",
		Region:          "auto",
		AccessKeyID:     "test-ak",
		SecretAccessKey: "test-sk",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := u.Upload(context.Background(), "backups/backup.tar.zst", filePath); err == nil {
		t.Fatal("expected error on HTTP 500")
	}
}

func TestUploadKeyWithoutPrefixAndWithNestedPrefix(t *testing.T) {
	cases := []struct {
		key      string
		wantPath string
	}{
		{"backup.tar.zst", "/growi-backup/backup.tar.zst"},
		{"backups/daily/backup.tar.zst", "/growi-backup/backups/daily/backup.tar.zst"},
	}

	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			var gotMethod, gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				w.Header().Set("ETag", `"mock-etag"`)
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			filePath := filepath.Join(t.TempDir(), "backup.tar.zst")
			if err := os.WriteFile(filePath, []byte("payload"), 0o644); err != nil {
				t.Fatal(err)
			}
			u, err := New(context.Background(), Options{
				EndpointURL:     srv.URL,
				Bucket:          "growi-backup",
				Region:          "auto",
				AccessKeyID:     "test-ak",
				SecretAccessKey: "test-sk",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := u.Upload(context.Background(), tc.key, filePath); err != nil {
				t.Fatalf("Upload failed: %v", err)
			}
			if gotMethod != http.MethodPut || gotPath != tc.wantPath {
				t.Errorf("got %s %s, want PUT %s", gotMethod, gotPath, tc.wantPath)
			}
		})
	}
}
