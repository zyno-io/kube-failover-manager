package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	worker "github.com/zyno-io/k8s-failover-manager/internal/workerautoscaler"
)

type slackNotifier struct {
	channel, tokenFile, endpoint string
	client                       *http.Client
	events                       chan worker.ScaleEvent
}

func newSlackNotifier(channel, tokenFile string) *slackNotifier {
	return &slackNotifier{
		channel: channel, tokenFile: tokenFile, endpoint: "https://slack.com/api/chat.postMessage",
		client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		events: make(chan worker.ScaleEvent, 64),
	}
}

func (*slackNotifier) NeedLeaderElection() bool { return true }

func (n *slackNotifier) Start(ctx context.Context) error {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return nil
		case event := <-n.events:
			delay, err := n.post(ctx, event)
			if err != nil && ctx.Err() == nil {
				slog.Warn("Worker scale notification failed", "worker", event.Worker, "direction", event.Direction, "error", err)
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
		}
	}
	return nil
}

func (n *slackNotifier) post(ctx context.Context, event worker.ScaleEvent) (time.Duration, error) {
	token, err := os.ReadFile(n.tokenFile)
	if err != nil || strings.TrimSpace(string(token)) == "" {
		return time.Second, errors.New("missing Slack bot token")
	}
	payload := struct {
		Channel     string `json:"channel"`
		Text        string `json:"text"`
		Markdown    bool   `json:"mrkdwn"`
		UnfurlLinks bool   `json:"unfurl_links"`
		UnfurlMedia bool   `json:"unfurl_media"`
	}{
		Channel: n.channel,
		Text: fmt.Sprintf("KFM scale %s completed in %s, pool %s, worker %s",
			event.Direction, event.Cluster, event.Pool, event.Worker),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return time.Second, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.endpoint, bytes.NewReader(body))
	if err != nil {
		return time.Second, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	response, err := n.client.Do(req)
	if err != nil {
		return time.Second, errors.New("sending Slack HTTP request failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusTooManyRequests {
		seconds, _ := strconv.ParseUint(response.Header.Get("Retry-After"), 10, 32)
		return max(time.Second, time.Duration(seconds)*time.Second), errors.New("reached Slack rate limit")
	}
	if response.StatusCode != http.StatusOK {
		return time.Second, fmt.Errorf("received Slack HTTP %d", response.StatusCode)
	}
	var result struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&result); err != nil {
		return time.Second, errors.New("invalid response from Slack")
	}
	if !result.OK {
		return time.Second, fmt.Errorf("message rejected by Slack: %s", result.Error)
	}
	return time.Second, nil
}
