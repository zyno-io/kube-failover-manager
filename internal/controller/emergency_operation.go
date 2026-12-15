package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

const (
	recoveryPointActionIndex = 1
	emergencyApprovalIndex   = recoveryPointActionIndex + 1
	verifyTargetActionIndex  = 4
	verifyTargetActionName   = "verify-target"

	operationTokenEnv = "KFM_OPERATION_TOKEN"
	sourceSiteEnv     = "KFM_SOURCE_SITE"
	targetSiteEnv     = "KFM_TARGET_SITE"
	recoveryPointEnv  = "KFM_RECOVERY_POINT"
)

func emergencyWorkflow(fs *failover.FailoverService, direction string) *failover.EmergencyWorkflow {
	target := failover.OperationTargetPrimary
	if direction == directionFailover {
		target = failover.OperationTargetFailover
	}
	if workflow := fs.Spec.Emergency; workflow != nil && slices.Contains(workflow.Targets, target) {
		return workflow
	}
	return nil
}

func emergencyHooks(workflow *failover.EmergencyWorkflow) *failover.TransitionActions {
	if workflow == nil {
		return nil
	}
	return &failover.TransitionActions{PreActions: []failover.FailoverAction{
		{Name: "fence-source", Job: &workflow.FenceSource, Required: true},
		{Name: "record-recovery-point", Job: &workflow.RecordRecoveryPoint, Required: true},
		{Name: "verify-source-fence", Job: &workflow.VerifySourceFence, Required: true},
		{Name: "promote-target", Job: &workflow.PromoteTarget, Required: true},
		{Name: verifyTargetActionName, Job: &workflow.VerifyTarget, Required: true},
	}}
}

func (r *FailoverServiceReconciler) retryFailedTargetVerification(ctx context.Context, fs *failover.FailoverService, result *failover.ActionResult) (bool, error) {
	transition := fs.Status.Transition
	if transition == nil || transition.Operation == nil || transition.Operation.Mode != failover.OperationModeEmergency ||
		transition.Phase != failover.PhaseExecutingPreActions || transition.CurrentActionIndex != verifyTargetActionIndex ||
		result.Name != verifyTargetActionName || result.JobName == "" || transition.FailedTargetVerification != nil ||
		transition.EmergencyRecovery == nil || transition.EmergencyRecovery.ApprovedAt == nil {
		return false, nil
	}
	// Only retry a terminated Job belonging to this profile. A transport failure
	// can leave the original Job running, in which case starting another is unsafe.
	job := &batchv1.Job{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: fs.Namespace, Name: result.JobName}, job); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	failed := slices.ContainsFunc(job.Status.Conditions, func(condition batchv1.JobCondition) bool {
		return condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue
	})
	if !metav1.IsControlledBy(job, fs) || !failed || job.Status.Active != 0 {
		return false, nil
	}
	// Commit the attempt and the replacement together before starting the new Job.
	transition.FailedTargetVerification = result.DeepCopy()
	*result = failover.ActionResult{Name: verifyTargetActionName, Status: failover.ActionStatusPending}
	meta.RemoveStatusCondition(&fs.Status.Conditions, failover.ConditionActionFailed)
	return true, r.Status().Update(ctx, fs)
}

func (r *FailoverServiceReconciler) checkLocalAliasesOnly(fs *failover.FailoverService, active bool) bool {
	direction := directionFailover
	if active {
		direction = directionFailback
	}
	// A valid planned request still requires the normal cross-site alias check.
	// An idle recovery coordinator can issue the emergency token using local state alone.
	request := fs.Spec.Operation
	planned := request != nil && request.Mode == failover.OperationModePlanned &&
		request.Token == fs.Status.OperationToken && operationDirection(request) == direction
	return !planned && r.validateEmergencyProfile(fs, direction) == nil
}

func (r *FailoverServiceReconciler) validateEmergencyProfile(fs *failover.FailoverService, direction string) error {
	if fs.Spec.ExternalPublication {
		return fmt.Errorf("emergency workflows require Kubernetes service publication")
	}
	workflow := emergencyWorkflow(fs, direction)
	if workflow == nil {
		return fmt.Errorf("no emergency workflow is configured for this direction")
	}
	if (r.ClusterRole == roleFailover) != (direction == directionFailover) {
		return fmt.Errorf("emergency recovery requires the coordinator to be at the target site")
	}
	if len(fs.Spec.Aliases) > 0 && !hasAliasScope(fs.Spec.Aliases, aliasLocal) {
		return fmt.Errorf("emergency recovery requires local aliases at the target site")
	}
	target := failover.OperationTargetPrimary
	if direction == directionFailover {
		target = failover.OperationTargetFailover
	}
	for _, step := range emergencyHooks(workflow).PreActions {
		if step.Job.Cluster != target {
			return fmt.Errorf("emergency action %s requires job.cluster: %s", step.Name, target)
		}
		if step.Job.Template != "" || step.Job.Image == "" {
			return fmt.Errorf("emergency action %s requires an explicit recovery Job image", step.Name)
		}
		envVars, err := step.Job.Environment()
		if err != nil {
			return fmt.Errorf("emergency action %s: %w", step.Name, err)
		}
		for _, env := range envVars {
			switch env.Name {
			case operationTokenEnv, sourceSiteEnv, targetSiteEnv, recoveryPointEnv:
				return fmt.Errorf("emergency action %s cannot set reserved environment variable %s", step.Name, env.Name)
			}
		}
	}
	return nil
}

