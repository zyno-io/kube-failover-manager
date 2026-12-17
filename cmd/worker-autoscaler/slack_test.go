package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	worker "github.com/zyno-io/k8s-failover-manager/internal/workerautoscaler"
)

func TestSlackScaleNotification(t *testing.T) {
	event := worker.ScaleEvent{Cluster: "atl-edge", Pool: "edge-8g", Worker: "kfm-edge-worker", Direction: "down"}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		delay  time.Duration
		err    string
	}{
		{"posted", http.StatusOK, `{"ok":true}`, time.Second, ""},
		{"rejected", http.StatusOK, `{"ok":false,"error":"channel_not_found"}`, time.Second, "channel_not_found"},
		{"rate limited", http.StatusTooManyRequests, "", 7 * time.Second, "rate limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/api/chat.postMessage" ||
					req.Header.Get("Authorization") != "Bearer test-token" || req.Header.Get("Content-Type") != "application/json" {
					t.Error("expected a Slack POST with JSON and bot authorization")
				}
				var payload struct {
					Channel string `json:"channel"`
					Text    string `json:"text"`
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload.Channel != "C12345678" ||
					payload.Text != "KFM scale down completed in atl-edge, pool edge-8g, worker kfm-edge-worker" {
					t.Errorf("unexpected Slack message: %+v, %v", payload, err)
				}
				if tc.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "7")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			tokenFile := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(tokenFile, []byte("test-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			notifier := newSlackNotifier("C12345678", tokenFile)
			notifier.endpoint = server.URL + "/api/chat.postMessage"
			delay, err := notifier.post(t.Context(), event)
			if delay != tc.delay || (err == nil) != (tc.err == "") || (err != nil && !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("unexpected delay or error: %v, %v", delay, err)
			}
		})
	}
}
