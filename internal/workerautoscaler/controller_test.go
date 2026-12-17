package workerautoscaler

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ca "k8s.io/autoscaler/cluster-autoscaler/cloudprovider/externalgrpc/protos"
	"k8s.io/client-go/kubernetes/fake"
	kubetesting "k8s.io/client-go/testing"
)

type fakeProvider struct {
	instance                   *Instance
	createError                error
	creates, deletes, detaches int
	attached, iso              bool
}

func (f *fakeProvider) Create(context.Context, Pool, Machine) (string, error) {
	f.creates++
	if f.createError != nil {
		return "", f.createError
	}
	return f.instance.ID, nil
}
func (f *fakeProvider) Lookup(context.Context, Pool, Machine) (*Instance, error) {
	return f.instance, nil
}
func (f *fakeProvider) BootMediaAttached(context.Context, Pool, Machine) (bool, error) {
	return f.iso, nil
}
func (f *fakeProvider) DetachBootMedia(context.Context, Machine) error {
	f.detaches++
	f.iso = false
	return nil
}
func (f *fakeProvider) VolumesAttached(context.Context, Machine) (bool, error) {
	return f.attached, nil
}
func (f *fakeProvider) Delete(context.Context, Machine) error { f.deletes++; return nil }

func testPool() Pool {
	resources := corev1.ResourceList{
		corev1.ResourceCPU:              resource.MustParse("3950m"),
		corev1.ResourceMemory:           resource.MustParse("7Gi"),
		corev1.ResourceEphemeralStorage: resource.MustParse("140Gi"),
		corev1.ResourcePods:             resource.MustParse("110"),
	}
	return Pool{
		ID: "edge-8g", Provider: "vultr", Region: "atl", Plan: "vc2-4c-8gb", PrivateCIDR: netip.MustParsePrefix("10.5.0.0/24"),
		VPCID: "vpc", FirewallGroupID: "firewall", ISOID: "iso", Max: 3, BootTimeoutSeconds: 600, MinAgeSeconds: 60,
		WorkerConfigSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Capacity:           resources, Allocatable: resources, Labels: map[string]string{"team": "edge"},
	}
}

func newFixture(t *testing.T) (*Controller, *fakeProvider, *fake.Clientset) {
	t.Helper()
	pool := testPool()
	client := fake.NewClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "inventory", Namespace: "infra"},
		Data: map[string]string{"inventory.json": `{"clusterID":"atl-edge","machines":[]}`}})
	provider := &fakeProvider{}
	store := ConfigMapStore{Client: client.CoreV1().ConfigMaps("infra"), Name: "inventory"}
	controller, err := New(Config{ClusterID: "atl-edge", MaxWorkers: 3, MaxBooting: 1, Pools: []Pool{pool}},
		store, client, map[string]Provider{"vultr": provider}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return controller, provider, client
}

func current(t *testing.T, c *Controller) Machine {
	t.Helper()
	state, _, err := c.state(t.Context())
	if err != nil || len(state.Machines) != 1 {
		t.Fatalf("expected one worker, state=%+v err=%v", state, err)
	}
	return state.Machines[0]
}

type bootstrapEnrollmentFixture struct {
	applies     int
	revocations int
}

func (f *bootstrapEnrollmentFixture) Prepare(context.Context, Pool, *Machine, Instance) (bool, error) {
	return true, nil
}

func (f *bootstrapEnrollmentFixture) Apply(context.Context, Pool, Machine, Instance) error {
	f.applies++
	return nil
}

func (f *bootstrapEnrollmentFixture) Revoke(context.Context, Pool, Machine) error {
	f.revocations++
	return nil
}

func TestBootstrapRevokedAfterApplyOrExpiry(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(strconv.FormatBool(expired), func(t *testing.T) {
			c, provider, _ := newFixture(t)
			enrollment := &bootstrapEnrollmentFixture{}
			c.enrollment = enrollment
			c.config.PauseRemoval = true
			ctx := t.Context()
			if err := c.increase(ctx, testPool().ID, 1); err != nil {
				t.Fatal(err)
			}
			provider.instance = &Instance{ID: "owned", Address: netip.MustParseAddr("10.5.0.10"), Active: true}
			if err := c.reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			state, version, err := c.state(ctx)
			if err != nil {
				t.Fatal(err)
			}
			expiration := time.Now().Add(time.Minute)
			if expired {
				expiration = time.Now().Add(-time.Second)
			}
			state.Machines[0].Bootstrap = Bootstrap{Expires: expiration, UserDataHash: "expected", Fingerprint: "pinned"}
			if err := c.store.Save(ctx, state, version); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if err := c.reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			machine := current(t, c)
			if enrollment.revocations != 1 || !machine.Bootstrap.Revoked || machine.Bootstrap.Fingerprint != "" {
				t.Fatal("expected exactly one revocation even with provider removal paused")
			}
			if expired && enrollment.applies != 0 || !expired && enrollment.applies != 1 {
				t.Fatal("expiry or revocation allowed an unexpected configuration apply")
			}
		})
	}
}

