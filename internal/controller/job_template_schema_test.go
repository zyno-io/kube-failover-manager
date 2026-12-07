package controller

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

var _ = Describe("Job template admission", func() {
	It("stores a template and both environment representations", func(ctx SpecContext) {
		profile := &failover.FailoverService{}
		Expect(json.Unmarshal([]byte(`{
			"metadata":{"name":"job-env-profile","namespace":"default"},
			"spec":{
				"serviceName":"job-env-profile",
				"ports":[{"name":"sql","port":5432}],
				"primaryCluster":{"primaryModeAddress":"pri.example.test","failoverModeAddress":"fo.example.test"},
				"failoverCluster":{
					"primaryModeAddress":"pri.example.test","failoverModeAddress":"fo.example.test",
					"onFailover":{
						"preActions":[{"name":"handoff","job":{
							"cluster":"Failover","template":"postgres/handoff","serviceAccountName":"handoff",
							"runbookConfigMap":"inventory","accessSecret":"access",
							"env":{"LOG_LEVEL":"info"}
						}}],
						"postActions":[{"name":"verify","job":{
							"cluster":"Failover","image":"fixture:1","env":[{"name":"LEGACY","value":"enabled"}]
						}}]
					}
				}
			}
		}`), profile)).To(Succeed())
		Expect(k8sClient.Create(ctx, profile)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			Expect(k8sClient.Delete(ctx, profile)).To(Succeed())
		})

		stored := &failover.FailoverService{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(profile), stored)).To(Succeed())
		hooks := stored.Spec.FailoverCluster.OnFailover
		Expect(hooks.PreActions[0].Job.Template).To(Equal("postgres/handoff"))
		Expect(hooks.PreActions[0].Job.Environment()).To(Equal([]failover.EnvVar{{Name: "LOG_LEVEL", Value: "info"}}))
		Expect(hooks.PostActions[0].Job.Environment()).To(Equal([]failover.EnvVar{{Name: "LEGACY", Value: "enabled"}}))

		for _, invalid := range []string{"", "Coordinator"} {
			hooks.PreActions[0].Job.Cluster = invalid
			Expect(apierrors.IsInvalid(k8sClient.Update(ctx, stored, client.DryRunAll))).To(BeTrue())
		}
		hooks.PreActions[0].Job.Cluster = failover.OperationTargetFailover
		hooks.PreActions[0].Job.Image = "override:1"
		Expect(apierrors.IsInvalid(k8sClient.Update(ctx, stored, client.DryRunAll))).To(BeTrue())
	})
})
