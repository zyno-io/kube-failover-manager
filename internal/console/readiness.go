package console

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

const readinessNotReady = "NotReady"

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

func (s *Server) observeSite(ctx context.Context, fs *failover.FailoverService, site, active, requested string) siteObservation {
	observation := siteObservation{Site: site, ClusterID: s.siteIDs[site], Readiness: "Unknown", Message: "No endpoint check configured."}
	check, ok := s.readiness[client.ObjectKeyFromObject(fs)][site]
	if !ok {
		return observation
	}
	labels := client.MatchingLabels{discoveryv1.LabelServiceName: check.Service}
	if check.Imported {
		labels = client.MatchingLabels{
			"multicluster.kubernetes.io/service-name":   check.Service,
			"multicluster.kubernetes.io/source-cluster": observation.ClusterID,
		}
	}
	endpoints := &discoveryv1.EndpointSliceList{}
	if err := s.kube.List(ctx, endpoints, client.InNamespace(check.Namespace), labels); err != nil {
		observation.Message = "Endpoint check unavailable."
		return observation
	}
	now := metav1.Now()
	observation.ObservedAt = &now
	if len(endpoints.Items) == 0 {
		observation.Readiness, observation.Message = readinessNotReady, "No endpoint slices are published for this site."
		return observation
	}
	for _, slice := range endpoints.Items {
		for _, endpoint := range slice.Endpoints {
			conds := endpoint.Conditions
			if len(endpoint.Addresses) > 0 && conds.Ready != nil && *conds.Ready && (conds.Terminating == nil || !*conds.Terminating) {
				observation.Readiness, observation.Message = "Ready", "Kubernetes reports ready endpoints."
				return observation
			}
		}
	}
	if check.Cold && active != "" && site != active && site != requested {
		observation.Readiness, observation.Message = "Standby", "No ready endpoints. This site is configured to activate on demand."
	} else {
		observation.Readiness, observation.Message = readinessNotReady, "No ready endpoints observed."
	}
	return observation
}