func emergencyJobEnvironment(transition *failover.TransitionStatus) []failover.EnvVar {
	source := failover.OperationTargetPrimary
	if transition.Operation.Target == failover.OperationTargetPrimary {
		source = failover.OperationTargetFailover
	}
	env := []failover.EnvVar{
		{Name: operationTokenEnv, Value: transition.Operation.Token},
		{Name: sourceSiteEnv, Value: source},
		{Name: targetSiteEnv, Value: transition.Operation.Target},
	}
	if point := transition.EmergencyRecovery; point != nil && point.ApprovedAt != nil {
		// Keep the approved position literal through Kubernetes environment expansion.
		position := strings.ReplaceAll(point.Position, "$", "$$")
		env = append(env, failover.EnvVar{Name: recoveryPointEnv, Value: position})
	}
	return env
}

func (r *FailoverServiceReconciler) awaitEmergencyApproval(ctx context.Context, fs *failover.FailoverService) (bool, error) {
	transition := fs.Status.Transition
	for _, result := range transition.PreActionResults[:emergencyApprovalIndex] {
		if result.Status != failover.ActionStatusSucceeded {
			return false, fmt.Errorf("emergency action %s has not succeeded", result.Name)
		}
	}
	point := transition.EmergencyRecovery
	if point == nil {
		recorded, err := r.readRecoveryPoint(ctx, fs, transition.PreActionResults[recoveryPointActionIndex].JobName)
		if err != nil {
			return false, err
		}
		transition.EmergencyRecovery = recorded
		meta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
			Type: failover.ConditionRecoveryApprovalRequired, Status: metav1.ConditionTrue,
			ObservedGeneration: fs.Generation, Reason: "AwaitingApproval",
			Message: "Accept the recorded recovery point and possible data loss to continue",
		})
		return false, r.Status().Update(ctx, fs)
	}
	if point.ApprovedAt != nil {
		return true, nil
	}

	approval := fs.Spec.EmergencyApproval
	if approval == nil || approval.OperationToken != transition.Operation.Token || approval.RecoveryPointID != point.ID ||
		fs.Spec.Operation == nil || *fs.Spec.Operation != *transition.Operation {
		return false, nil
	}
	now := metav1.Now()
	point.ApprovedAt = &now
	meta.RemoveStatusCondition(&fs.Status.Conditions, failover.ConditionRecoveryApprovalRequired)
	// Persist approval before any verification or promotion Job is started.
	return false, r.Status().Update(ctx, fs)
}

func (r *FailoverServiceReconciler) readRecoveryPoint(ctx context.Context, fs *failover.FailoverService, jobName string) (*failover.EmergencyRecoveryPoint, error) {
	if jobName == "" {
		return nil, fmt.Errorf("the recovery point action did not record a Job")
	}
	job := &batchv1.Job{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: fs.Namespace, Name: jobName}, job); err != nil {
		return nil, fmt.Errorf("read recovery point Job: %w", err)
	}
	complete := slices.ContainsFunc(job.Status.Conditions, func(condition batchv1.JobCondition) bool {
		return condition.Type == batchv1.JobComplete && condition.Status == corev1.ConditionTrue
	})
	if !metav1.IsControlledBy(job, fs) || !job.DeletionTimestamp.IsZero() || job.Status.Succeeded != 1 || !complete {
		return nil, fmt.Errorf("recovery point Job must be owned by this service and have one successful Pod")
	}
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(fs.Namespace), client.MatchingLabels{batchv1.ControllerUidLabel: string(job.UID)}); err != nil {
		return nil, fmt.Errorf("list recovery point Pods: %w", err)
	}
	var reports []string
	for _, pod := range pods.Items {
		if pod.Status.Phase != corev1.PodSucceeded || !metav1.IsControlledBy(&pod, job) {
			continue
		}
		for _, container := range pod.Status.ContainerStatuses {
			if container.Name == "action" && container.State.Terminated != nil && container.State.Terminated.ExitCode == 0 {
				reports = append(reports, container.State.Terminated.Message)
			}
		}
	}
	if len(reports) != 1 {
		return nil, fmt.Errorf("expected one successful recovery point report from Job %s", job.Name)
	}

	var report struct {
		Position         string `json:"position"`
		PossibleDataLoss string `json:"possibleDataLoss"`
	}
	if err := json.Unmarshal([]byte(reports[0]), &report); err != nil {
		return nil, fmt.Errorf("recovery point report must be JSON with position and possibleDataLoss")
	}
	if !validRecoveryText(report.Position, 512) || !validRecoveryText(report.PossibleDataLoss, 1024) {
		return nil, fmt.Errorf("recovery point report requires a bounded position and possible data loss disclosure")
	}
	return &failover.EmergencyRecoveryPoint{
		ID: string(uuid.NewUUID()), Position: report.Position, PossibleDataLoss: report.PossibleDataLoss,
	}, nil
}

