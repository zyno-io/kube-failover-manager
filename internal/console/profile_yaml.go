package console

import (
	"net/http"

	"sigs.k8s.io/yaml"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

func (s *Server) getServiceYAML(w http.ResponseWriter, r *http.Request, identity Identity) {
	if identity.Role != operatorRole {
		problem(w, http.StatusForbidden, "forbidden", "Operator access is required for the profile YAML")
		return
	}
	fs := s.profile(w, r)
	if fs == nil {
		return
	}
	// The profile configuration is the runbook. Runtime state contains operation
	// tokens, and annotations may contain a prior copy of the entire object.
	spec := fs.Spec
	spec.Operation = nil
	manifest := map[string]any{
		"apiVersion": failover.GroupVersion.String(),
		"kind":       "FailoverService",
		"metadata":   map[string]string{"name": fs.Name, "namespace": fs.Namespace},
		"spec":       spec,
	}
	body, err := yaml.Marshal(manifest)
	if err != nil {
		unavailable(w, err)
		return
	}
	write(w, http.StatusOK, map[string]string{"yaml": string(body)})
}