func TestRegisteredWorkerRequiresBootstrapProof(t *testing.T) {
	c, _, _ := newFixture(t)
	c.enrollment = &bootstrapEnrollmentFixture{}
	machine := Machine{Phase: booting}
	if err := c.verifyRegisteredBootstrap(&machine); err == nil {
		t.Fatal("accepted a worker before it had a bootstrap request")
	}
	machine.Bootstrap = Bootstrap{UserDataHash: "expected", Revoked: true}
	if err := c.verifyRegisteredBootstrap(&machine); err == nil {
		t.Fatal("accepted a worker after expiry without a verified config apply")
	}
	machine.ConfigApplied = true
	if err := c.verifyRegisteredBootstrap(&machine); err != nil {
		t.Fatal(err)
	}
}

func TestAmbiguousCreateResumesByLookupAndCountsAgainstBudget(t *testing.T) {
	c, provider, _ := newFixture(t)
	ctx := t.Context()
	pool := testPool().ID
	if err := c.increase(ctx, pool, 1); err != nil {
		t.Fatal(err)
	}
	provider.createError = errors.New("response lost")
	if err := c.reconcile(ctx); err == nil {
		t.Fatal("ambiguous create returned success")
	}
	if got := current(t, c); got.Phase != creating || got.InstanceID != "" {
		t.Fatalf("unexpected persisted request: %+v", got)
	}
	if err := c.increase(ctx, pool, 3); !errors.Is(err, errLimit) {
		t.Fatalf("missing capacity limit: %v", err)
	}
	restarted, err := New(c.config, c.store, c.kube, c.providers, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if provider.creates != 1 || current(t, restarted).Reason != "CreateUnconfirmed" {
		t.Fatal("ambiguous create was not held")
	}
	provider.instance = &Instance{ID: "vultr-instance"}
	if err := restarted.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := current(t, restarted); got.Phase != booting || got.InstanceID != provider.instance.ID {
		t.Fatalf("bad recovery %+v", got)
	}
	if provider.creates != 1 {
		t.Fatalf("made %d creates", provider.creates)
	}
}

func TestRejectedCreateRetriesAfterRestartAndDelay(t *testing.T) {
	c, provider, _ := newFixture(t)
	ctx := t.Context()
	if err := c.increase(ctx, testPool().ID, 1); err != nil {
		t.Fatal(err)
	}
	provider.createError = ErrCreateRejected
	if err := c.reconcile(ctx); !errors.Is(err, ErrCreateRejected) {
		t.Fatalf("expected a recorded rejection, got %v", err)
	}
	rejected := current(t, c)
	if rejected.Phase != queued || rejected.Reason != createRejectedReason {
		t.Fatalf("expected a queued request after rejection, got %+v", rejected)
	}
	restarted, err := New(c.config, c.store, c.kube, c.providers, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	provider.createError = nil
	provider.instance = &Instance{ID: "owned"}
	if err := restarted.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if provider.creates != 1 {
		t.Fatal("retried before the persistent delay elapsed")
	}
	if err := restarted.updateInventory(ctx, func(state *State) (bool, error) {
		state.Machines[0].Since = time.Now().Add(-createRejectedRetryDelay)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := restarted.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	got := current(t, restarted)
	if provider.creates != 2 || got.ID != rejected.ID || got.Phase != booting || got.InstanceID != provider.instance.ID {
		t.Fatalf("expected the same request to advance after retry, got %+v", got)
	}
}

func TestDiskBootAndProviderIDBeforeRemovingStartupTaint(t *testing.T) {
	c, provider, client := newFixture(t)
	events := make(chan ScaleEvent, 2)
	c.events = events
	ctx := t.Context()
	p := testPool()
	const instanceID = "eaedb42b-51dc-4ecb-a0c1-e68aad162c8f"
	const driver = "block.csi.vultr.com"
	p.CSI = &CSIConfig{Driver: driver, TopologyKey: "region", TopologyValue: "ATL", VolumeLimit: 11}
	p.Labels["region"] = "ATL"
	c.config.Pools = []Pool{p}
	if err := c.increase(ctx, p.ID, 1); err != nil {
		t.Fatal(err)
	}
	provider.iso = true
	provider.instance = &Instance{ID: instanceID, Address: netip.MustParseAddr("10.5.0.10"), Active: true}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	m := current(t, c)
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: m.Name, UID: "expected", Labels: map[string]string{PoolLabel: p.ID, "team": "edge"}},
		Spec:       corev1.NodeSpec{PodCIDR: "10.80.0.0/24", Taints: []corev1.Taint{{Key: StartupTaint, Effect: corev1.TaintEffectNoSchedule}}},
		Status: corev1.NodeStatus{
			NodeInfo:    corev1.NodeSystemInfo{BootID: "iso-boot"},
			Allocatable: p.Allocatable,
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Addresses:   []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.5.0.10"}},
		},
	}
	nodes := client.CoreV1().Nodes()
	if _, err := nodes.Create(ctx, node, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if err := c.reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := current(t, c); got.Phase != booting || provider.detaches != 1 {
		t.Fatalf("worker admitted before disk reboot: %+v", got)
	}
	node, err := nodes.Get(ctx, m.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if node.Labels[VerifiedInstanceLabel] != "" || node.Labels[VerifiedRegionLabel] != "" {
		t.Fatal("CSI identity was published before disk boot")
	}
	node.Status.NodeInfo.BootID = "disk-boot"
	if _, err := nodes.UpdateStatus(ctx, node, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	node, err = nodes.Get(ctx, m.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if node.Labels[VerifiedInstanceLabel] != instanceID || node.Labels[VerifiedRegionLabel] != "atl" ||
		node.Spec.ProviderID != "vultr://"+instanceID || !hasStartupTaint(node) {
		t.Fatalf("CSI must receive the verified identity before admission: %+v", node.Labels)
	}
	node.Labels["region"] = "ATL"
	if _, err := nodes.Update(ctx, node, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := current(t, c); got.Phase != booting || len(events) != 0 {
		t.Fatalf("worker admitted before CSI registration: %+v", got)
	}
	if _, err := client.StorageV1().CSINodes().Create(ctx, &storagev1.CSINode{
		ObjectMeta: metav1.ObjectMeta{Name: m.Name},
		Spec: storagev1.CSINodeSpec{Drivers: []storagev1.CSINodeDriver{{
			Name: driver, NodeID: instanceID, TopologyKeys: []string{"region"},
			Allocatable: &storagev1.VolumeNodeResources{Count: &p.CSI.VolumeLimit},
		}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := c.reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	node, err = nodes.Get(ctx, m.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if current(t, c).Phase != ready || node.Spec.ProviderID != "vultr://"+instanceID || hasStartupTaint(node) {
		t.Fatalf("worker failed admission: %+v", node.Spec)
	}
	assertSingleScaleEvent(t, events, ScaleEvent{Cluster: c.config.ClusterID, Pool: p.ID, Worker: m.Name, Direction: "up"})
}

func TestDeleteWaitsForPodsAndBothStorageAuthorities(t *testing.T) {
	c, provider, client := newFixture(t)
	events := make(chan ScaleEvent, 2)
	c.events = events
	ctx := t.Context()
	p := testPool()
	if err := c.increase(ctx, p.ID, 1); err != nil {
		t.Fatal(err)
	}
	state, version, err := c.state(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := &state.Machines[0]
	m.Phase, m.NodeUID, m.InstanceID, m.Since = ready, "expected", "owned", time.Now().Add(-time.Hour)
	if err := c.store.Save(ctx, state, version); err != nil {
		t.Fatal(err)
	}
	provider.instance = &Instance{ID: m.InstanceID}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: m.Name, UID: m.NodeUID, Labels: map[string]string{PoolLabel: p.ID}},
		Spec:       corev1.NodeSpec{ProviderID: m.providerID(), Unschedulable: true},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}
	if _, err := client.CoreV1().Nodes().Create(ctx, node, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	pods := client.CoreV1().Pods("work")
	if _, err := pods.Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "terminating", Namespace: "work"},
		Spec: corev1.PodSpec{NodeName: m.Name}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	target := nodeRef{Name: m.Name, ProviderID: m.providerID()}
	if err := c.remove(ctx, p.ID, target); !errors.Is(err, errUnsafe) {
		t.Fatalf("pod did not block removal: %v", err)
	}
	if err := pods.Delete(ctx, "terminating", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	finished := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "completed-job", Namespace: "work"},
		Spec:       corev1.PodSpec{NodeName: m.Name, Containers: []corev1.Container{{Name: "job"}}},
		Status: corev1.PodStatus{Phase: corev1.PodSucceeded, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "job", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}},
		}}},
	}
	if _, err := pods.Create(ctx, finished, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	attachments := client.StorageV1().VolumeAttachments()
	if _, err := attachments.Create(ctx, &storagev1.VolumeAttachment{ObjectMeta: metav1.ObjectMeta{Name: "still-mounted"},
		Spec: storagev1.VolumeAttachmentSpec{NodeName: m.Name}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.remove(ctx, p.ID, target); !errors.Is(err, errUnsafe) {
		t.Fatalf("volume attachment did not block: %v", err)
	}
	if err := attachments.Delete(ctx, "still-mounted", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.remove(ctx, p.ID, target); err != nil {
		t.Fatal(err)
	}
	if err := c.remove(ctx, p.ID, target); err != nil {
		t.Fatalf("replayed delete: %v", err)
	}
	provider.attached = true
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if provider.deletes != 0 || current(t, c).Reason != "VultrVolumeStillAttached" {
		t.Fatal("Vultr attachment did not block deletion")
	}
	provider.attached = false
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if provider.deletes != 1 {
		t.Fatalf("provider delete calls: %d", provider.deletes)
	}
	if _, err := client.CoreV1().Nodes().Get(ctx, m.Name, metav1.GetOptions{}); err != nil {
		t.Fatal("Node removed before provider absence:", err)
	}
	if len(events) != 0 {
		t.Fatal("reported scale-down before provider confirmed absence")
	}
	provider.instance = nil
	conflict := true
	client.PrependReactor("update", "configmaps", func(kubetesting.Action) (bool, runtime.Object, error) {
		if !conflict {
			return false, nil, nil
		}
		conflict = false
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, "inventory", errors.New("stale version"))
	})
	if err := c.reconcile(ctx); !apierrors.IsConflict(err) || len(events) != 0 {
		t.Fatalf("reported scale-down before inventory commit: %v", err)
	}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	final, _, err := c.state(ctx)
	if err != nil || len(final.Machines) != 0 {
		t.Fatalf("deletion did not finish: %+v %v", final, err)
	}
	assertSingleScaleEvent(t, events, ScaleEvent{Cluster: c.config.ClusterID, Pool: p.ID, Worker: m.Name, Direction: "down"})
}

func assertSingleScaleEvent(t *testing.T, events <-chan ScaleEvent, want ScaleEvent) {
	t.Helper()
	select {
	case got := <-events:
		if got != want || len(events) != 0 {
			t.Fatalf("expected exactly one scale event %+v, got %+v with %d more", want, got, len(events))
		}
	default:
		t.Fatalf("missing scale event %+v", want)
	}
}

func TestScaleEventDoesNotWaitForQueueSpace(t *testing.T) {
	c, _, _ := newFixture(t)
	events := make(chan ScaleEvent, 1)
	c.events = events
	events <- ScaleEvent{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.emitScaleEvent(Machine{Name: "test-worker"}, "up")
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		<-events
		t.Fatal("full notification queue blocked reconciliation")
	}
}

func TestTemplateUsesConfiguredAllocatableAndPoolLabelsAtZero(t *testing.T) {
	c, _, _ := newFixture(t)
	api := &cloudProvider{controller: c}
	p := testPool()
	response, err := api.NodeGroupTemplateNodeInfo(t.Context(), &ca.NodeGroupTemplateNodeInfoRequest{Id: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	var node corev1.Node
	if err := node.Unmarshal(response.GetNodeBytes()); err != nil {
		t.Fatal(err)
	}
	if node.Labels[PoolLabel] != p.ID || node.Labels["team"] != "edge" ||
		node.Status.Allocatable.Cpu().MilliValue() != 3950 || hasStartupTaint(&node) {
		b, _ := json.Marshal(node)
		t.Fatal("invalid scale-from-zero template " + string(b))
	}
}

func TestWorkerPatchRejectsControlPlaneAndIncludesStartupTaint(t *testing.T) {
	p := testPool()
	for index, kind := range []string{"controlplane", "worker"} {
		config := []byte("version: v1alpha1\nmachine:\n  type: " + kind + "\n")
		patch, err := workerPatch(config, p, Machine{Name: "kfm-" + strconv.Itoa(index)})
		if kind == "controlplane" {
			if err == nil {
				t.Fatal("accepted control-plane config")
			}
			continue
		}
		if err != nil || len(patch) == 0 {
			t.Fatalf("worker patch failed: %v", err)
		}
	}
}

func TestScaleUpRetriesConfirmedInventoryConflict(t *testing.T) {
	c, provider, client := newFixture(t)
	updates := 0
	client.PrependReactor("update", "configmaps", func(kubetesting.Action) (bool, runtime.Object, error) {
		updates++
		if updates == 1 {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, "inventory", errors.New("another request committed"))
		}
		return false, nil, nil
	})
	if err := c.increase(t.Context(), testPool().ID, 1); err != nil {
		t.Fatal(err)
	}
	if got := current(t, c); got.Phase != queued || updates != 2 || provider.creates != 0 {
		t.Fatalf("inventory conflict did not retry exactly the pure intent update: %+v, updates=%d", got, updates)
	}
}

func TestAutoscalerFindsUnregisteredWorkerByProviderID(t *testing.T) {
	c, provider, _ := newFixture(t)
	ctx := t.Context()
	if err := c.increase(ctx, testPool().ID, 1); err != nil {
		t.Fatal(err)
	}
	provider.instance = &Instance{ID: "unregistered"}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	api := &cloudProvider{controller: c}
	id := current(t, c).providerID()
	response, err := api.NodeGroupForNode(ctx, &ca.NodeGroupForNodeRequest{Node: &ca.ExternalGrpcNode{
		Name: id, ProviderID: id,
	}})
	if err != nil || response.GetNodeGroup().GetId() != testPool().ID {
		t.Fatalf("upstream synthetic node was not mapped to the pending pool: %v %v", response, err)
	}
}

func TestReclaimOfTimedOutUnregisteredWorkerStopsOnLateRegistration(t *testing.T) {
	c, provider, client := newFixture(t)
	ctx := t.Context()
	p := testPool()
	if err := c.increase(ctx, p.ID, 1); err != nil {
		t.Fatal(err)
	}
	provider.instance = &Instance{ID: "never-registered"}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	state, version, err := c.state(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := &state.Machines[0]
	synthetic := nodeRef{Name: m.providerID(), ProviderID: m.providerID()}
	if err := c.remove(ctx, p.ID, synthetic); !errors.Is(err, errUnsafe) {
		t.Fatalf("pre-deadline removal was accepted: %v", err)
	}
	m.Since = time.Now().Add(-p.timeout() - time.Minute)
	if err := c.store.Save(ctx, state, version); err != nil {
		t.Fatal(err)
	}
	if err := c.remove(ctx, p.ID, synthetic); err != nil {
		t.Fatal(err)
	}
	nodes := client.CoreV1().Nodes()
	if _, err := nodes.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: m.Name, UID: "late-uid"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if provider.deletes != 0 || current(t, c).Phase != abandoning {
		t.Fatal("late registration did not block reclamation")
	}
	if err := nodes.Delete(ctx, m.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if provider.deletes != 1 {
		t.Fatalf("provider delete was called %d times", provider.deletes)
	}
	provider.instance = nil
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	final, _, err := c.state(ctx)
	if err != nil || len(final.Machines) != 0 {
		t.Fatalf("reclamation did not release inventory: %+v %v", final, err)
	}
}

func TestAutoscalerCanQueueASecondWorkerReclamation(t *testing.T) {
	c, _, client := newFixture(t)
	ctx := t.Context()
	pool := testPool()
	if err := c.increase(ctx, pool.ID, 2); err != nil {
		t.Fatal(err)
	}
	state, version, err := c.state(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nodes := client.CoreV1().Nodes()
	for index := range state.Machines {
		m := &state.Machines[index]
		m.Phase, m.NodeUID, m.InstanceID, m.Since = ready, types.UID(m.ID), m.ID, time.Now().Add(-time.Hour)
		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: m.Name, UID: m.NodeUID, Labels: map[string]string{PoolLabel: pool.ID}},
			Spec:       corev1.NodeSpec{ProviderID: m.providerID(), Unschedulable: true},
			Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
		}
		if _, err := nodes.Create(ctx, node, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.store.Save(ctx, state, version); err != nil {
		t.Fatal(err)
	}
	for _, m := range state.Machines {
		if err := c.remove(ctx, pool.ID, nodeRef{Name: m.Name, ProviderID: m.providerID()}); err != nil {
			t.Fatal(err)
		}
	}
	accepted, _, err := c.state(ctx)
	if err != nil || accepted.target(pool.ID) != 0 ||
		accepted.Machines[0].Phase != deleting || accepted.Machines[1].Phase != removalQueued {
		t.Fatalf("expected one active and one queued commitment: %+v %v", accepted, err)
	}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if current(t, c).Phase != removalQueued {
		t.Fatal("second worker advanced before the first removal finished")
	}
	if err := c.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if current(t, c).Phase != deleting {
		t.Fatal("second worker was not promoted after first removal")
	}
}
