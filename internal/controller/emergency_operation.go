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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

const (
	recoveryPointActionIndex = 1
	emergencyApprovalIndex   = recoveryPointActionIndex + 1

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
		{Name: "verify-target", Job: &workflow.VerifyTarget, Required: true},
	}}
}

func (r *FailoverServiceReconciler) requestDefersPeerAliases(fs *failover.FailoverService, active bool) bool {
	request := fs.Spec.Operation
	if request == nil || request.Mode != failover.OperationModeEmergency ||
		request.Token != fs.Status.OperationToken || (request.Target == failover.OperationTargetFailover) == active {
		return false
	}
	direction := operationDirection(request)
	workflow := emergencyWorkflow(fs, direction)
	return workflow != nil && workflow.DeferPeerAliases && r.validateEmergencyProfile(fs, direction) == nil
}

func (r *FailoverServiceReconciler) validateEmergencyProfile(fs *failover.FailoverService, direction string) error {
	if fs.Spec.ExternalPublication {
		return fmt.Errorf("emergency workflows require Kubernetes service publication")
	}
	workflow := emergencyWorkflow(fs, direction)
	if workflow == nil {
		return fmt.Errorf("no emergency workflow is configured for this direction")
	}
	for _, step := range emergencyHooks(workflow).PreActions {
		if step.Job.Image == "" {
			return fmt.Errorf("emergency action %s requires a Job image", step.Name)
		}
		for _, env := range step.Job.Env {
			switch env.Name {
			case operationTokenEnv, sourceSiteEnv, targetSiteEnv, recoveryPointEnv:
				return fmt.Errorf("emergency action %s cannot set reserved environment variable %s", step.Name, env.Name)
			}
		}
	}
	if !workflow.DeferPeerAliases {
		return nil
	}
	if (r.ClusterRole == roleFailover) != (direction == directionFailover) {
		return fmt.Errorf("deferring peer aliases requires the coordinator to be at the target site")
	}
	local, peer := false, false
	for _, alias := range fs.Spec.Aliases {
		switch alias.Cluster {
		case "Local":
			local = true
		case failover.AliasPeer:
			peer = true
		}
	}
	if !local || !peer {
		return fmt.Errorf("deferring peer aliases requires both local and peer aliases")
	}
	return nil
}

func emergencyAction(step *failover.FailoverAction, transition *failover.TransitionStatus) *failover.FailoverAction {
	step = step.DeepCopy()
	source := failover.OperationTargetPrimary
	if transition.Operation.Target == failover.OperationTargetPrimary {
		source = failover.OperationTargetFailover
	}
	step.Job.Env = append(step.Job.Env,
		failover.EnvVar{Name: operationTokenEnv, Value: transition.Operation.Token},
		failover.EnvVar{Name: sourceSiteEnv, Value: source},
		failover.EnvVar{Name: targetSiteEnv, Value: transition.Operation.Target},
	)
	if point := transition.EmergencyRecovery; point != nil && point.ApprovedAt != nil {
		// Keep the approved position literal through Kubernetes environment expansion.
		position := strings.ReplaceAll(point.Position, "$", "$$")
		step.Job.Env = append(step.Job.Env, failover.EnvVar{Name: recoveryPointEnv, Value: position})
	}
	return step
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
