package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	ctrl "sigs.k8s.io/controller-runtime"

	failoverv1alpha1 "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
	"github.com/zyno-io/k8s-failover-manager/internal/action"
)

const operationAcceptedCondition = "OperationAccepted"
const invalidProfileReason = "InvalidProfile"

func (r *FailoverServiceReconciler) reconcileCoordinatedIdle(
	ctx context.Context, fs *failoverv1alpha1.FailoverService,
) (ctrl.Result, error) {
	if fs.Name != fs.Spec.ServiceName {
		return ctrl.Result{}, fmt.Errorf("a coordinated FailoverService must have the same name as its Service")
	}
	if err := r.finishEmergencyEvent(ctx, fs); err != nil {
		return ctrl.Result{}, err
	}

	// Bootstrap points to the already verified primary. Once initialized,
	// the last completed operation is the authority for idle DNS repair.
	active := fs.Status.LastKnownFailoverActive != nil && *fs.Status.LastKnownFailoverActive
	request := fs.Spec.Operation
	serviceReady := metav1.Condition{
		Type: failoverv1alpha1.ConditionServiceReady, Status: metav1.ConditionTrue,
		ObservedGeneration: fs.Generation, Reason: "Reconciled",
		Message: "Service points to the last verified active site",
	}
	peerCaughtUp := false
	switch {
	case fs.Spec.ExternalPublication:
		serviceReady.Status = metav1.ConditionUnknown
		serviceReady.Reason = "ExternalPublication"
		serviceReady.Message = "External routing is verified by operation actions, with no idle reconciliation"
	case len(fs.Spec.Aliases) > 0:
		localRequest := request != nil && request.DeferPeerAliases &&
			request.Token == fs.Status.OperationToken &&
			(request.Target == failoverv1alpha1.OperationTargetFailover) != active &&
			validateDeferredPeerAliases(fs, request) == nil
		if fs.Status.PeerAliasesPending || localRequest || r.checkLocalAliasesOnly(fs, active) {
			if err := r.reconcileAliasScope(ctx, fs, active, false, aliasLocal); err != nil {
				return r.reportAliasFailure(ctx, fs, err)
			}
			if fs.Status.PeerAliasesPending {
				if err := r.reconcileAliasScope(ctx, fs, active, true, aliasPeer); err != nil {
					changed := meta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
						Type: failoverv1alpha1.ConditionServiceReady, Status: metav1.ConditionUnknown,
						ObservedGeneration: fs.Generation, Reason: "PeerAliasesPending",
						Message: "The target is published locally. The former site's aliases still need to be updated.",
					})
					if changed {
						if err := r.Status().Update(ctx, fs); err != nil {
							return ctrl.Result{}, err
						}
					}
					return ctrl.Result{RequeueAfter: defaultBackoffMin}, nil
				}
				fs.Status.PeerAliasesPending = false
				peerCaughtUp = true
			} else {
				serviceReady.Reason = "LocalAliasesVerified"
				serviceReady.Message = "Local aliases point to the last verified active site"
			}
		} else if err := r.reconcileAliases(ctx, fs, active, false); err != nil {
			return r.reportAliasFailure(ctx, fs, err)
		}
	default:
		if err := r.ServiceManager.ReconcileWithDirection(ctx, fs, active); err != nil {
			return ctrl.Result{}, err
		}
	}

	changed := meta.SetStatusCondition(&fs.Status.Conditions, serviceReady) || peerCaughtUp
	if fs.Status.OperationToken == "" || fs.Status.LastKnownFailoverActive == nil {
		fs.Status.LastKnownFailoverActive = &active
		fs.Status.OperationToken = string(uuid.NewUUID())
		changed = true
	}

	if request == nil {
		changed = meta.RemoveStatusCondition(&fs.Status.Conditions, operationAcceptedCondition) || changed
	} else {
		ready, reason, message := r.checkOperationRequest(fs, active)
		if ready {
			return r.beginTransition(ctx, fs, triggerManual)
		}
		changed = setOperationCondition(fs, reason == "Completed", reason, message) || changed
	}

	if fs.Status.ObservedGeneration != fs.Generation {
		fs.Status.ObservedGeneration = fs.Generation
		changed = true
	}
	if changed {
		if err := r.Status().Update(ctx, fs); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: antiEntropyInterval}, nil
}

