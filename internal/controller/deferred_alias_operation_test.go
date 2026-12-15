package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

var _ = Describe("Planned operations with deferred peer aliases", func() {
	It("requires an explicit opt-in, verifies locally with the peer down, and catches up after restart", func() {
		ctx := context.Background()
		const name = "deferred-media"
		const primary = "media-pri.example.test"
		const standby = "media-fo.example.test"
		alias := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: map[string]string{aliasOwnerAnnotation: name}},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: primary},
		}
		Expect(k8sClient.Create(ctx, alias)).To(Succeed())
		peer := &emergencyAliasPeer{Client: fake.NewClientBuilder().WithScheme(testScheme()).WithObjects(alias.DeepCopy()).Build()}
		step := failover.FailoverAction{Name: "verify-media", WaitReady: &failover.WaitReadyAction{Kind: "Deployment", Name: name}}
		target := failover.ClusterTarget{
			PrimaryModeAddress: primary, FailoverModeAddress: standby,
			OnFailover: &failover.TransitionActions{PreActions: []failover.FailoverAction{step}, PostActions: []failover.FailoverAction{step}},
		}
		labels := map[string]string{"app": name}
		witness := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: alias.Namespace},
			Spec: appsv1.DeploymentSpec{
				Replicas: new(int32),
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "witness", Image: "media:1"}}},
				},
			},
		}
		Expect(k8sClient.Create(ctx, witness)).To(Succeed())
		witness.Status.ObservedGeneration = witness.Generation
		Expect(k8sClient.Status().Update(ctx, witness)).To(Succeed())
		fs := &failover.FailoverService{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: alias.Namespace},
			Spec: failover.FailoverServiceSpec{
				ServiceName: name, CoordinatorClusterID: "test-cluster",
				Ports:          []failover.Port{{Name: "control", Port: 9100}},
				PrimaryCluster: target, FailoverCluster: target,
				Aliases: []failover.ExternalNameAlias{
					{Name: name, Cluster: "Local", PrimaryAddress: primary, FailoverAddress: standby},
					{Name: name, Cluster: failover.AliasPeer, PrimaryAddress: primary, FailoverAddress: standby},
				},
			},
		}
		Expect(k8sClient.Create(ctx, fs)).To(Succeed())
		key := client.ObjectKeyFromObject(fs)
		newCoordinator := func() *FailoverServiceReconciler {
			r := newTestReconciler()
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

		reconcile()
		fs.Spec.Operation = &failover.OperationRequest{
			Mode: failover.OperationModePlanned, Target: failover.OperationTargetFailover, Token: fs.Status.OperationToken,
			DeferPeerAliases: true,
		}
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())
		reconcile()
		Expect(meta.FindStatusCondition(fs.Status.Conditions, operationAcceptedCondition).Reason).To(Equal("InvalidProfile"))
		Expect(fs.Status.Transition).To(BeNil())
		Expect(address(k8sClient)).To(Equal(primary))

		peer.unavailable = true
		fs.Spec.AllowDeferredPeerAliases = true
		fs.Spec.Operation.DeferPeerAliases = false
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())
		reconcile()
		Expect(fs.Status.Transition).To(BeNil())
		Expect(address(k8sClient)).To(Equal(primary))

		calls := peer.calls
		fs.Spec.Operation.DeferPeerAliases = true
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())
		for range 16 {
			reconcile()
			if fs.Status.LastCompletedOperation != nil {
				break
			}
		}
		Expect(fs.Status.LastCompletedOperation).NotTo(BeNil())
		Expect(fs.Status.LastCompletedOperation.DeferPeerAliases).To(BeTrue())
		Expect(fs.Status.PeerAliasesPending).To(BeTrue())
		Expect(address(k8sClient)).To(Equal(standby))
		Expect(address(peer.Client)).To(Equal(primary))
		Expect(peer.calls).To(Equal(calls))

		r = newCoordinator()
		reconcile()
		Expect(fs.Status.PeerAliasesPending).To(BeTrue())
		peer.unavailable = false
		reconcile()
		Expect(fs.Status.PeerAliasesPending).To(BeFalse())
		Expect(address(peer.Client)).To(Equal(standby))
	})
})
