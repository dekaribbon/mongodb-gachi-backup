package dumper

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildArgs(t *testing.T) {
	d := New("mongodb://mongo:27017/?replicaSet=rs0", "growi", []string{"logs", "sessions"})
	got := d.BuildArgs("/work/tmp/dump")
	want := []string{
		"--uri", "mongodb://mongo:27017/?replicaSet=rs0",
		"--db", "growi",
		"--out", "/work/tmp/dump",
		"--excludeCollection", "logs",
		"--excludeCollection", "sessions",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("BuildArgs = %v, want %v", got, want)
	}
}

func TestBuildArgsPreservesAmpersandAndQueryParams(t *testing.T) {
	uri := "mongodb://user:p%40ss@mongo:27017/growi?ssl=false&authSource=admin&replicaSet=rs0"
	d := New(uri, "growi", nil)
	got := d.BuildArgs("/work/tmp/dump")
	want := []string{
		"--uri", uri,
		"--db", "growi",
		"--out", "/work/tmp/dump",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("BuildArgs = %v, want %v", got, want)
	}
}

func TestRedactURIAndSanitize(t *testing.T) {
	raw := "mongodb://user:supersecret@mongo:27017/growi"
	redacted := RedactURI(raw)
	if strings.Contains(redacted, "supersecret") {
		t.Fatalf("password leaked in RedactURI: %s", redacted)
	}
	sanitized := sanitizeOutput("error connecting to "+raw+" with pass supersecret", raw)
	if strings.Contains(sanitized, "supersecret") {
		t.Fatalf("password leaked in sanitizeOutput: %s", sanitized)
	}
}