func (r *FailoverServiceReconciler) checkOperationRequest(fs *failoverv1alpha1.FailoverService, active bool) (ready bool, reason, message string) {
	request := fs.Spec.Operation
	switch {
	case fs.Status.LastCompletedOperation != nil && *request == *fs.Status.LastCompletedOperation:
		return false, "Completed", "The requested handoff completed"
	case request.Token != fs.Status.OperationToken:
		return false, "StaleToken", "Read status.operationToken and submit a new request while idle"
	case (request.Target == failoverv1alpha1.OperationTargetFailover) == active:
		return false, "AlreadyActive", "The requested site is already active"
	}
	reason, message = r.ValidateOperationProfile(fs, request)
	return reason == "", reason, message
}

// ValidateOperationProfile checks the controller's admissible action configuration for a target and mode.
func (r *FailoverServiceReconciler) ValidateOperationProfile(fs *failoverv1alpha1.FailoverService, request *failoverv1alpha1.OperationRequest) (reason, message string) {
	if err := validateDeferredPeerAliases(fs, request); err != nil {
		return invalidProfileReason, err.Error()
	}
	direction := operationDirection(request)
	switch request.Mode {
	case failoverv1alpha1.OperationModeEmergency:
		if emergencyWorkflow(fs, direction) == nil {
			return "ModeDisabled", "No emergency workflow is configured for the requested target"
		}
		if err := r.validateEmergencyProfile(fs, direction); err != nil {
			return invalidProfileReason, err.Error()
		}
	case failoverv1alpha1.OperationModePlanned:
		hooks := r.getTransitionHooks(fs, direction)
		if err := validateOperationHooks(hooks, fs.Spec.ExternalPublication); err != nil {
			return invalidProfileReason, err.Error()
		}
		if r.ActionExecutor != nil && (r.AliasPeer == nil || request.DeferPeerAliases) {
			for _, steps := range [][]failoverv1alpha1.FailoverAction{hooks.PreActions, hooks.PostActions} {
				for _, step := range steps {
					if step.Job != nil && !strings.EqualFold(step.Job.Cluster, r.ClusterRole) {
						return invalidProfileReason, fmt.Sprintf("action %q requires peer API access for Jobs on %s", step.Name, step.Job.Cluster)
					}
				}
			}
		}
		if usesJobTemplate(hooks) {
			if r.ClusterRole != roleFailover {
				return invalidProfileReason, "The SQL templates require a failover-site coordinator"
			}
			if r.ActionExecutor != nil && r.HelpersImage == "" {
				return invalidProfileReason, "The coordinator requires a KFM helpers image to run built-in Job templates"
			}
		}
	default:
		return "ModeDisabled", "Unknown operation mode"
	}
	return "", ""
}

func validateDeferredPeerAliases(fs *failoverv1alpha1.FailoverService, request *failoverv1alpha1.OperationRequest) error {
	if !request.DeferPeerAliases {
		return nil
	}
	if request.Mode != failoverv1alpha1.OperationModePlanned || !fs.Spec.AllowDeferredPeerAliases ||
		fs.Spec.Emergency != nil || fs.Spec.ExternalPublication ||
		!hasAliasScope(fs.Spec.Aliases, aliasLocal) || !hasAliasScope(fs.Spec.Aliases, aliasPeer) {
		return fmt.Errorf("deferred peer aliases require a planned request and an opted-in profile with local and peer aliases and no emergency workflow")
	}
	return nil
}

func operationDirection(request *failoverv1alpha1.OperationRequest) string {
	if request.Target == failoverv1alpha1.OperationTargetFailover {
		return directionFailover
	}
	return directionFailback
}

func setOperationCondition(fs *failoverv1alpha1.FailoverService, accepted bool, reason, message string) bool {
	status := metav1.ConditionFalse
	if accepted {
		status = metav1.ConditionTrue
	}
	return meta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
		Type: operationAcceptedCondition, Status: status, ObservedGeneration: fs.Generation,
		Reason: reason, Message: message,
	})
}

