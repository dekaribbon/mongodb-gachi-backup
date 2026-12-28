//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mongodb-gachi-backup/internal/hasher"
	"mongodb-gachi-backup/internal/state"
)

type recordedReq struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// fakeS3Container runs a tiny S3 recording server inside Docker so it shares
// the Docker network namespace with mongo:8.2 and the backup container even
// when Docker runs inside a VM (e.g. Docker Desktop / DinD).
type fakeS3Container struct {
	name     string
	endpoint string
	dataDir  string
}

const fakeS3Source = `package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

type rec struct {
	Method string ` + "`json:\"method\"`" + `
	Path   string ` + "`json:\"path\"`" + `
}

func main() {
	dataDir := os.Args[1]
	addr := os.Args[2]
	var mu sync.Mutex
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()

		f, err := os.OpenFile(filepath.Join(dataDir, "requests.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			b, _ := json.Marshal(rec{Method: r.Method, Path: r.URL.Path})
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}

		if _, err := os.Stat(filepath.Join(dataDir, "fail")); err == nil {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("<Error><Code>InternalError</Code><Message>injected failure</Message></Error>"))
			return
		}
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		objPath := filepath.Join(dataDir, "objects", filepath.FromSlash(r.URL.Path))
		if err := os.MkdirAll(filepath.Dir(objPath), 0o755); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err := os.WriteFile(objPath, body, 0o644); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		sum := sha256.Sum256(body)
		w.Header().Set("ETag", fmt.Sprintf("\"%s\"", hex.EncodeToString(sum[:8])))
		w.WriteHeader(http.StatusOK)
	})
	if err := http.ListenAndServe(addr, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`

func startFakeS3Container(t *testing.T, tmpBase, dockerNet string, useHostNet bool) *fakeS3Container {
	t.Helper()
	binDir := filepath.Join(tmpBase, "fakes3-build")
	dataDir := filepath.Join(tmpBase, "fakes3-data")
	for _, d := range []string{binDir, filepath.Join(dataDir, "objects")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	srcPath := filepath.Join(binDir, "main.go")
	binPath := filepath.Join(binDir, "fakes3")
	if err := os.WriteFile(srcPath, []byte(fakeS3Source), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", binPath, srcPath)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakes3: %v\n%s", err, out)
	}

	name := fmt.Sprintf("mgb-test-s3-%d", time.Now().UnixNano())
	addr := "127.0.0.1:19443"
	mustRun(t, "docker", "run", "-d", "--rm",
		"--name", name,
		"--network", dockerNetworkOrHost(useHostNet, dockerNet),
		"--user", hostUserSpec(),
		"-v", binPath+":/fakes3:ro",
		"-v", dataDir+":/data",
		"--entrypoint", "/fakes3",
		os.Getenv("BACKUP_IMAGE"),
		"/data", addr,
	)
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", name).Run()
	})
	time.Sleep(300 * time.Millisecond)

	return &fakeS3Container{
		name:     name,
		endpoint: "http://" + addr,
		dataDir:  dataDir,
	}
}

func (f *fakeS3Container) resetReqs(t *testing.T) {
	t.Helper()
	_ = os.Remove(filepath.Join(f.dataDir, "requests.jsonl"))
}

