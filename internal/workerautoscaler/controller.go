package workerautoscaler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var (
	errGroup  = errors.New("unknown worker group")
	errLimit  = errors.New("worker capacity limit or pause")
	errUnsafe = errors.New("worker lifecycle precondition failed")
)

type Controller struct {
	config     Config
	store      Store
	kube       kubernetes.Interface
	providers  map[string]Provider
	enrollment Enrollment
	mu         sync.Mutex
}

func New(config Config, store Store, kube kubernetes.Interface, providers map[string]Provider, enrollment Enrollment) (*Controller, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	for _, pool := range config.Pools {
		if providers[pool.Provider] == nil {
			return nil, fmt.Errorf("provider %q is not installed", pool.Provider)
		}
	}
	return &Controller{config: config, store: store, kube: kube, providers: providers, enrollment: enrollment}, nil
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

func (c *Controller) increase(ctx context.Context, id string, delta int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	pool, err := c.pool(id)
	if err != nil {
		return err
	}
	state, version, err := c.state(ctx)
	if err != nil {
		return err
	}
	if delta <= 0 || c.config.PauseGrowth || delta > pool.Max-state.target(id) ||
		delta > c.config.MaxWorkers-len(state.Machines) {
		return errLimit
	}
	for range delta {
		key, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		state.Machines = append(state.Machines, Machine{
			ID: key.String(), Pool: pool.ID, Provider: pool.Provider, Revision: pool.revision(), Name: machineName(pool.ID, key), Phase: queued, Since: time.Now(),
		})
	}
	return c.store.Save(ctx, state, version)
}

func (c *Controller) decrease(ctx context.Context, id string, count int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	pool, err := c.pool(id)
	if err != nil {
		return err
	}
	state, version, err := c.state(ctx)
	if err != nil {
		return err
	}
	if count <= 0 || state.target(id)-count < pool.Min {
		return errLimit
	}
	for i := len(state.Machines) - 1; i >= 0 && count > 0; i-- {
		m := state.Machines[i]
		if m.Pool == id && m.Phase == queued {
			state.Machines = slices.Delete(state.Machines, i, i+1)
			count--
		}
	}
	if count != 0 {
		return fmt.Errorf("%w: only queued requests can be canceled", errUnsafe)
	}
	return c.store.Save(ctx, state, version)
}

type nodeRef struct{ Name, ProviderID string }

func (c *Controller) remove(ctx context.Context, id string, ref nodeRef) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	pool, err := c.pool(id)
	if err != nil {
		return err
	}
	state, version, err := c.state(ctx)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(state.Machines, func(m Machine) bool {
		return m.Pool == id && m.Name == ref.Name && m.InstanceID != "" && m.providerID() == ref.ProviderID
	})
	if index == -1 {
		return fmt.Errorf("%w: candidate is not owned by group", errUnsafe)
	}
	m := &state.Machines[index]
	if m.Phase == deleting {
		return nil
	}
	if c.config.PauseRemoval || state.target(id)-1 < pool.Min {
		return errLimit
	}
	if slices.ContainsFunc(state.Machines, func(m Machine) bool { return m.Phase == deleting }) {
		return fmt.Errorf("%w: another worker removal is in progress", errUnsafe)
	}
	if m.Phase != ready || time.Since(m.Since) < time.Duration(pool.MinAgeSeconds)*time.Second {
		return fmt.Errorf("%w: the worker has not reached its minimum Ready age", errUnsafe)
	}
	if err := c.drained(ctx, pool, *m); err != nil {
		return fmt.Errorf("%w: %v", errUnsafe, err)
	}
	m.Phase, m.Reason = deleting, ""
	return c.store.Save(ctx, state, version)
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
		if m.Phase == queued {
			if inFlight >= c.config.MaxBooting || c.config.PauseGrowth {
				continue
			}
			m.Phase, m.Since = creating, time.Now()
			// Commit the create intent before calling Vultr. An uncertain create is
			// recovered by inventory lookup and is never issued a second time.
			if err := c.store.Save(ctx, state, version); err != nil {
				return err
			}
			id, err := provider.Create(ctx, pool, *m)
			if err != nil {
				return fmt.Errorf("%s create outcome requires provider reconciliation: %w", m.Name, err)
			}
			return c.recordCreated(ctx, *m, id)
		}
		previous := *m
		remove, err := c.reconcileMachine(ctx, pool, provider, m, state)
		if err != nil {
			m.Reason = "ReconciliationBlocked"
			slog.Warn("Worker blocked", "machine", m.Name, "pool", pool.ID, "phase", m.Phase, "error", err)
		}
		if remove {
			state.Machines = slices.Delete(state.Machines, index, index+1)
			return c.store.Save(ctx, state, version)
		}
		if previous != *m {
			return c.store.Save(ctx, state, version)
		}
	}
	return nil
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
	case deleting:
		if instance == nil {
			return c.removeNode(ctx, *m)
		}
		if c.config.PauseRemoval {
			m.Reason = "RemovalPaused"
			return false, nil
		}
		if err := c.deletionFloor(ctx, p, *m, state); err != nil {
			return false, err
		}
		attached, err := provider.VolumesAttached(ctx, *m)
		if err != nil {
			return false, err
		}
		if attached {
			m.Reason = "VultrVolumeStillAttached"
			return false, nil
		}
		if err := c.drained(ctx, p, *m); err != nil {
			return false, err
		}
		m.Reason = "WaitingForProviderDeletion"
		return false, provider.Delete(ctx, *m)
	default:
		return false, fmt.Errorf("unknown worker lifecycle phase %q", m.Phase)
	}
	return false, nil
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
		return fmt.Errorf("Ready worker floor would be violated")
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
