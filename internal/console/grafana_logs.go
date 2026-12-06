package console

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

type grafanaLogs struct {
	baseURL    *url.URL
	datasource string
	cluster    string
}

func newGrafanaLogs(origin, datasource, cluster string) (*grafanaLogs, error) {
	if origin == "" && datasource == "" {
		return nil, nil
	}
	base, err := url.Parse(origin)
	if err != nil || base.Scheme != httpsScheme || base.Hostname() == "" || base.User != nil ||
		base.RawQuery != "" || base.Fragment != "" || datasource == "" {
		return nil, fmt.Errorf("configure an HTTPS Grafana URL and Loki datasource together")
	}
	return &grafanaLogs{baseURL: base, datasource: datasource, cluster: cluster}, nil
}

func (g *grafanaLogs) link(namespace string, step action, now time.Time) string {
	if g == nil || step.Job == nil || step.StartedAt == nil {
		return ""
	}
	start := step.StartedAt.Add(-time.Minute)
	end := now
	if step.CompletedAt != nil {
		end = step.CompletedAt.Time
	}
	selector := fmt.Sprintf("{cluster=%q, namespace=%q, kfm_action_job=%q}", g.cluster, namespace, step.Job.Name)
	panes := map[string]any{"kfm": map[string]any{
		"datasource": g.datasource,
		"queries": []map[string]any{{
			"refId": "A", "expr": selector, "queryType": "range",
			"datasource": map[string]string{"type": "loki", "uid": g.datasource},
		}},
		"range": map[string]string{
			"from": strconv.FormatInt(start.UnixMilli(), 10),
			"to":   strconv.FormatInt(end.Add(time.Minute).UnixMilli(), 10),
		},
	}}
	encoded, err := json.Marshal(panes)
	if err != nil {
		return ""
	}
	explore := g.baseURL.JoinPath("explore")
	explore.RawQuery = url.Values{"schemaVersion": {"1"}, "panes": {string(encoded)}}.Encode()
	return explore.String()
}
