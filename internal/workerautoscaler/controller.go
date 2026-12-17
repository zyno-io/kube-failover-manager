package workerautoscaler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

var (
	errGroup  = errors.New("unknown worker group")
	errLimit  = errors.New("worker capacity limit or pause")
	errUnsafe = errors.New("worker lifecycle precondition failed")
)

const (
	createRejectedRetryDelay = time.Minute
	createRejectedReason     = "CreateRejected"
)

type Controller struct {
	config     Config
	store      Store
	kube       kubernetes.Interface
	providers  map[string]Provider
	enrollment Enrollment
	events     chan<- ScaleEvent
}

// ScaleEvent describes a completed elastic worker change.
type ScaleEvent struct {
	Cluster, Pool, Worker, Direction string
}

func New(config Config, store Store, kube kubernetes.Interface, providers map[string]Provider, enrollment Enrollment,
	events chan<- ScaleEvent,
) (*Controller, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	for _, pool := range config.Pools {
		if providers[pool.Provider] == nil {
			return nil, fmt.Errorf("provider %q is not installed", pool.Provider)
		}
	}
	return &Controller{config: config, store: store, kube: kube, providers: providers, enrollment: enrollment, events: events}, nil
}

func (c *Controller) pool(id string) (Pool, error) {
	for _, pool := range c.config.Pools {
		if pool.ID == id {
			return pool, nil
		}
	}
	return Pool{}, errGroup
}

func (c *Controller) state(ctx context.Context) (State, string, error) {
	state, version, err := c.store.Read(ctx)
	if err != nil {
		return State{}, "", err
	}
	if state.ClusterID != c.config.ClusterID {
		return State{}, "", fmt.Errorf("inventory belongs to a different cluster")
	}
	names, instances := make(map[string]bool), make(map[string]bool)
	for _, machine := range state.Machines {
		pool, err := c.pool(machine.Pool)
		id, invalidID := uuid.Parse(machine.ID)
		if err != nil || invalidID != nil || machine.Name != machineName(pool.ID, id) ||
			pool.Provider != machine.Provider || pool.revision() != machine.Revision || names[machine.Name] ||
			(machine.InstanceID != "" && instances[machine.InstanceID]) {
			return State{}, "", fmt.Errorf("inventory contains a mismatched, changed or duplicate worker request")
		}
		names[machine.Name] = true
		instances[machine.InstanceID] = true
	}
	return state, version, nil
}

func machineName(pool string, id uuid.UUID) string { return "kfm-" + pool + "-" + id.String()[:18] }

// Retry a known Kubernetes CAS rejection. Never replay an ambiguous API
// response or a mutation that contacts the cloud provider.
func (c *Controller) updateInventory(ctx context.Context, mutate func(*State) (bool, error)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		state, version, err := c.state(ctx)
		if err != nil {
			return err
		}
		changed, err := mutate(&state)
		if err != nil || !changed {
			return err
		}
		return c.store.Save(ctx, state, version)
	})
}

func (c *Controller) increase(ctx context.Context, id string, delta int) error {
	pool, err := c.pool(id)
	if err != nil {
		return err
	}
	return c.updateInventory(ctx, func(state *State) (bool, error) {
		if delta <= 0 || c.config.PauseGrowth || delta > pool.Max-state.target(id) ||
			delta > c.config.MaxWorkers-len(state.Machines) {
			return false, errLimit
		}
		for range delta {
			key, err := uuid.NewRandom()
			if err != nil {
				return false, err
			}
			state.Machines = append(state.Machines, Machine{
				ID: key.String(), Pool: pool.ID, Provider: pool.Provider, Revision: pool.revision(),
				Name: machineName(pool.ID, key), Phase: queued, Since: time.Now(),
			})
		}
		return true, nil
	})
}

