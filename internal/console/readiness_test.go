package console

import (
	"context"
	"errors"
	"testing"
	"time"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestSiteReadinessUsesOnlyTheNamedServiceAndSourceCluster(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := discoveryv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	profile := testProfile()
	key := client.ObjectKeyFromObject(profile)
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
					Ready: new(true), Terminating: new(terminating),
				},
			}},
		}
	}
	var endpointError error
	kube := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, kube client.WithWatch, objects client.ObjectList, opts ...client.ListOption) error {
			if endpointError != nil {
				return endpointError
			}
			return kube.List(ctx, objects, opts...)
		},
	}).WithObjects(
		endpoints("wrong-source", "primary", false), endpoints("terminating", "standby", true),
	).Build()
	s := Server{
		kube:    kube,
		siteIDs: map[string]string{"Failover": "standby"},
		readiness: map[client.ObjectKey]map[string]EndpointCheck{
			key: {
				"Failover": {Namespace: namespace, Service: "rtp-fo", Imported: true, Cold: true},
			},
		},
		readinessCache: make(map[endpointCheckKey]endpointSample),
	}
	ctx := context.Background()
	if got := s.observeSite(key, "Failover", "Primary", "", time.Now()); got.Readiness != "Unknown" || got.ObservedAt != nil {
		t.Fatalf("before sampling = %+v", got)
	}
	s.refreshReadiness(ctx)
	if got := s.observeSite(key, "Failover", "Primary", "", time.Now()); got.Readiness != "Standby" || got.ObservedAt == nil {
		t.Fatalf("inactive cold site = %+v", got)
	}
	if got := s.observeSite(key, "Failover", "Primary", "Failover", time.Now()); got.Readiness != readinessNotReady {
		t.Fatalf("activating cold site = %+v", got)
	}
	if err := kube.Create(ctx, endpoints("ready", "standby", false)); err != nil {
		t.Fatal(err)
	}
	s.refreshReadiness(ctx)
	ready := s.observeSite(key, "Failover", "Primary", "Failover", time.Now())
	if ready.Readiness != readinessReady || ready.ObservedAt == nil || ready.Stale {
		t.Fatalf("warm site = %+v", ready)
	}
	if got := s.observeSite(key, "Failover", "Primary", "Failover", ready.ObservedAt.Add(readinessMaxAge)); !got.Stale {
		t.Fatalf("aged observation = %+v", got)
	}
	endpointError = errors.New("endpoint list failed")
	s.refreshReadiness(ctx)
	failed := s.observeSite(key, "Failover", "Primary", "Failover", time.Now())
	if failed.Readiness != readinessReady || !failed.Stale || !failed.ObservedAt.Equal(ready.ObservedAt) {
		t.Fatalf("failed refresh discarded the last successful observation: %+v", failed)
	}
	endpointError = nil
	s.refreshReadiness(ctx)
	if got := s.observeSite(key, "Failover", "Primary", "Failover", time.Now()); got.Readiness != readinessReady || got.Stale {
		t.Fatalf("recovered observation = %+v", got)
	}
}
