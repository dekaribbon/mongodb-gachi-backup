package notifier

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebhookNotifyFailureSendsJSONPost(t *testing.T) {
	var gotMethod, gotCT string
	var gotEvent FailureEvent

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCT = r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotEvent)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	n := NewWebhook(srv.URL)
	err := n.NotifyFailure(context.Background(), FailureEvent{
		DB:        "growi",
		Error:     "mongodump failed: exit status 1",
		Timestamp: "2026-12-28T04:05:00+09:00",
		Duration:  "1.25s",
	})
	if err != nil {
		t.Fatalf("NotifyFailure failed: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotCT != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotCT)
	}
	if gotEvent.Status != "failed" || gotEvent.DB != "growi" || gotEvent.Duration != "1.25s" {
		t.Errorf("unexpected payload: %+v", gotEvent)
	}
	if !strings.Contains(gotEvent.Message, "growi") || !strings.Contains(gotEvent.Message, "mongodump failed") {
		t.Errorf("unexpected message: %q", gotEvent.Message)
	}
}

func TestWebhookNotifyFailureReturnsErrorOnNon2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	n := NewWebhook(srv.URL)
	if err := n.NotifyFailure(context.Background(), FailureEvent{DB: "growi", Error: "boom"}); err == nil {
		t.Fatal("expected error for HTTP 502")
	}
}

func TestWebhookNotifyFailureStillSendsWhenParentContextCanceled(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	n := NewWebhook(srv.URL)
	if err := n.NotifyFailure(ctx, FailureEvent{DB: "growi", Error: "terminated"}); err != nil {
		t.Fatalf("NotifyFailure failed on canceled ctx: %v", err)
	}
	if !called {
		t.Fatal("webhook was not called")
	}
}