func (f *fakeS3Container) getReqs(t *testing.T) []recordedReq {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dataDir, "requests.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read requests.jsonl: %v", err)
	}
	var out []recordedReq
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var r recordedReq
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("parse request line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func (f *fakeS3Container) setFail(t *testing.T, fail bool) {
	t.Helper()
	p := filepath.Join(f.dataDir, "fail")
	if fail {
		if err := os.WriteFile(p, []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	_ = os.Remove(p)
}

func (f *fakeS3Container) getObject(path string) ([]byte, bool) {
	data, err := os.ReadFile(filepath.Join(f.dataDir, "objects", filepath.FromSlash(path)))
	if err != nil {
		return nil, false
	}
	return data, true
}

func hostUserSpec() string {
	return fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
}

func mustRun(t *testing.T, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %v failed: %v\nstdout: %s\nstderr: %s", name, args, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func mongoshEval(t *testing.T, container, port, js string) string {
	t.Helper()
	return mustRun(t, "docker", "exec", container, "mongosh", "--port", port, "--quiet", "--eval", js)
}

func TestIntegrationEndToEnd(t *testing.T) {
	image := os.Getenv("BACKUP_IMAGE")
	if image == "" {
		image = "mongodb-gachi-backup:test"
	}
	mongoContainer := os.Getenv("MONGO_CONTAINER")
	if mongoContainer == "" {
		t.Skip("MONGO_CONTAINER not set; run via integration test command")
	}
	mongoURI := os.Getenv("MONGO_URI")
	if mongoURI == "" {
		t.Skip("MONGO_URI not set; run via integration test command")
	}
	if u, err := url.Parse(mongoURI); err != nil || !strings.Contains(u.RawQuery, "&") {
		t.Logf("note: MONGO_URI=%q (consider passing multiple '&'-separated query params)", mongoURI)
	}
	mongoPort := os.Getenv("MONGO_PORT")
	if mongoPort == "" {
		mongoPort = "27017"
	}
	dockerNet := os.Getenv("DOCKER_NETWORK")
	useHostNet := dockerNet == ""

	// 1. Missing env vars exits non-zero with clear error.
	{
		args := []string{"run", "--rm", image}
		cmd := exec.Command("docker", args...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatal("expected non-zero exit when no env vars are provided")
		}
		if !strings.Contains(string(out), "MONGODB_URI is required") {
			t.Fatalf("expected missing MONGODB_URI error, got: %s", out)
		}
	}

	// Prepare clean test DB with UTF-8 content, binary GridFS-like chunk, and excluded sessions collection.
	mongoshEval(t, mongoContainer, mongoPort, `
		const db = db.getSiblingDB("growi");
		db.dropDatabase();
		db.pages.insertOne({ _id: "page1", path: "/テストページ", body: "初回データ\n".repeat(50) });
		db["attachmentFiles.chunks"].insertOne({ _id: "chunk1", n: 0, data: BinData(0, "Z3Jvd2ktYmluYXJ5LWF0dGFjaG1lbnQtZGF0YQ==") });
		db.sessions.insertOne({ _id: "sess1", touchedAt: new Date("2026-01-01T00:00:00Z") });
	`)

	// 2. Verify mongodump --out determinism on unchanged mongo:8.2 ReplicaSet (PLAN.md 4.2).
	tmpBase := t.TempDir()
	dump1 := filepath.Join(tmpBase, "dump1")
	dump2 := filepath.Join(tmpBase, "dump2")
	for _, d := range []string{dump1, dump2} {
		mustRun(t, "docker", "run", "--rm",
			"--network", dockerNetworkOrHost(useHostNet, dockerNet),
			"--user", hostUserSpec(),
			"--entrypoint", "mongodump",
			"-v", tmpBase+":"+tmpBase,
			image,
			"--uri", mongoURI,
			"--db", "growi",
			"--excludeCollection", "sessions",
			"--out", d,
		)
	}
	h1, err := hasher.HashDir(dump1)
	if err != nil {
		t.Fatalf("HashDir(dump1): %v", err)
	}
	h2, err := hasher.HashDir(dump2)
	if err != nil {
		t.Fatalf("HashDir(dump2): %v", err)
	}
	if h1.SHA256 != h2.SHA256 {
		t.Fatalf("mongodump --out hash is not deterministic across identical runs: %s vs %s", h1.SHA256, h2.SHA256)
	}
	t.Logf("determinism verified: sha256=%s files=%d bytes=%d", h1.SHA256, h1.FileCount, h1.TotalBytes)

	// Start fake S3 recording server inside Docker network namespace.
	s3 := startFakeS3Container(t, tmpBase, dockerNet, useHostNet)

	stateDir := filepath.Join(tmpBase, "state")
	workDir := filepath.Join(tmpBase, "work")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runBackup := func(uriOverride string) (string, error) {
		uri := mongoURI
		if uriOverride != "" {
			uri = uriOverride
		}
		args := []string{
			"run", "--rm",
			"--network", dockerNetworkOrHost(useHostNet, dockerNet),
			"--user", hostUserSpec(),
			"-v", stateDir + ":/state",
			"-v", workDir + ":/work",
			"-e", "MONGODB_URI=" + uri,
			"-e", "MONGODB_DB=growi",
			"-e", "MONGODB_EXCLUDE_COLLECTIONS=sessions",
			"-e", "R2_ENDPOINT_URL=" + s3.endpoint,
			"-e", "R2_BUCKET=growi-backup",
			"-e", "R2_PREFIX=backups/",
			"-e", "R2_ACCESS_KEY_ID=test-ak",
			"-e", "R2_SECRET_ACCESS_KEY=test-sk",
			"-e", "ZSTD_LEVEL=19",
			"-e", "ZSTD_LONG=27",
			"-e", "TZ=Asia/Tokyo",
			image,
		}
		cmd := exec.Command("docker", args...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	assertWorkClean := func(step string) {
		t.Helper()
		entries, err := os.ReadDir(workDir)
		if err != nil {
			t.Fatalf("%s: ReadDir(workDir): %v", step, err)
		}
		if len(entries) != 0 {
			t.Fatalf("%s: workDir not empty: %v", step, entries)
		}
	}

	// 3. First backup with URI containing '&' and multiple query params uploads via single PUT.
	s3.resetReqs(t)
	out, err := runBackup("")
	if err != nil {
		t.Fatalf("run 1 failed: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "backup uploaded") {
		t.Fatalf("run 1 expected 'backup uploaded', got: %s", out)
	}
	reqs := s3.getReqs(t)
	if len(reqs) != 1 || reqs[0].Method != "PUT" {
		t.Fatalf("run 1 expected single PUT, got %d reqs: %+v", len(reqs), reqs)
	}
	if !strings.HasPrefix(reqs[0].Path, "/growi-backup/backups/backup-") || !strings.HasSuffix(reqs[0].Path, ".tar.zst") {
		t.Fatalf("unexpected object path: %s", reqs[0].Path)
	}
	st1, err := state.Load(filepath.Join(stateDir, "state.json"))
	if err != nil || st1 == nil {
		t.Fatalf("run 1 state load failed: st=%+v err=%v", st1, err)
	}
	assertWorkClean("run 1")

	// 4. Second backup with no changes skips with ZERO S3 requests.
	time.Sleep(1100 * time.Millisecond)
	s3.resetReqs(t)
	out, err = runBackup("")
	if err != nil {
		t.Fatalf("run 2 failed: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "backup skipped: no changes detected") {
		t.Fatalf("run 2 expected skip log, got: %s", out)
	}
	if got := s3.getReqs(t); len(got) != 0 {
		t.Fatalf("run 2 expected 0 S3 requests on skip, got %d", len(got))
	}
	assertWorkClean("run 2")

	// 5. Modify ONLY excluded collection 'sessions' -> still skips with ZERO S3 requests.
	mongoshEval(t, mongoContainer, mongoPort, `
		db.getSiblingDB("growi").sessions.insertOne({ _id: "sess2", touchedAt: new Date() });
	`)
	s3.resetReqs(t)
	out, err = runBackup("")
	if err != nil {
		t.Fatalf("run 3 (excluded change) failed: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "backup skipped: no changes detected") {
		t.Fatalf("run 3 expected skip log, got: %s", out)
	}
	if got := s3.getReqs(t); len(got) != 0 {
		t.Fatalf("run 3 expected 0 S3 requests, got %d", len(got))
	}
	assertWorkClean("run 3")

	// 6. Modify included collection 'pages' -> uploads new backup and updates state.
	mongoshEval(t, mongoContainer, mongoPort, `
		db.getSiblingDB("growi").pages.insertOne({ _id: "page2", path: "/更新ページ", body: "差分ありデータ" });
	`)
	time.Sleep(1100 * time.Millisecond)
	s3.resetReqs(t)
	out, err = runBackup("")
	if err != nil {
		t.Fatalf("run 4 (real change) failed: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "backup uploaded") {
		t.Fatalf("run 4 expected upload log, got: %s", out)
	}
	reqs4 := s3.getReqs(t)
	if len(reqs4) != 1 || reqs4[0].Method != "PUT" {
		t.Fatalf("run 4 expected single PUT, got %d reqs", len(reqs4))
	}
	st4, err := state.Load(filepath.Join(stateDir, "state.json"))
	if err != nil || st4 == nil {
		t.Fatalf("run 4 state load failed: st=%+v err=%v", st4, err)
	}
	if st4.ContentHash == st1.ContentHash || st4.LastUploadedKey == st1.LastUploadedKey {
		t.Fatalf("run 4 state did not advance: st1=%+v st4=%+v", st1, st4)
	}
	assertWorkClean("run 4")

	// 7. Inject S3 failure after DB change -> fails non-zero and preserves st4.
	mongoshEval(t, mongoContainer, mongoPort, `
		db.getSiblingDB("growi").pages.insertOne({ _id: "page3", path: "/失敗テスト", body: "アップロード失敗時" });
	`)
	s3.setFail(t, true)
	s3.resetReqs(t)
	out, err = runBackup("")
	s3.setFail(t, false)
	if err == nil {
		t.Fatalf("run 5 expected failure on S3 500, got success: %s", out)
	}
	st5, err := state.Load(filepath.Join(stateDir, "state.json"))
	if err != nil || st5 == nil {
		t.Fatalf("run 5 state load failed: st=%+v err=%v", st5, err)
	}
	if st5.ContentHash != st4.ContentHash || st5.LastUploadedKey != st4.LastUploadedKey {
		t.Fatalf("run 5 state mutated on upload failure: want %+v, got %+v", st4, st5)
	}
	assertWorkClean("run 5")

	// 8. Inject mongodump failure -> fails non-zero and preserves st4.
	out, err = runBackup("mongodb://127.0.0.1:1/?serverSelectionTimeoutMS=1000")
	if err == nil {
		t.Fatalf("run 6 expected failure on unreachable MongoDB, got success: %s", out)
	}
	st6, err := state.Load(filepath.Join(stateDir, "state.json"))
	if err != nil || st6 == nil {
		t.Fatalf("run 6 state load failed: st=%+v err=%v", st6, err)
	}
	if st6.ContentHash != st4.ContentHash || st6.LastUploadedKey != st4.LastUploadedKey {
		t.Fatalf("run 6 state mutated on dump failure: want %+v, got %+v", st4, st6)
	}
	assertWorkClean("run 6")

	// 9. Restore archive from run 4 using standard tools (zstd | tar + mongorestore) and verify.
	archiveKey := "/growi-backup/" + st4.LastUploadedKey
	archiveBytes, ok := s3.getObject(archiveKey)
	if !ok {
		t.Fatalf("archive object %s not found in fake S3", archiveKey)
	}
	archiveFile := filepath.Join(tmpBase, "restore.tar.zst")
	if err := os.WriteFile(archiveFile, archiveBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	extractDir := filepath.Join(tmpBase, "extracted")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "sh", "-c", `zstd -dc "$1" | tar -xf - -C "$2"`, "_", archiveFile, extractDir)

	mongoshEval(t, mongoContainer, mongoPort, `db.getSiblingDB("growi").dropDatabase()`)

	mustRun(t, "docker", "run", "--rm",
		"--network", dockerNetworkOrHost(useHostNet, dockerNet),
		"--user", hostUserSpec(),
		"--entrypoint", "mongorestore",
		"-v", extractDir+":"+extractDir,
		image,
		"--uri", mongoURI,
		"--drop",
		"--db", "growi",
		filepath.Join(extractDir, "dump", "growi"),
	)

	jsonOut := mongoshEval(t, mongoContainer, mongoPort, `
		const db = db.getSiblingDB("growi");
		JSON.stringify({
			collections: db.getCollectionNames().sort(),
			pages: db.pages.find().sort({ _id: 1 }).toArray(),
			chunkDataBase64: db["attachmentFiles.chunks"].findOne({ _id: "chunk1" }).data.toString("base64"),
		});
	`)
	var restored struct {
		Collections []string `json:"collections"`
		Pages       []struct {
			ID   string `json:"_id"`
			Path string `json:"path"`
			Body string `json:"body"`
		} `json:"pages"`
		ChunkDataBase64 string `json:"chunkDataBase64"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonOut)), &restored); err != nil {
		t.Fatalf("parse restored json %q: %v", jsonOut, err)
	}

	if len(restored.Collections) != 2 || restored.Collections[0] != "attachmentFiles.chunks" || restored.Collections[1] != "pages" {
		t.Fatalf("unexpected restored collections (sessions must be excluded): %v", restored.Collections)
	}
	if len(restored.Pages) != 2 || restored.Pages[0].ID != "page1" || restored.Pages[1].ID != "page2" || restored.Pages[1].Path != "/更新ページ" {
		t.Fatalf("unexpected restored pages: %+v", restored.Pages)
	}
	if restored.ChunkDataBase64 != "Z3Jvd2ktYmluYXJ5LWF0dGFjaG1lbnQtZGF0YQ==" {
		t.Fatalf("binary attachment chunk mismatch: %q", restored.ChunkDataBase64)
	}
}

func dockerNetworkOrHost(useHost bool, net string) string {
	if useHost {
		return "host"
	}
	return net
}