func validRecoveryText(value string, maxLength int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= maxLength && strings.IndexFunc(value, unicode.IsControl) == -1
}

func emergencyEventName(operation *failover.OperationRequest) string {
	return "emergency-" + operation.Token
}

func validateEmergencyEvent(event *failover.FailoverEvent, fs *failover.FailoverService, operation *failover.OperationRequest) error {
	if !event.DeletionTimestamp.IsZero() || !metav1.IsControlledBy(event, fs) ||
		event.Spec.FailoverServiceRef != fs.Name || event.Spec.Operation == nil || *event.Spec.Operation != *operation {
		return fmt.Errorf("event %s does not match the emergency operation for %s", event.Name, fs.Name)
	}
	return nil
}

func (r *FailoverServiceReconciler) readEmergencyEvent(ctx context.Context, fs *failover.FailoverService, name string, event *failover.FailoverEvent) error {
	// Read through the API so a stale cache cannot hide a checkpoint from a later operation.
	reader := r.eventReader
	if reader == nil {
		reader = r.Client
	}
	return reader.Get(ctx, client.ObjectKey{Namespace: fs.Namespace, Name: name}, event)
}

func (r *FailoverServiceReconciler) checkpointEmergencyEvent(ctx context.Context, fs *failover.FailoverService) error {
	transition := fs.Status.Transition
	event := &failover.FailoverEvent{}
	if err := r.readEmergencyEvent(ctx, fs, transition.EventName, event); errors.IsNotFound(err) {
		event = newFailoverEvent(fs, transition.TargetDirection, triggerManual)
		if err := r.Create(ctx, event); err != nil {
			return fmt.Errorf("restore emergency event: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("read emergency event: %w", err)
	}
	if err := validateEmergencyEvent(event, fs, transition.Operation); err != nil {
		return err
	}
	// A controller upgrade can encounter an event halted at the original attempt.
	// Only accept that checkpoint when it records the failed Job we actually retried.
	retriedFailure := event.Status.Outcome == failover.EventOutcomeFailed && transition.FailedTargetVerification != nil &&
		len(event.Status.PreActionResults) > verifyTargetActionIndex &&
		equality.Semantic.DeepEqual(event.Status.PreActionResults[verifyTargetActionIndex], *transition.FailedTargetVerification)
	if event.Status.Outcome != "" && event.Status.Outcome != failover.EventOutcomeInProgress && !retriedFailure {
		return fmt.Errorf("emergency event %s already has outcome %s", event.Name, event.Status.Outcome)
	}
	// Persist the evidence before retiring the transition. The event remains in
	// progress until FailoverService status commits the new active site.
	status := failover.FailoverEventStatus{
		StartedAt: transition.StartedAt, Outcome: failover.EventOutcomeInProgress,
		PreActionResults: transition.PreActionResults, EmergencyRecovery: transition.EmergencyRecovery,
		FailedTargetVerification: transition.FailedTargetVerification,
		PeerAliasesDeferred:      fs.Status.PeerAliasesPending, ActiveGenerationBefore: fs.Status.ActiveGeneration,
	}
	if equality.Semantic.DeepEqual(event.Status, status) {
		return nil
	}
	event.Status = status
	return r.Status().Update(ctx, event)
}

func (r *FailoverServiceReconciler) finishEmergencyEvent(ctx context.Context, fs *failover.FailoverService) error {
	operation := fs.Status.LastCompletedOperation
	if operation == nil || operation.Mode != failover.OperationModeEmergency {
		return nil
	}
	event := &failover.FailoverEvent{}
	if err := r.readEmergencyEvent(ctx, fs, emergencyEventName(operation), event); err != nil {
		return client.IgnoreNotFound(err)
	}
	if err := validateEmergencyEvent(event, fs, operation); err != nil {
		return err
	}
	if event.Status.Outcome == failover.EventOutcomeSucceeded {
		return nil
	}
	point := event.Status.EmergencyRecovery
	if event.Status.Outcome != failover.EventOutcomeInProgress || point == nil || point.ApprovedAt == nil ||
		event.Status.ActiveGenerationBefore+1 != fs.Status.ActiveGeneration {
		return fmt.Errorf("emergency event %s is missing verified completion evidence", event.Name)
	}
	event.Status.Outcome = failover.EventOutcomeSucceeded
	event.Status.CompletedAt = fs.Status.LastTransitionTime
	event.Status.ActiveGenerationAfter = fs.Status.ActiveGeneration
	return r.Status().Update(ctx, event)
}
