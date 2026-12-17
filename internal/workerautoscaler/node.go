package workerautoscaler

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const scaleDownDisabled = "cluster-autoscaler.kubernetes.io/scale-down-disabled"

func (c *Controller) enroll(ctx context.Context, p Pool, provider Provider, m *Machine, instance Instance) error {
	nodes := c.kube.CoreV1().Nodes()
	node, err := nodes.Get(ctx, m.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) && m.Phase == booting && m.NodeUID == "" {
		return c.applyWorkerConfig(ctx, p, m, instance)
	}
	if err != nil {
		return err
	}
	if err := validateWorkerNode(node, p, *m, instance.Address); err != nil {
		return err
	}
	if err := c.verifyRegisteredBootstrap(m); err != nil {
		return err
	}
	if m.bootstrapPending() {
		if err := c.revokeBootstrap(ctx, p, m); err != nil {
			return err
		}
		m.ConfigApplied = true
		return nil
	}
	if m.Phase == booting {
		if !hasStartupTaint(node) {
			return fmt.Errorf("worker registered without the startup taint")
		}
		if m.NodeUID == "" {
			m.NodeUID = node.UID
			return nil
		}
		attached, err := provider.BootMediaAttached(ctx, p, *m)
		if err != nil {
			return err
		}
		if attached {
			if node.Status.NodeInfo.BootID == "" {
				return fmt.Errorf("worker has no reported boot ID")
			}
			if m.BootID == "" {
				m.BootID = node.Status.NodeInfo.BootID
				return nil
			}
			m.Reason = "WaitingForDiskBoot"
			return provider.DetachBootMedia(ctx, *m)
		}
		if !nodeReady(node) || node.Spec.PodCIDR == "" || node.Status.NodeInfo.BootID == "" ||
			m.BootID == "" || node.Status.NodeInfo.BootID == m.BootID {
			m.Reason = "WaitingForDiskBootAndReadiness"
			return nil
		}
		if setVerifiedNodeIdentity(node, p, *m) {
			_, err := nodes.Update(ctx, node, metav1.UpdateOptions{})
			return err
		}
		if err := c.qualify(ctx, p, node, *m); err != nil {
			return err
		}
		m.Phase, m.Reason = admitting, ""
		return nil
	}
	if !nodeReady(node) || node.Spec.ProviderID != m.providerID() {
		return fmt.Errorf("worker changed identity or readiness during admission")
	}
	if err := c.qualify(ctx, p, node, *m); err != nil {
		return err
	}
	if hasStartupTaint(node) {
		node.Spec.Taints = slices.DeleteFunc(node.Spec.Taints, func(t corev1.Taint) bool {
			return t.Key == StartupTaint && t.Effect == corev1.TaintEffectNoSchedule
		})
		if _, err := nodes.Update(ctx, node, metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	m.Phase, m.Since, m.Reason = ready, time.Now(), ""
	return nil
}

// A private CSI node plugin can obtain its Vultr identity before it registers.
// Publish the protected labels only after confirming the bound worker has
// booted from disk. The Node UID and provider are checked before this call.
func setVerifiedNodeIdentity(node *corev1.Node, p Pool, m Machine) bool {
	changed := node.Spec.ProviderID == ""
	if changed {
		node.Spec.ProviderID = m.providerID()
	}
	if p.Provider != "vultr" || p.CSI == nil {
		return changed
	}
	if node.Labels[VerifiedInstanceLabel] == m.InstanceID && node.Labels[VerifiedRegionLabel] == p.Region {
		return changed
	}
	node.Labels[VerifiedInstanceLabel] = m.InstanceID
	node.Labels[VerifiedRegionLabel] = p.Region
	return true
}

func (c *Controller) verifyRegisteredBootstrap(m *Machine) error {
	_, usingBootstrap := c.enrollment.(BootstrapEnrollment)
	if m.Phase == booting && !m.ConfigApplied && (usingBootstrap || m.Bootstrap.UserDataHash != "") &&
		m.Bootstrap.Fingerprint == "" {
		return fmt.Errorf("worker registered without a verified bootstrap enrollment")
	}
	return nil
}

func (c *Controller) applyWorkerConfig(ctx context.Context, p Pool, m *Machine, instance Instance) error {
	switch {
	case time.Since(m.Since) > p.timeout():
		m.Reason = "BootTimedOut"
		return nil
	case m.ConfigApplied:
		m.Reason = "WaitingForNodeRegistration"
		return nil
	case m.Bootstrap.Revoked:
		m.Reason = "BootstrapExpired"
		return nil
	}
	if bootstrap, ok := c.enrollment.(BootstrapEnrollment); ok {
		prepared, err := bootstrap.Prepare(ctx, p, m, instance)
		if err != nil || !prepared {
			return err
		}
	} else if m.bootstrapPending() {
		return fmt.Errorf("the pending worker requires its configured bootstrap enrollment method")
	}
	if err := c.enrollment.Apply(ctx, p, *m, instance); err != nil {
		return err
	}
	m.ConfigApplied, m.Reason = true, "WaitingForNodeRegistration"
	return nil
}

func (c *Controller) revokeBootstrap(ctx context.Context, p Pool, m *Machine) error {
	bootstrap, ok := c.enrollment.(BootstrapEnrollment)
	if !ok {
		return fmt.Errorf("the pending worker requires its configured bootstrap enrollment method")
	}
	if err := bootstrap.Revoke(ctx, p, *m); err != nil {
		return err
	}
	m.Bootstrap.Revoked = true
	m.Bootstrap.Fingerprint = ""
	m.Reason = "BootstrapRevoked"
	return nil
}

func (c *Controller) qualify(ctx context.Context, p Pool, node *corev1.Node, m Machine) error {
	for name, simulated := range p.Allocatable {
		if observed, ok := node.Status.Allocatable[name]; !ok || observed.Cmp(simulated) < 0 {
			return fmt.Errorf("worker has less allocatable %s than its scheduling template", name)
		}
	}
	if err := c.verifyInfrastructure(ctx, p, node); err != nil {
		return err
	}
	return c.verifyCSI(ctx, p, node, m)
}

func validateWorkerNode(node *corev1.Node, p Pool, m Machine, address netip.Addr) error {
	if node.UID == "" || (m.NodeUID != "" && m.NodeUID != node.UID) ||
		(node.Spec.ProviderID != "" && node.Spec.ProviderID != m.providerID()) ||
		node.Labels[PoolLabel] != p.ID || node.Spec.Unschedulable ||
		node.DeletionTimestamp != nil {
		return fmt.Errorf("worker node identity or placement does not match its request")
	}
	privateAddress := slices.ContainsFunc(node.Status.Addresses, func(a corev1.NodeAddress) bool {
		return a.Type == corev1.NodeInternalIP && a.Address == address.String()
	})
	if !privateAddress {
		return fmt.Errorf("worker has not registered the Vultr VPC address")
	}
	for label, value := range p.Labels {
		if (p.CSI == nil || label != p.CSI.TopologyKey) && node.Labels[label] != value {
			return fmt.Errorf("worker node does not match template label %q", label)
		}
	}
	for _, expected := range p.Taints {
		if !slices.ContainsFunc(node.Spec.Taints, func(taint corev1.Taint) bool {
			return taint.Key == expected.Key && taint.Value == expected.Value && taint.Effect == expected.Effect
		}) {
			return fmt.Errorf("worker node does not match template taint %q", expected.Key)
		}
	}
	return nil
}

func hasStartupTaint(node *corev1.Node) bool {
	return slices.ContainsFunc(node.Spec.Taints, func(t corev1.Taint) bool {
		return t.Key == StartupTaint && t.Effect == corev1.TaintEffectNoSchedule
	})
}

func (c *Controller) verifyCSI(ctx context.Context, p Pool, worker *corev1.Node, m Machine) error {
	if p.CSI == nil {
		return nil
	}
	if worker.Labels[p.CSI.TopologyKey] != p.CSI.TopologyValue {
		return fmt.Errorf("waiting for the CSI node topology label")
	}
	node, err := c.kube.StorageV1().CSINodes().Get(ctx, m.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	for _, driver := range node.Spec.Drivers {
		if driver.Name == p.CSI.Driver && driver.NodeID == m.InstanceID &&
			slices.Contains(driver.TopologyKeys, p.CSI.TopologyKey) &&
			driver.Allocatable != nil && driver.Allocatable.Count != nil &&
			*driver.Allocatable.Count == p.CSI.VolumeLimit {
			return nil
		}
	}
	return fmt.Errorf("node CSI registration, provider ID, topology or volume limit differs from the pool template")
}

func (c *Controller) verifyInfrastructure(ctx context.Context, p Pool, node *corev1.Node) error {
	pods, err := c.nodePods(ctx, node.Name)
	if err != nil {
		return err
	}
	for _, daemon := range p.InfrastructureDaemonSets {
		match := false
		for _, pod := range pods {
			owner := metav1.GetControllerOf(&pod)
			if owner == nil || pod.Namespace+"/"+owner.Name != daemon || pod.DeletionTimestamp != nil {
				continue
			}
			allowed, err := c.infrastructurePod(ctx, p, &pod)
			if err != nil {
				return err
			}
			if allowed && slices.ContainsFunc(pod.Status.Conditions, func(condition corev1.PodCondition) bool {
				return condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue
			}) {
				match = true
			}
		}
		if !match {
			return fmt.Errorf("waiting for infrastructure DaemonSet %q", daemon)
		}
	}
	return nil
}

func (c *Controller) nodePods(ctx context.Context, node string) ([]corev1.Pod, error) {
	pods, err := c.kube.CoreV1().Pods(corev1.NamespaceAll).List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + node})
	if err != nil {
		return nil, err
	}
	return pods.Items, nil
}

func (c *Controller) infrastructurePod(ctx context.Context, p Pool, pod *corev1.Pod) (bool, error) {
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.APIVersion != "apps/v1" || owner.Kind != "DaemonSet" ||
		!slices.Contains(p.InfrastructureDaemonSets, pod.Namespace+"/"+owner.Name) {
		return false, nil
	}
	daemon, err := c.kube.AppsV1().DaemonSets(pod.Namespace).Get(ctx, owner.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return daemon.UID == owner.UID, nil
}

func (c *Controller) drained(ctx context.Context, p Pool, m Machine) error {
	node, err := c.kube.CoreV1().Nodes().Get(ctx, m.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if m.NodeUID == "" || m.NodeUID != node.UID || m.providerID() != node.Spec.ProviderID ||
		node.Labels[PoolLabel] != p.ID || !node.Spec.Unschedulable || !nodeReady(node) ||
		node.Annotations[scaleDownDisabled] == "true" || node.DeletionTimestamp != nil {
		return fmt.Errorf("worker must be the recorded, healthy, cordoned and unprotected Node")
	}
	pods, err := c.nodePods(ctx, m.Name)
	if err != nil {
		return err
	}
	for _, pod := range pods {
		if podTerminated(&pod) {
			continue
		}
		allowed, err := c.infrastructurePod(ctx, p, &pod)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("waiting for Kubernetes to terminate Pod %s/%s", pod.Namespace, pod.Name)
		}
	}
	return c.verifyNoVolumeAttachments(ctx, m.Name)
}

func (c *Controller) unregisteredSafe(ctx context.Context, m Machine) error {
	if m.NodeUID != "" {
		return fmt.Errorf("worker already has a recorded Kubernetes Node UID")
	}
	_, err := c.kube.CoreV1().Nodes().Get(ctx, m.Name, metav1.GetOptions{})
	if err == nil {
		return fmt.Errorf("worker registered while the boot request was expiring")
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	pods, err := c.nodePods(ctx, m.Name)
	if err != nil {
		return err
	}
	if len(pods) != 0 {
		return fmt.Errorf("one or more Pods still target the unregistered worker")
	}
	return c.verifyNoVolumeAttachments(ctx, m.Name)
}

func (c *Controller) verifyNoVolumeAttachments(ctx context.Context, name string) error {
	attachments, err := c.kube.StorageV1().VolumeAttachments().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, attachment := range attachments.Items {
		if attachment.Spec.NodeName == name {
			return fmt.Errorf("waiting for Kubernetes to remove VolumeAttachment %s", attachment.Name)
		}
	}
	return nil
}

// A retained terminal Job Pod can be ignored only if Kubernetes reports that
// every container has exited. Pod phase alone can be assigned by a controller
// when a node disappears and does not establish that its workloads stopped.
func podTerminated(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
		return false
	}
	if p.Status.Reason == "NodeLost" || len(p.Spec.Containers) == 0 {
		return false
	}
	return allContainersTerminated(p.Spec.Containers, p.Status.ContainerStatuses) &&
		allContainersTerminated(p.Spec.InitContainers, p.Status.InitContainerStatuses) &&
		len(p.Spec.EphemeralContainers) == len(p.Status.EphemeralContainerStatuses) &&
		!slices.ContainsFunc(p.Status.EphemeralContainerStatuses, func(status corev1.ContainerStatus) bool {
			return status.State.Terminated == nil || !slices.ContainsFunc(p.Spec.EphemeralContainers, func(container corev1.EphemeralContainer) bool {
				return container.Name == status.Name
			})
		})
}

func allContainersTerminated(containers []corev1.Container, statuses []corev1.ContainerStatus) bool {
	return !slices.ContainsFunc(containers, func(container corev1.Container) bool {
		return !slices.ContainsFunc(statuses, func(status corev1.ContainerStatus) bool {
			return status.Name == container.Name && status.State.Terminated != nil
		})
	})
}
