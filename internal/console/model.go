package console

import (
	"cmp"
	"context"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

type capability struct {
	Target  string `json:"target"`
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

type siteObservation struct {
	Site       string       `json:"site"`
	ClusterID  string       `json:"clusterId,omitempty"`
	Readiness  string       `json:"readiness"`
	Message    string       `json:"message,omitempty"`
	ObservedAt *metav1.Time `json:"observedAt,omitempty"`
	Stale      bool         `json:"stale,omitempty"`
}

type service struct {
	Namespace        string            `json:"namespace"`
	Name             string            `json:"name"`
	Label            string            `json:"label"`
	State            string            `json:"state"`
	ActiveSite       string            `json:"activeSite,omitempty"`
	Publication      string            `json:"publication"`
	ActiveGeneration int64             `json:"activeGeneration"`
	ObservedAt       time.Time         `json:"observedAt"`
	Revision         string            `json:"revision"`
	OperationID      string            `json:"operationId,omitempty"`
	RequestedSite    string            `json:"requestedSite,omitempty"`
	Sites            []siteObservation `json:"sites"`
	PlannedTargets   []capability      `json:"plannedTargets"`
	EmergencyTargets []capability      `json:"emergencyTargets,omitempty"`
}

type action struct {
	ID          string                 `json:"id"`
	Job         *actionJob             `json:"job,omitempty"`
	Label       string                 `json:"label"`
	Phase       failover.FailoverPhase `json:"phase"`
	State       string                 `json:"state"`
	StartedAt   *metav1.Time           `json:"startedAt,omitempty"`
	CompletedAt *metav1.Time           `json:"completedAt,omitempty"`
}

type operation struct {
	ID                     string                           `json:"id"`
	Mode                   string                           `json:"mode"`
	Target                 string                           `json:"target"`
	State                  string                           `json:"state"`
	Phase                  failover.FailoverPhase           `json:"phase,omitempty"`
	RequestedAt            time.Time                        `json:"requestedAt"`
	StartedAt              *metav1.Time                     `json:"startedAt,omitempty"`
	CompletedAt            *metav1.Time                     `json:"completedAt,omitempty"`
	ActiveGenerationBefore int64                            `json:"activeGenerationBefore"`
	ActiveGenerationAfter  *int64                           `json:"activeGenerationAfter,omitempty"`
	Revision               string                           `json:"revision,omitempty"`
	EmergencyRecovery      *failover.EmergencyRecoveryPoint `json:"emergencyRecovery,omitempty"`
	Actions                []action                         `json:"actions"`
}

var sites = []string{failover.OperationTargetPrimary, failover.OperationTargetFailover}

func activeSite(fs *failover.FailoverService) string {
	if fs.Status.LastKnownFailoverActive == nil {
		return ""
	}
	if *fs.Status.LastKnownFailoverActive {
		return failover.OperationTargetFailover
	}
	return failover.OperationTargetPrimary
}

func operationID(req *failover.OperationRequest) string {
	if req.RequestID != "" {
		return req.RequestID
	}
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("kfm-console/"+req.Token)).String()
}

func operationTime(req *failover.OperationRequest, fallback time.Time) time.Time {
	if parsed, err := time.Parse(time.RFC3339Nano, req.RequestedAt); err == nil {
		return parsed
	}
	return fallback
}

func revision(fs *failover.FailoverService) string {
	return strconv.Quote(fs.ResourceVersion)
}

func actions(pre, post []failover.ActionResult, failedVerification *failover.ActionResult) []action {
	results := make([]action, 0, len(pre)+len(post)+1)
	for i, result := range pre {
		if failedVerification != nil && result.Name == failedVerification.Name {
			attempt := actionView("pre-attempt", i, failover.PhaseExecutingPreActions, *failedVerification)
			attempt.Label += " (first attempt)"
			results = append(results, attempt)
		}
		results = append(results, actionView("pre", i, failover.PhaseExecutingPreActions, result))
	}
	for i, result := range post {
		results = append(results, actionView("post", i, failover.PhaseExecutingPostActions, result))
	}
	return results
}

func actionView(prefix string, index int, phase failover.FailoverPhase, result failover.ActionResult) action {
	view := action{
		ID: prefix + "-" + strconv.Itoa(index), Label: result.Name, Phase: phase, State: result.Status,
		StartedAt: result.StartedAt, CompletedAt: result.CompletedAt,
	}
	if result.JobName != "" {
		view.Job = &actionJob{Name: result.JobName, Cluster: result.JobCluster}
	}
	return view
}

func queuedRequest(fs *failover.FailoverService) *failover.OperationRequest {
	req := fs.Spec.Operation
	if req != nil && req.Token == fs.Status.OperationToken && req.Token != "" &&
		(fs.Status.LastCompletedOperation == nil || req.Token != fs.Status.LastCompletedOperation.Token) {
		return req
	}
	return nil
}

func liveOperation(fs *failover.FailoverService, now time.Time) *operation {
	if transition := fs.Status.Transition; transition != nil {
		req := transition.Operation
		if req == nil {
			return nil
		}
		start := now
		if transition.StartedAt != nil {
			start = transition.StartedAt.Time
		}
		state := stateRunning
		if meta.IsStatusConditionTrue(fs.Status.Conditions, failover.ConditionActionFailed) {
			state = "Halted"
		}
		return &operation{
			ID: operationID(req), Mode: req.Mode, Target: req.Target, State: state, Phase: transition.Phase,
			RequestedAt: operationTime(req, start), StartedAt: transition.StartedAt,
			ActiveGenerationBefore: fs.Status.ActiveGeneration, Revision: revision(fs),
			EmergencyRecovery: transition.EmergencyRecovery,
			Actions:           actions(transition.PreActionResults, transition.PostActionResults, transition.FailedTargetVerification),
		}
	}
	if req := queuedRequest(fs); req != nil {
		state := "Queued"
		condition := meta.FindStatusCondition(fs.Status.Conditions, "OperationAccepted")
		if condition != nil && condition.ObservedGeneration == fs.Generation && condition.Status == metav1.ConditionFalse {
			state = "Halted"
		}
		return &operation{
			ID: operationID(req), Mode: req.Mode, Target: req.Target, State: state,
			RequestedAt: operationTime(req, now), ActiveGenerationBefore: fs.Status.ActiveGeneration, Actions: []action{},
		}
	}
	return nil
}

func (s *Server) capability(fs *failover.FailoverService, mode, target string) capability {
	result := capability{Target: target}
	reason, _ := s.coordinator.ValidateOperationProfile(fs, &failover.OperationRequest{Mode: mode, Target: target})
	switch {
	case reason == "ModeDisabled":
		result.Reason = "NotConfigured"
	case reason != "":
		result.Reason = "ConfigurationInvalid"
	case !fs.DeletionTimestamp.IsZero() || fs.Status.Transition != nil || fs.Status.PeerAliasesPending || queuedRequest(fs) != nil:
		result.Reason = "Busy"
	case fs.Status.OperationToken == "" || activeSite(fs) == "":
		result.Reason = "StateUnverified"
	case target == activeSite(fs):
		result.Reason = "AlreadyActive"
	default:
		result.Allowed = true
	}
	return result
}

func (s *Server) serviceView(fs *failover.FailoverService, now time.Time) service {
	view := service{
		Namespace: fs.Namespace, Name: fs.Name, Label: s.profiles[client.ObjectKeyFromObject(fs)],
		ActiveSite: activeSite(fs), ActiveGeneration: fs.Status.ActiveGeneration,
		Publication: "ExternalName", State: "Unknown", ObservedAt: now, Revision: revision(fs),
		PlannedTargets: make([]capability, 0, len(sites)),
	}
	if fs.Spec.ExternalPublication {
		view.Publication = "External"
	} else if len(fs.Spec.Aliases) == 0 {
		if _, err := netip.ParseAddr(fs.Spec.PrimaryCluster.PrimaryModeAddress); err == nil {
			view.Publication = "KubernetesService"
		}
	}
	if op := liveOperation(fs, now); op != nil {
		view.State, view.OperationID, view.RequestedSite = op.State, op.ID, op.Target
	} else if fs.Status.Transition == nil && view.ActiveSite != "" {
		view.State = "Idle"
	}
	for _, site := range sites {
		view.PlannedTargets = append(view.PlannedTargets, s.capability(fs, failover.OperationModePlanned, site))
		if fs.Spec.Emergency != nil && slices.Contains(fs.Spec.Emergency.Targets, site) {
			view.EmergencyTargets = append(view.EmergencyTargets, s.capability(fs, failover.OperationModeEmergency, site))
		}
		view.Sites = append(view.Sites, s.observeSite(client.ObjectKeyFromObject(fs), site, view.ActiveSite, view.RequestedSite, now))
	}
	return view
}

func eventOperation(event *failover.FailoverEvent) *operation {
	req := event.Spec.Operation
	if req == nil {
		return nil
	}
	state := event.Status.Outcome
	switch state {
	case failover.EventOutcomeSucceeded, failover.EventOutcomeFailed, failover.EventOutcomeForceAdvanced:
	default:
		// An event without a terminal outcome can be stale after a controller restart.
		return nil
	}
	generation := event.Status.ActiveGenerationAfter
	return &operation{
		ID: operationID(req), Mode: req.Mode, Target: req.Target, State: state,
		RequestedAt: operationTime(req, event.CreationTimestamp.Time), StartedAt: event.Status.StartedAt, CompletedAt: event.Status.CompletedAt,
		ActiveGenerationBefore: event.Status.ActiveGenerationBefore, ActiveGenerationAfter: &generation,
		EmergencyRecovery: event.Status.EmergencyRecovery,
		Actions:           actions(event.Status.PreActionResults, event.Status.PostActionResults, event.Status.FailedTargetVerification),
	}
}

func (s *Server) history(ctx context.Context, fs *failover.FailoverService) ([]operation, error) {
	events := &failover.FailoverEventList{}
	if err := s.kube.List(ctx, events, client.InNamespace(fs.Namespace)); err != nil {
		return nil, err
	}
	operations := make([]operation, 0, len(events.Items)+1)
	seen := make(map[string]bool)
	if op := liveOperation(fs, time.Now().UTC()); op != nil {
		operations = append(operations, *op)
		seen[op.ID] = true
	}
	for i := range events.Items {
		event := &events.Items[i]
		if event.Spec.FailoverServiceRef != fs.Name || !metav1.IsControlledBy(event, fs) {
			continue
		}
		if op := eventOperation(event); op != nil && !seen[op.ID] {
			operations = append(operations, *op)
			seen[op.ID] = true
		}
	}
	// The service's completion status is authoritative while its event is being finalized.
	if req := fs.Status.LastCompletedOperation; req != nil && fs.Status.LastTransitionTime != nil && !seen[operationID(req)] {
		generation := fs.Status.ActiveGeneration
		operations = append(operations, operation{
			ID: operationID(req), Mode: req.Mode, Target: req.Target, State: failover.EventOutcomeSucceeded,
			RequestedAt: operationTime(req, fs.Status.LastTransitionTime.Time), CompletedAt: fs.Status.LastTransitionTime,
			ActiveGenerationBefore: max(0, generation-1), ActiveGenerationAfter: &generation, Actions: []action{},
		})
	}
	slices.SortFunc(operations, func(a, b operation) int {
		if order := b.RequestedAt.Compare(a.RequestedAt); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return operations, nil
}
