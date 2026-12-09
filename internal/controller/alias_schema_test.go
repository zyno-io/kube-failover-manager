package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

var _ = Describe("Delegated alias admission", func() {
	It("appends only while idle and protects existing aliases", func() {
		peer := failover.ExternalNameAlias{
			Name: "talk-rtp-active", Cluster: failover.AliasPeer,
			PrimaryAddress: "primary.example.test", FailoverAddress: "standby.example.test",
		}
		local := peer
		local.Cluster = "Local"
		target := failover.ClusterTarget{
			PrimaryModeAddress: peer.PrimaryAddress, FailoverModeAddress: peer.FailoverAddress,
		}
		fs := &failover.FailoverService{
			ObjectMeta: metav1.ObjectMeta{Name: "alias-admission", Namespace: "default"},
			Spec: failover.FailoverServiceSpec{
				ServiceName: "alias-admission", CoordinatorClusterID: "test-cluster",
				Ports:          []failover.Port{{Name: "rtp", Port: 9100}},
				Aliases:        []failover.ExternalNameAlias{peer},
				PrimaryCluster: target, FailoverCluster: target,
			},
		}
		Expect(k8sClient.Create(ctx, fs)).To(Succeed())
		appendLocal := func() *failover.FailoverService {
			candidate := fs.DeepCopy()
			candidate.Spec.Aliases = append(candidate.Spec.Aliases, local)
			return candidate
		}
		try := func(candidate *failover.FailoverService) error {
			return k8sClient.Update(ctx, candidate, client.DryRunAll)
		}
		Expect(apierrors.IsInvalid(try(appendLocal()))).To(BeTrue())

		const token = "00000000-0000-0000-0000-000000000001"
		fs.Status.OperationToken = token
		Expect(k8sClient.Status().Update(ctx, fs)).To(Succeed())
		Expect(try(appendLocal())).To(Succeed())

		spec := appendLocal()
		spec.Spec.Operation = &failover.OperationRequest{Mode: "Planned", Target: "Failover", Token: token}
		Expect(apierrors.IsInvalid(try(spec))).To(BeTrue())
		fs.Spec.Operation = spec.Spec.Operation
		Expect(k8sClient.Update(ctx, fs)).To(Succeed())
		Expect(apierrors.IsInvalid(try(appendLocal()))).To(BeTrue())

		fs.Status.OperationToken = "00000000-0000-0000-0000-000000000002"
		fs.Status.PeerAliasesPending = true
		Expect(k8sClient.Status().Update(ctx, fs)).To(Succeed())
		Expect(apierrors.IsInvalid(try(appendLocal()))).To(BeTrue())
		fs.Status.PeerAliasesPending = false
		fs.Status.Transition = &failover.TransitionStatus{Phase: failover.PhaseExecutingPreActions}
		Expect(k8sClient.Status().Update(ctx, fs)).To(Succeed())
		Expect(apierrors.IsInvalid(try(appendLocal()))).To(BeTrue())
		fs.Status.Transition = nil
		Expect(k8sClient.Status().Update(ctx, fs)).To(Succeed())
		Expect(try(appendLocal())).To(Succeed())

		changed := fs.DeepCopy()
		changed.Spec.Aliases[0].PrimaryAddress = "wrong.example.test"
		Expect(apierrors.IsInvalid(try(changed))).To(BeTrue())
		changed.Spec.Aliases = []failover.ExternalNameAlias{local}
		Expect(apierrors.IsInvalid(try(changed))).To(BeTrue())
	})
})
