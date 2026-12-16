package console

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	readinessReady      = "Ready"
	readinessNotReady   = "NotReady"
	readinessInterval   = 15 * time.Second
	readinessTimeout    = 3 * time.Second
	readinessMaxAge     = 3 * readinessInterval
	readinessCheckError = "Endpoint check unavailable."
)

type endpointCheckKey struct {
	profile client.ObjectKey
	site    string
}

type endpointSample struct {
	checkedAt time.Time
	hasSlices bool
	hasReady  bool
	failed    bool
}

type EndpointCheck struct {
	Namespace string `json:"namespace"`
	Service   string `json:"service"`
	Imported  bool   `json:"imported,omitempty"`
	Cold      bool   `json:"cold,omitempty"`
}

func ParseReadiness(raw string, profiles map[client.ObjectKey]string, siteIDs map[string]string) (map[client.ObjectKey]map[string]EndpointCheck, error) {
	if raw == "" {
		return nil, nil
	}
	var config map[string]map[string]EndpointCheck
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return nil, fmt.Errorf("decode KFM_CONSOLE_READINESS: %w", err)
	}
	checks := make(map[client.ObjectKey]map[string]EndpointCheck, len(config))
	for path, bySite := range config {
		namespace, name, _ := strings.Cut(path, "/")
		key := client.ObjectKey{Namespace: namespace, Name: name}
		if _, ok := profiles[key]; !ok {
			return nil, fmt.Errorf("KFM_CONSOLE_READINESS profile %q is outside the inventory", path)
		}
		for site, check := range bySite {
			if siteIDs[site] == "" || len(validation.IsDNS1123Label(check.Namespace)) != 0 || len(validation.IsDNS1123Label(check.Service)) != 0 {
				return nil, fmt.Errorf("invalid KFM_CONSOLE_READINESS check for %s at %s", path, site)
			}
		}
		checks[key] = bySite
	}
	return checks, nil
}

// RunReadinessChecks refreshes the console's endpoint observations independently of HTTP requests.
func (s *Server) RunReadinessChecks(ctx context.Context) {
	if len(s.readiness) == 0 {
		return
	}
	for ctx.Err() == nil {
		s.refreshReadiness(ctx)
		timer := time.NewTimer(readinessInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *Server) refreshReadiness(ctx context.Context) {
	for profile, bySite := range s.readiness {
		for site, check := range bySite {
			if ctx.Err() != nil {
				return
			}
			key := endpointCheckKey{profile: profile, site: site}
			checkCtx, cancel := context.WithTimeout(ctx, readinessTimeout)
			sample, err := s.checkEndpoints(checkCtx, site, check)
			cancel()
			if err != nil {
				slog.Debug("check site endpoints", "profile", profile, "site", site, "error", err)
			}
			s.readinessMu.Lock()
			if err != nil {
				sample = s.readinessCache[key]
				sample.failed = true
			}
			s.readinessCache[key] = sample
			s.readinessMu.Unlock()
		}
	}
}

func (s *Server) observeSite(profile client.ObjectKey, site, active, requested string, now time.Time) siteObservation {
	observation := siteObservation{Site: site, ClusterID: s.siteIDs[site], Readiness: "Unknown", Message: "No endpoint check configured."}
	check, ok := s.readiness[profile][site]
	if !ok {
		return observation
	}
	s.readinessMu.RLock()
	sample := s.readinessCache[endpointCheckKey{profile: profile, site: site}]
	s.readinessMu.RUnlock()
	if sample.checkedAt.IsZero() {
		observation.Message = "Waiting for the first endpoint check."
		if sample.failed {
			observation.Message = readinessCheckError
		}
		return observation
	}
	observedAt := metav1.NewTime(sample.checkedAt)
	observation.ObservedAt = &observedAt
	switch {
	case sample.hasReady:
		observation.Readiness, observation.Message = readinessReady, "Kubernetes reports ready endpoints."
	case !sample.hasSlices:
		observation.Readiness, observation.Message = readinessNotReady, "No endpoint slices are published for this site."
	case check.Cold && active != "" && site != active && site != requested:
		observation.Readiness, observation.Message = "Standby", "No ready endpoints. This site is configured to activate on demand."
	default:
		observation.Readiness, observation.Message = readinessNotReady, "No ready endpoints observed."
	}
	observation.Stale = sample.failed || now.Sub(sample.checkedAt) >= readinessMaxAge
	if observation.Stale {
		observation.Message = "The last successful endpoint check is stale."
		if sample.failed {
			observation.Message = "Endpoint check unavailable. Showing the last successful result."
		}
	}
	return observation
}

func (s *Server) checkEndpoints(ctx context.Context, site string, check EndpointCheck) (endpointSample, error) {
	labels := client.MatchingLabels{discoveryv1.LabelServiceName: check.Service}
	if check.Imported {
		labels = client.MatchingLabels{
			"multicluster.kubernetes.io/service-name":   check.Service,
			"multicluster.kubernetes.io/source-cluster": s.siteIDs[site],
		}
	}
	endpoints := &discoveryv1.EndpointSliceList{}
	if err := s.kube.List(ctx, endpoints, client.InNamespace(check.Namespace), labels); err != nil {
		return endpointSample{}, err
	}
	sample := endpointSample{checkedAt: time.Now().UTC(), hasSlices: len(endpoints.Items) > 0}
	for _, slice := range endpoints.Items {
		for _, endpoint := range slice.Endpoints {
			conds := endpoint.Conditions
			if len(endpoint.Addresses) > 0 && conds.Ready != nil && *conds.Ready && (conds.Terminating == nil || !*conds.Terminating) {
				sample.hasReady = true
				return sample, nil
			}
		}
	}
	return sample, nil
}
