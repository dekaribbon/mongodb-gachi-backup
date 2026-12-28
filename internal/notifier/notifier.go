package notifier

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const DefaultTimeout = 10 * time.Second

// FailureEvent describes a failed backup run sent to the webhook endpoint.
type FailureEvent struct {
	Status    string `json:"status"`
	DB        string `json:"db"`
	Error     string `json:"error"`
	Message   string `json:"message"`
	Timestamp string `json:"timestamp"`
	Duration  string `json:"duration"`
}

// WebhookNotifier sends failure notifications via HTTP POST with a JSON body.
type WebhookNotifier struct {
	URL    string
	Client *http.Client
}

// NewWebhook creates a WebhookNotifier targeting rawURL.
func NewWebhook(rawURL string) *WebhookNotifier {
	return &WebhookNotifier{
		URL: rawURL,
		Client: &http.Client{
			Timeout: DefaultTimeout,
		},
	}
}

// NotifyFailure sends a JSON POST request describing event.
func (n *WebhookNotifier) NotifyFailure(ctx context.Context, event FailureEvent) error {
	if event.Status == "" {
		event.Status = "failed"
	}
	if event.Message == "" {
		event.Message = fmt.Sprintf("mongodb-gachi-backup failed for db=%s: %s", event.DB, event.Error)
	}

	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal webhook payload: %w", err)
	}

	client := n.Client
	if client == nil {
		client = &http.Client{Timeout: DefaultTimeout}
	}

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, n.URL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send webhook notification: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned non-2xx status: %d", resp.StatusCode)
	}
	return nil
}
