package console

import (
	"context"
	"testing"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSiteReadinessUsesOnlyTheNamedServiceAndSourceCluster(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := discoveryv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	profile := testProfile()
	namespace := profile.Namespace
	endpoints := func(name, source string, terminating bool) *discoveryv1.EndpointSlice {
		return &discoveryv1.EndpointSlice{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{
				"multicluster.kubernetes.io/service-name":   "rtp-fo",
				"multicluster.kubernetes.io/source-cluster": source,
			}},
			Endpoints: []discoveryv1.Endpoint{{
				Addresses: []string{"192.0.2.11"},
				Conditions: discoveryv1.EndpointConditions{
					Ready: ptr.To(true), Terminating: ptr.To(terminating),
				},
			}},
		}
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		endpoints("wrong-source", "primary", false), endpoints("terminating", "standby", true),
	).Build()
	s := Server{
		kube:    kube,
		siteIDs: map[string]string{"Failover": "standby"},
		readiness: map[client.ObjectKey]map[string]EndpointCheck{
			client.ObjectKeyFromObject(profile): {
				"Failover": {Namespace: namespace, Service: "rtp-fo", Imported: true, Cold: true},
			},
		},
	}
	ctx := context.Background()
	if got := s.observeSite(ctx, profile, "Failover", "Primary", ""); got.Readiness != "Standby" || got.ObservedAt == nil {
		t.Fatalf("inactive cold site = %+v", got)
	}
	if got := s.observeSite(ctx, profile, "Failover", "Primary", "Failover"); got.Readiness != "NotReady" {
		t.Fatalf("activating cold site = %+v", got)
	}
	if err := kube.Create(ctx, endpoints("ready", "standby", false)); err != nil {
		t.Fatal(err)
	}
	if got := s.observeSite(ctx, profile, "Failover", "Primary", "Failover"); got.Readiness != "Ready" || got.ObservedAt == nil {
		t.Fatalf("warm site = %+v", got)
	}
}