func (c *Controller) decrease(ctx context.Context, id string, count int) error {
	pool, err := c.pool(id)
	if err != nil {
		return err
	}
	return c.updateInventory(ctx, func(state *State) (bool, error) {
		if count <= 0 || state.target(id)-count < pool.Min {
			return false, errLimit
		}
		remaining := count
		for i := len(state.Machines) - 1; i >= 0 && remaining > 0; i-- {
			m := state.Machines[i]
			if m.Pool == id && m.Phase == queued {
				state.Machines = slices.Delete(state.Machines, i, i+1)
				remaining--
			}
		}
		if remaining != 0 {
			return false, fmt.Errorf("%w: only queued requests can be canceled", errUnsafe)
		}
		return true, nil
	})
}

type nodeRef struct{ Name, ProviderID string }

func (c *Controller) remove(ctx context.Context, id string, ref nodeRef) error {
	pool, err := c.pool(id)
	if err != nil {
		return err
	}
	return c.updateInventory(ctx, func(state *State) (bool, error) {
		index := slices.IndexFunc(state.Machines, func(m Machine) bool {
			return m.Pool == id && m.InstanceID != "" && m.providerID() == ref.ProviderID &&
				(m.Name == ref.Name || m.providerID() == ref.Name)
		})
		if index == -1 {
			return false, fmt.Errorf("%w: candidate is not owned by group", errUnsafe)
		}
		m := &state.Machines[index]
		if m.removing() {
			return false, nil
		}
		if c.config.PauseRemoval {
			return false, errLimit
		}
		if ref.Name == ref.ProviderID {
			if m.Phase != booting || time.Since(m.Since) <= pool.timeout() {
				return false, fmt.Errorf("%w: worker has not exceeded its boot deadline", errUnsafe)
			}
			if err := c.unregisteredSafe(ctx, *m); err != nil {
				return false, fmt.Errorf("%w: %v", errUnsafe, err)
			}
			requestRemoval(state.Machines, m, abandoning, abandonQueued)
			return true, nil
		}
		if state.target(id)-1 < pool.Min {
			return false, errLimit
		}
		if m.Phase != ready || time.Since(m.Since) < time.Duration(pool.MinAgeSeconds)*time.Second {
			return false, fmt.Errorf("%w: the worker has not reached its minimum Ready age", errUnsafe)
		}
		if err := c.drained(ctx, pool, *m); err != nil {
			return false, fmt.Errorf("%w: %v", errUnsafe, err)
		}
		if err := c.deletionFloor(ctx, pool, *m, *state); err != nil {
			return false, fmt.Errorf("%w: %v", errUnsafe, err)
		}
		requestRemoval(state.Machines, m, deleting, removalQueued)
		return true, nil
	})
}

// CA can submit another drain after the prior target change is visible. Keep
// the accepted intent while serializing destructive provider work.
func requestRemoval(machines []Machine, m *Machine, active, waiting phase) {
	next := active
	if slices.ContainsFunc(machines, Machine.removing) {
		next = waiting
	}
	m.Phase, m.Reason = next, ""
}