func observeInFlightRequest(fs *failoverv1alpha1.FailoverService) bool {
	if fs.Status.Transition == nil || fs.Status.Transition.Operation == nil {
		return false
	}
	if fs.Spec.Operation != nil && *fs.Spec.Operation != *fs.Status.Transition.Operation {
		return setOperationCondition(fs, false, "OperationInProgress", "The accepted handoff still owns the operation slot")
	}
	return setOperationCondition(fs, true, "Running", "The coordinator accepted the handoff")
}

func validateOperationHooks(hooks *failoverv1alpha1.TransitionActions, externalPublication bool) error {
	if hooks == nil || len(hooks.PreActions) == 0 || len(hooks.PostActions) == 0 {
		return fmt.Errorf("a coordinated handoff requires both pre-publication and post-publication checks")
	}
	for _, steps := range [][]failoverv1alpha1.FailoverAction{hooks.PreActions, hooks.PostActions} {
		for _, step := range steps {
			if step.IgnoreFailure || step.WaitRemote != nil {
				return fmt.Errorf("coordinated action %q cannot ignore failures or wait for a peer controller", step.Name)
			}
			if step.Job != nil {
				if err := action.ValidateJob(step.Job); err != nil {
					return fmt.Errorf("action %q: %w", step.Name, err)
				}
			}
		}
	}
	if externalPublication {
		publication := hooks.PreActions[len(hooks.PreActions)-1]
		if len(hooks.PreActions) < 2 || publication.Job == nil || !publication.Required {
			return fmt.Errorf("external publication requires a readiness pre-action followed by a required publication Job")
		}
		for _, step := range hooks.PreActions {
			if step.TCPDisconnect != nil {
				return fmt.Errorf("external publication cannot disconnect TCP sessions")
			}
		}
	}
	return nil
}

func usesJobTemplate(hooks *failoverv1alpha1.TransitionActions) bool {
	if hooks == nil {
		return false
	}
	for _, steps := range [][]failoverv1alpha1.FailoverAction{hooks.PreActions, hooks.PostActions} {
		for _, step := range steps {
			if step.Job != nil && step.Job.Template != "" {
				return true
			}
		}
	}
	return false
}

func (r *FailoverServiceReconciler) operationProfileDigest(
	fs *failoverv1alpha1.FailoverService, request *failoverv1alpha1.OperationRequest,
) (string, error) {
	spec := fs.Spec
	spec.Operation = nil
	spec.EmergencyApproval = nil
	data, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	if request.Mode == failoverv1alpha1.OperationModePlanned && usesJobTemplate(r.getTransitionHooks(fs, operationDirection(request))) {
		data = append(data, 0)
		data = append(data, r.HelpersImage...)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (r *FailoverServiceReconciler) verifyOperationProfile(ctx context.Context, fs *failoverv1alpha1.FailoverService) (bool, error) {
	if fs.Status.Transition == nil || fs.Status.Transition.Operation == nil {
		return true, nil
	}
	digest, err := r.operationProfileDigest(fs, fs.Status.Transition.Operation)
	if err != nil {
		return false, err
	}
	if digest == fs.Status.Transition.OperationProfileDigest {
		condition := meta.FindStatusCondition(fs.Status.Conditions, failoverv1alpha1.ConditionActionFailed)
		if condition != nil && condition.Reason == "OperationProfileChanged" {
			meta.RemoveStatusCondition(&fs.Status.Conditions, failoverv1alpha1.ConditionActionFailed)
			return false, r.Status().Update(ctx, fs)
		}
		return true, nil
	}

	changed := meta.SetStatusCondition(&fs.Status.Conditions, metav1.Condition{
		Type: failoverv1alpha1.ConditionActionFailed, Status: metav1.ConditionTrue,
		ObservedGeneration: fs.Generation, Reason: "OperationProfileChanged",
		Message: "Restore the accepted operation profile to resume the handoff",
	})
	if changed {
		return false, r.Status().Update(ctx, fs)
	}
	return false, nil
}
