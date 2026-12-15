package controller

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
	"github.com/zyno-io/k8s-failover-manager/internal/action"
)

type emergencyAliasPeer struct {
	client.Client
	unavailable bool
	calls       int
}

func (p *emergencyAliasPeer) GetClient(context.Context) (client.Client, error) {
	p.calls++
	if p.unavailable {
		return nil, errors.New("source Kubernetes API is unreachable")
	}
	return p.Client, nil
}

var _ = Describe("Emergency operations", func() {
	It("requires source-independent publication at the target site", func() {
		job := failover.JobAction{Cluster: failover.OperationTargetFailover, Image: "emergency:1"}
		fs := &failover.FailoverService{Spec: failover.FailoverServiceSpec{
			Emergency: &failover.EmergencyWorkflow{
				Targets:     []string{failover.OperationTargetFailover},
				FenceSource: job, RecordRecoveryPoint: job, VerifySourceFence: job, PromoteTarget: job, VerifyTarget: job,
			},
		}}
		r := &FailoverServiceReconciler{ClusterRole: rolePrimary}
		Expect(r.validateEmergencyProfile(fs, directionFailover)).To(MatchError(ContainSubstring("coordinator to be at the target site")))

		r.ClusterRole = roleFailover
		Expect(r.validateEmergencyProfile(fs, directionFailover)).To(Succeed())
		fs.Spec.Emergency.FenceSource.Cluster = failover.OperationTargetPrimary
		Expect(r.validateEmergencyProfile(fs, directionFailover)).To(MatchError(ContainSubstring("job.cluster: Failover")))
		fs.Spec.Emergency.FenceSource.Cluster = failover.OperationTargetFailover
		fs.Spec.Aliases = []failover.ExternalNameAlias{{Cluster: failover.AliasPeer}}
		Expect(r.validateEmergencyProfile(fs, directionFailover)).To(MatchError(ContainSubstring("local aliases at the target site")))
		fs.Spec.Aliases = append(fs.Spec.Aliases, failover.ExternalNameAlias{Cluster: string(aliasLocal)})
		Expect(r.validateEmergencyProfile(fs, directionFailover)).To(Succeed())
	})

	DescribeTable("requires exact recovery-point approval and verified target before publishing with the peer API down", func(name string, failedVerifications int) {
		ctx := context.Background()
		const primary = "postgres-pri.example.test"
		const standby = "postgres-fo.example.test"
		const position = "timeline 3 at 0/16B8C50 ($(KFM_SOURCE_SITE))"
		key := client.ObjectKey{Namespace: "default", Name: name}
		alias := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: key.Namespace, Annotations: map[string]string{aliasOwnerAnnotation: name}},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: primary},
		}
		peer := &emergencyAliasPeer{
			Client:      fake.NewClientBuilder().WithScheme(testScheme()).WithObjects(alias.DeepCopy()).Build(),
			unavailable: true,
		}
		Expect(k8sClient.Create(ctx, alias)).To(Succeed())

		target := failover.ClusterTarget{PrimaryModeAddress: primary, FailoverModeAddress: standby}
		jobTemplate := func(image string) failover.JobAction {
			return failover.JobAction{Cluster: failover.OperationTargetFailover, Image: image}
		}
		fs := &failover.FailoverService{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: key.Namespace},
			Spec: failover.FailoverServiceSpec{
				ServiceName: name, CoordinatorClusterID: "test-cluster",
				Ports:          []failover.Port{{Name: "sql", Port: 5432}},
				PrimaryCluster: target, FailoverCluster: target,
				Aliases: []failover.ExternalNameAlias{
					{Name: name, Cluster: "Local", PrimaryAddress: primary, FailoverAddress: standby},
					{Name: name, Cluster: failover.AliasPeer, PrimaryAddress: primary, FailoverAddress: standby},
				},
				Emergency: &failover.EmergencyWorkflow{
					Targets:             []string{failover.OperationTargetFailover},
					FenceSource:         jobTemplate("fence:1"),
					RecordRecoveryPoint: jobTemplate("point:1"),
					VerifySourceFence:   jobTemplate("check-fence:1"),
					PromoteTarget:       jobTemplate("promote:1"),
					VerifyTarget:        jobTemplate("verify:1"),
				},
			},
		}
		Expect(k8sClient.Create(ctx, fs)).To(Succeed())

		newCoordinator := func() *FailoverServiceReconciler {
			r := newTestReconciler()
			r.ClusterRole = roleFailover
			r.ActionExecutor.Job.(*action.JobExecutor).LocalCluster = failover.OperationTargetFailover
			r.AliasPeer = peer
			return r
		}
		r := newCoordinator()
		reconcile := func() {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, key, fs)).To(Succeed())
		}
		address := func(reader client.Reader) string {
			service := &corev1.Service{}
			Expect(reader.Get(ctx, key, service)).To(Succeed())
			return service.Spec.ExternalName
		}
		runningJobs := func() []batchv1.Job {
			jobs := &batchv1.JobList{}
			Expect(k8sClient.List(ctx, jobs, client.InNamespace(key.Namespace))).To(Succeed())
			var running []batchv1.Job
			for _, job := range jobs.Items {
				if metav1.IsControlledBy(&job, fs) && len(job.Status.Conditions) == 0 {
					running = append(running, job)
				}
			}
			return running
		}
		nextJob := func(image string) *batchv1.Job {
			for range 12 {
				reconcile()
				jobs := runningJobs()
				if len(jobs) != 0 {
					Expect(jobs).To(HaveLen(1))
					Expect(jobs[0].Spec.Template.Spec.Containers[0].Image).To(Equal(image))
					return &jobs[0]
				}
			}
			Fail("expected the emergency Job " + image)
			return nil
		}
		succeed := func(job *batchv1.Job) {
			now := metav1.Now()
			job.Status.StartTime = &now
			job.Status.CompletionTime = &now
			job.Status.Succeeded = 1
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue},
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			}
			Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
		}
		failVerification := func(job *batchv1.Job) {
			now := metav1.Now()
			job.Status.StartTime = &now
			job.Status.Failed = 1
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Message: "target verification failed"},
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Message: "target verification failed"},
			}
			Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
		}

		reconcile()
		token := fs.Status.OperationToken
		Expect(token).NotTo(BeEmpty())
		Expect(peer.calls).To(BeZero())
		fs.Spec.Operation = &failover.OperationRequest{Mode: failover.OperationModeEmergency, Target: failover.OperationTargetFailover, Token: token}
		fs.Spec.EmergencyApproval = &failover.EmergencyApproval{OperationToken: token, RecoveryPointID: "00000000-0000-4000-8000-000000000000"}
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())

		fence := nextJob("fence:1")
		Expect(fence.Spec.Template.Spec.Containers[0].Env).To(ContainElements(
			corev1.EnvVar{Name: operationTokenEnv, Value: token},
			corev1.EnvVar{Name: sourceSiteEnv, Value: failover.OperationTargetPrimary},
			corev1.EnvVar{Name: targetSiteEnv, Value: failover.OperationTargetFailover},
		))
		Expect(address(k8sClient)).To(Equal(primary))
		succeed(fence)

		probe := nextJob("point:1")
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: probe.Name, Namespace: key.Namespace,
				Labels:          map[string]string{batchv1.ControllerUidLabel: string(probe.UID)},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(probe, batchv1.SchemeGroupVersion.WithKind("Job"))},
			},
			Spec: *probe.Spec.Template.Spec.DeepCopy(),
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		pod.Status.Phase = corev1.PodSucceeded
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: "action", Image: "point:1",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode: 0, Message: `{"position":"` + position + `","possibleDataLoss":"Writes after this WAL position may be lost."}`,
			}},
		}}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		succeed(probe)
		for range 4 {
			reconcile()
		}
		point := fs.Status.Transition.EmergencyRecovery
		Expect(point).NotTo(BeNil())
		Expect(point.Position).To(Equal(position))
		Expect(point.ApprovedAt).To(BeNil())
		Expect(meta.IsStatusConditionTrue(fs.Status.Conditions, failover.ConditionRecoveryApprovalRequired)).To(BeTrue())
		Expect(runningJobs()).To(BeEmpty())

		eventName := fs.Status.Transition.EventName
		r = newCoordinator()
		fs.Annotations[forceAdvanceAnnotation] = "verify-source-fence"
		fs.Spec.EmergencyApproval.RecoveryPointID = point.ID
		fs.Spec.EmergencyApproval.OperationToken = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())
		reconcile()
		reconcile()
		Expect(fs.Status.Transition.EmergencyRecovery.ApprovedAt).To(BeNil())
		Expect(runningJobs()).To(BeEmpty())
		Expect(address(k8sClient)).To(Equal(primary))

		fs.Spec.EmergencyApproval.OperationToken = token
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())
		fenceCheck := nextJob("check-fence:1")
		Expect(fs.Status.Transition.EmergencyRecovery.ApprovedAt).NotTo(BeNil())
		Expect(address(k8sClient)).To(Equal(primary))
		succeed(fenceCheck)

		promote := nextJob("promote:1")
		Expect(promote.Spec.Template.Spec.Containers[0].Env).To(ContainElement(corev1.EnvVar{
			Name: recoveryPointEnv, Value: "timeline 3 at 0/16B8C50 ($$(KFM_SOURCE_SITE))",
		}))
		Expect(address(k8sClient)).To(Equal(primary))
		succeed(promote)
		verify := nextJob("verify:1")
		Expect(address(k8sClient)).To(Equal(primary))
		event := &failover.FailoverEvent{}
		eventKey := client.ObjectKey{Namespace: key.Namespace, Name: eventName}
		if failedVerifications > 0 {
			failVerification(verify)
			for range 4 {
				reconcile()
				if fs.Status.Transition.FailedTargetVerification != nil {
					break
				}
			}
			Expect(fs.Status.Transition.FailedTargetVerification).NotTo(BeNil())
			Expect(fs.Status.Transition.FailedTargetVerification.JobName).To(Equal(verify.Name))
			Expect(fs.Status.Transition.EmergencyRecovery.ID).To(Equal(point.ID))
			Expect(address(k8sClient)).To(Equal(primary))
			Expect(runningJobs()).To(BeEmpty())

			// The new controller must resume the same request and reject a competing one.
			r = newCoordinator()
			fs.Spec.Operation = &failover.OperationRequest{
				Mode: failover.OperationModePlanned, Target: failover.OperationTargetFailover, Token: token,
			}
			Expect(k8sClient.Update(ctx, fs)).To(Succeed())
			reconcile()
			Expect(meta.FindStatusCondition(fs.Status.Conditions, operationAcceptedCondition).Reason).To(Equal("OperationInProgress"))
			fs.Spec.Operation = fs.Status.Transition.Operation.DeepCopy()
			Expect(k8sClient.Update(ctx, fs)).To(Succeed())
			retry := nextJob("verify:1")
			Expect(retry.Name).NotTo(Equal(verify.Name))
			Expect(retry.Spec.Template.Spec.Containers[0].Env).To(Equal(verify.Spec.Template.Spec.Containers[0].Env))
			Expect(address(k8sClient)).To(Equal(primary))
			if failedVerifications > 1 {
				failVerification(retry)
				for range 6 {
					reconcile()
				}
				Expect(address(k8sClient)).To(Equal(primary))
				Expect(runningJobs()).To(BeEmpty())
				Expect(meta.IsStatusConditionTrue(fs.Status.Conditions, failover.ConditionActionFailed)).To(BeTrue())
				Expect(k8sClient.Get(ctx, eventKey, event)).To(Succeed())
				Expect(event.Status.Outcome).To(Equal(failover.EventOutcomeFailed))
				Expect(event.Status.FailedTargetVerification.JobName).To(Equal(verify.Name))
				Expect(event.Status.PreActionResults[verifyTargetActionIndex].JobName).To(Equal(retry.Name))
				return
			}
			succeed(retry)
		} else {
			succeed(verify)
		}

		Expect(k8sClient.Get(ctx, eventKey, event)).To(Succeed())
		Expect(k8sClient.Delete(ctx, event)).To(Succeed())
		for range 7 {
			reconcile()
			if fs.Status.Transition == nil {
				break
			}
		}
		Expect(fs.Status.Transition).To(BeNil())
		Expect(fs.Status.LastCompletedOperation.Mode).To(Equal(failover.OperationModeEmergency))
		Expect(fs.Status.PeerAliasesPending).To(BeTrue())
		Expect(address(k8sClient)).To(Equal(standby))
		Expect(address(peer.Client)).To(Equal(primary))
		Expect(peer.calls).To(BeZero())

		Expect(k8sClient.Get(ctx, eventKey, event)).To(Succeed())
		Expect(event.Status.Outcome).To(Equal(failover.EventOutcomeInProgress))
		Expect(event.Status.PeerAliasesDeferred).To(BeTrue())
		Expect(event.Status.EmergencyRecovery.Position).To(Equal(position))
		Expect(event.Status.EmergencyRecovery.ApprovedAt).NotTo(BeNil())
		Expect(event.Status.PreActionResults).To(HaveLen(5))

		r = newCoordinator()
		reconcile()
		Expect(k8sClient.Get(ctx, eventKey, event)).To(Succeed())
		Expect(event.Status.Outcome).To(Equal(failover.EventOutcomeSucceeded))
		Expect(event.Status.ActiveGenerationAfter).To(Equal(fs.Status.ActiveGeneration))
		if failedVerifications > 0 {
			Expect(event.Status.FailedTargetVerification).NotTo(BeNil())
			Expect(event.Status.FailedTargetVerification.JobName).To(Equal(verify.Name))
			Expect(event.Status.FailedTargetVerification.Status).To(Equal(failover.ActionStatusFailed))
		}

		fs.Spec.Operation = &failover.OperationRequest{
			Mode: failover.OperationModePlanned, Target: failover.OperationTargetPrimary, Token: fs.Status.OperationToken,
		}
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())
		reconcile()
		Expect(fs.Status.Transition).To(BeNil())
		Expect(fs.Status.PeerAliasesPending).To(BeTrue())
		Expect(address(k8sClient)).To(Equal(standby))
		fs.Spec.Operation = fs.Status.LastCompletedOperation.DeepCopy()
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())

		peer.unavailable = false
		reconcile()
		Expect(address(peer.Client)).To(Equal(standby))
		Expect(fs.Status.PeerAliasesPending).To(BeFalse())
	},
		Entry("with a successful first attempt", "emergency-postgres", 0),
		Entry("with one failed and one successful verification", "emergency-retry", 1),
		Entry("with two failed verifications", "emergency-repeat-failure", 2),
	)

	It("retains a terminating profile until its deferred peer alias points to the verified site", func() {
		ctx := context.Background()
		const name = "emergency-terminating"
		const primary = "writer-pri.example.test"
		const standby = "writer-fo.example.test"
		key := client.ObjectKey{Namespace: "default", Name: name}
		alias := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: key.Namespace, Annotations: map[string]string{aliasOwnerAnnotation: name}},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: primary},
		}
		peer := &emergencyAliasPeer{
			Client:      fake.NewClientBuilder().WithScheme(testScheme()).WithObjects(alias.DeepCopy()).Build(),
			unavailable: true,
		}
		alias.Spec.ExternalName = standby
		Expect(k8sClient.Create(ctx, alias)).To(Succeed())
		target := failover.ClusterTarget{PrimaryModeAddress: primary, FailoverModeAddress: standby}
		fs := &failover.FailoverService{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: key.Namespace, Finalizers: []string{finalizerName}},
			Spec: failover.FailoverServiceSpec{
				ServiceName: name, CoordinatorClusterID: "test-cluster",
				Ports: []failover.Port{{Name: "sql", Port: 5432}}, PrimaryCluster: target, FailoverCluster: target,
				Aliases: []failover.ExternalNameAlias{
					{Name: name, Cluster: "Local", PrimaryAddress: primary, FailoverAddress: standby},
					{Name: name, Cluster: failover.AliasPeer, PrimaryAddress: primary, FailoverAddress: standby},
				},
			},
		}
		Expect(k8sClient.Create(ctx, fs)).To(Succeed())
		active := true
		fs.Status.LastKnownFailoverActive = &active
		fs.Status.PeerAliasesPending = true
		Expect(k8sClient.Status().Update(ctx, fs)).To(Succeed())
		Expect(k8sClient.Delete(ctx, fs)).To(Succeed())

		r := newTestReconciler()
		r.AliasPeer = peer
		request := ctrl.Request{NamespacedName: key}
		_, err := r.Reconcile(ctx, request)
		Expect(err).To(MatchError(ContainSubstring("source Kubernetes API is unreachable")))
		Expect(k8sClient.Get(ctx, key, fs)).To(Succeed())
		Expect(fs.Finalizers).To(ContainElement(finalizerName))

		peer.unavailable = false
		_, err = r.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, fs)).To(Satisfy(apierrors.IsNotFound))
		Expect(peer.Client.Get(ctx, key, alias)).To(Succeed())
		Expect(alias.Spec.ExternalName).To(Equal(standby))
	})
})