func (c *Controller) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := c.reconcile(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("Worker reconciliation blocked", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Controller) reconcile(ctx context.Context) error {
	state, version, err := c.state(ctx)
	if err != nil {
		return err
	}
	inFlight := 0
	removalInProgress := slices.ContainsFunc(state.Machines, Machine.removalStarted)
	for _, m := range state.Machines {
		if m.Phase == creating || m.Phase == booting || m.Phase == admitting {
			inFlight++
		}
	}
	for index := range state.Machines {
		m := &state.Machines[index]
		pool, err := c.pool(m.Pool)
		if err != nil {
			return err
		}
		provider := c.providers[pool.Provider]
		if m.bootstrapPending() && (m.ConfigApplied || m.removing() || !m.Bootstrap.Expires.After(time.Now()) ||
			(m.Phase == booting && time.Since(m.Since) > pool.timeout())) {
			previous := *m
			if err := c.revokeBootstrap(ctx, pool, m); err != nil {
				m.Reason = "BootstrapRevocationBlocked"
				slog.Warn("Worker bootstrap revocation blocked", "machine", m.Name, "error", err)
			}
			if previous != *m {
				return c.store.Save(ctx, state, version)
			}
			continue
		}
		if m.Phase == removalQueued || m.Phase == abandonQueued {
			if removalInProgress || c.config.PauseRemoval {
				continue
			}
			if m.Phase == abandonQueued {
				m.Phase = abandoning
			} else {
				m.Phase = deleting
			}
			return c.store.Save(ctx, state, version)
		}
		if m.Phase == queued {
			if inFlight >= c.config.MaxBooting || c.config.PauseGrowth ||
				(m.Reason == createRejectedReason && time.Since(m.Since) < createRejectedRetryDelay) {
				continue
			}
			return c.createWorker(ctx, pool, provider, state, version, m)
		}
		previous := *m
		remove, err := c.reconcileMachine(ctx, pool, provider, m, state)
		if err != nil {
			m.Reason = "ReconciliationBlocked"
			slog.Warn("Worker blocked", "machine", m.Name, "pool", pool.ID, "phase", m.Phase, "error", err)
		}
		if remove || previous != *m {
			return c.saveWorkerResult(ctx, state, version, index, previous.Phase, remove)
		}
	}
	return nil
}

func (c *Controller) saveWorkerResult(ctx context.Context, state State, version string, index int, previous phase, remove bool) error {
	machine := state.Machines[index]
	if remove {
		state.Machines = slices.Delete(state.Machines, index, index+1)
	}
	if err := c.store.Save(ctx, state, version); err != nil {
		return err
	}
	switch {
	case remove && previous == deleting:
		c.emitScaleEvent(machine, "down")
	case !remove && previous == admitting && machine.Phase == ready:
		c.emitScaleEvent(machine, "up")
	}
	return nil
}

func (c *Controller) emitScaleEvent(m Machine, direction string) {
	event := ScaleEvent{Cluster: c.config.ClusterID, Pool: m.Pool, Worker: m.Name, Direction: direction}
	slog.Info("Worker scaling completed", "cluster", event.Cluster, "pool", event.Pool, "worker", event.Worker, "direction", event.Direction)
	if c.events != nil {
		select {
		case c.events <- event:
		default:
			slog.Warn("Worker scale notification queue full", "worker", event.Worker, "direction", event.Direction)
		}
	}
}

func (c *Controller) createWorker(ctx context.Context, pool Pool, provider Provider, state State, version string, m *Machine) error {
	m.Phase, m.Since, m.Reason = creating, time.Now(), ""
	// Commit the create intent before calling the provider. Recover an
	// uncertain result by inventory lookup.
	if err := c.store.Save(ctx, state, version); err != nil {
		return err
	}
	id, err := provider.Create(ctx, pool, *m)
	if errors.Is(err, ErrCreateRejected) {
		if saveErr := c.requeueRejectedCreate(ctx, *m); saveErr != nil {
			return errors.Join(err, saveErr)
		}
		return fmt.Errorf("%s create will retry: %w", m.Name, err)
	}
	if err != nil {
		return fmt.Errorf("%s create outcome requires provider reconciliation: %w", m.Name, err)
	}
	return c.recordCreated(ctx, *m, id)
}

func (c *Controller) requeueRejectedCreate(ctx context.Context, rejected Machine) error {
	return c.updateInventory(ctx, func(state *State) (bool, error) {
		for index := range state.Machines {
			m := &state.Machines[index]
			if m.ID == rejected.ID && m.Phase == creating && m.Since.Equal(rejected.Since) && m.InstanceID == "" {
				m.Phase, m.Since, m.Reason = queued, time.Now(), createRejectedReason
				return true, nil
			}
		}
		return false, fmt.Errorf("create intent changed before rejection was recorded")
	})
}

func (c *Controller) recordCreated(ctx context.Context, machine Machine, id string) error {
	state, version, err := c.state(ctx)
	if err != nil {
		return err
	}
	for index := range state.Machines {
		m := &state.Machines[index]
		if m.ID == machine.ID && m.Phase == creating {
			m.InstanceID, m.Phase, m.Reason = id, booting, ""
			return c.store.Save(ctx, state, version)
		}
	}
	return fmt.Errorf("create intent changed before provider ID was recorded")
}

func (c *Controller) reconcileMachine(ctx context.Context, p Pool, provider Provider, m *Machine, state State) (bool, error) {
	if m.Phase == ready {
		return false, nil
	}
	instance, err := provider.Lookup(ctx, p, *m)
	if err != nil {
		return false, err
	}
	switch m.Phase {
	case creating:
		if instance == nil {
			m.Reason = "CreateUnconfirmed"
			return false, nil
		}
		m.InstanceID, m.Phase, m.Reason = instance.ID, booting, ""
	case booting, admitting:
		if instance == nil || !instance.Active || !p.PrivateCIDR.Contains(instance.Address) {
			m.Reason = "WaitingForPrivateInstance"
			if time.Since(m.Since) > p.timeout() {
				m.Reason = "BootTimedOut"
			}
			return false, nil
		}
		return false, c.enroll(ctx, p, provider, m, *instance)
	case deleting, abandoning:
		return c.reconcileRemoval(ctx, p, provider, m, state, instance != nil)
	default:
		return false, fmt.Errorf("unknown worker lifecycle phase %q", m.Phase)
	}
	return false, nil
}

func (c *Controller) reconcileRemoval(
	ctx context.Context, p Pool, provider Provider, m *Machine, state State, exists bool,
) (bool, error) {
	// The synthetic CA Node has no Kubernetes UID. A late registration
	// must be verified separately before reclaiming this inventory record.
	if m.Phase == abandoning {
		if err := c.unregisteredSafe(ctx, *m); err != nil {
			return false, err
		}
		if !exists {
			return true, nil
		}
	} else if !exists {
		return c.removeNode(ctx, *m)
	}
	if c.config.PauseRemoval {
		m.Reason = "RemovalPaused"
		return false, nil
	}
	attached, err := provider.VolumesAttached(ctx, *m)
	if err != nil {
		return false, err
	}
	if attached {
		m.Reason = "VultrVolumeStillAttached"
		return false, nil
	}
	if m.Phase == abandoning {
		if err := c.unregisteredSafe(ctx, *m); err != nil {
			return false, err
		}
	} else {
		if err := c.deletionFloor(ctx, p, *m, state); err != nil {
			return false, err
		}
		if err := c.drained(ctx, p, *m); err != nil {
			return false, err
		}
	}
	m.Reason = "WaitingForProviderDeletion"
	return false, provider.Delete(ctx, *m)
}

func nodeReady(node *corev1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

func (c *Controller) deletionFloor(ctx context.Context, p Pool, target Machine, state State) error {
	remaining := 0
	for _, m := range state.Machines {
		if m.ID == target.ID || m.Pool != p.ID || m.Phase != ready {
			continue
		}
		node, err := c.kube.CoreV1().Nodes().Get(ctx, m.Name, metav1.GetOptions{})
		if err == nil && node.UID == m.NodeUID && node.Spec.ProviderID == m.providerID() &&
			!node.Spec.Unschedulable && nodeReady(node) {
			remaining++
		}
	}
	if remaining < p.Min {
		return fmt.Errorf("ready worker floor would be violated")
	}
	return nil
}

func (c *Controller) removeNode(ctx context.Context, m Machine) (bool, error) {
	err := c.kube.CoreV1().Nodes().Delete(ctx, m.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &m.NodeUID},
	})
	if err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	return true, nil
}
