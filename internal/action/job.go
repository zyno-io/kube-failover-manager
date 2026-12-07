package action

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failoverv1alpha1 "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

const maxJobNameLen = 63
const maxLabelValueLen = 63
const enabledLabelValue = "true"
const jobOwnerUIDAnnotation = "kfm.zyno.io/owner-uid"

// JobBelongsTo verifies ownership for both local and peer Jobs.
func JobBelongsTo(job *batchv1.Job, owner *metav1.OwnerReference, peer bool) bool {
	if owner == nil || !job.DeletionTimestamp.IsZero() {
		return false
	}
	if peer {
		return owner.UID != "" && job.Annotations[jobOwnerUIDAnnotation] == string(owner.UID)
	}
	actual := metav1.GetControllerOf(job)
	return actual != nil && actual.UID == owner.UID && actual.Name == owner.Name &&
		actual.Kind == owner.Kind && actual.APIVersion == owner.APIVersion
}

type jobOwnerVerificationKey struct{}
type jobEnvironmentKey struct{}

// ContextWithJobEnvironment supplies controller-owned variables at execution time.
func ContextWithJobEnvironment(ctx context.Context, env []failoverv1alpha1.EnvVar) context.Context {
	return context.WithValue(ctx, jobEnvironmentKey{}, env)
}

// ContextWithJobOwnerVerification requires an existing Job to belong to the action's owner.
func ContextWithJobOwnerVerification(ctx context.Context) context.Context {
	return context.WithValue(ctx, jobOwnerVerificationKey{}, true)
}

const (
	defaultActiveDeadlineSeconds int64 = 300
	defaultBackoffLimit          int32 = 0
)

// JobExecutor executes Job-based actions.
type JobExecutor struct {
	Client       client.Client
	LocalCluster string
	Peer         RemoteClientProvider
	HelpersImage string
}

// jobName generates a deterministic job name from the prefix and index.
// Enforces the 63-character DNS label limit by truncating and appending a hash suffix.
func jobName(namePrefix string, actionIndex int) string {
	name := fmt.Sprintf("%s-action-%d", namePrefix, actionIndex)
	if len(name) <= maxJobNameLen {
		return name
	}
	// Truncate and append a short hash for uniqueness
	h := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(h[:4]) // 8 hex chars
	// Leave room for "-" + 8 char hash = 9 chars
	truncated := name[:maxJobNameLen-9]
	return truncated + "-" + suffix
}

// truncateLabel truncates a label value to the Kubernetes 63-character limit.
func truncateLabel(v string) string {
	if len(v) <= maxLabelValueLen {
		return v
	}
	h := sha256.Sum256([]byte(v))
	suffix := hex.EncodeToString(h[:4])
	return v[:maxLabelValueLen-9] + "-" + suffix
}

func (e *JobExecutor) clientFor(ctx context.Context, cluster string) (client.Client, bool, error) {
	switch cluster {
	case failoverv1alpha1.OperationTargetPrimary, failoverv1alpha1.OperationTargetFailover:
	default:
		return nil, false, fmt.Errorf("job.cluster must be Primary or Failover")
	}
	if cluster == e.LocalCluster {
		return e.Client, false, nil
	}
	if e.Peer == nil {
		return nil, false, fmt.Errorf("peer API access for Jobs on %s is not configured", cluster)
	}
	peer, err := e.Peer.GetClient(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("getting Job client for %s: %w", cluster, err)
	}
	return peer, true, nil
}

func (e *JobExecutor) Execute(ctx context.Context, action *failoverv1alpha1.FailoverAction, namespace string, namePrefix string, actionIndex int) (*Result, error) {
	name := jobName(namePrefix, actionIndex)
	spec := action.Job
	kube, peer, err := e.clientFor(ctx, spec.Cluster)
	if err != nil {
		return nil, err
	}
	owner := OwnerRefFromContext(ctx)
	if peer && (owner == nil || owner.UID == "") {
		return nil, fmt.Errorf("peer Job %s requires a profile UID", name)
	}

	// Check if Job already exists (idempotent)
	existing := &batchv1.Job{}
	err = kube.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, existing)
	if err != nil && !errors.IsNotFound(err) {
		return nil, fmt.Errorf("checking job %s: %w", name, err)
	}

	if errors.IsNotFound(err) {
		env, err := spec.Environment()
		if err != nil {
			return nil, err
		}
		direction, _ := TransitionDirectionFromContext(ctx)
		spec, env, err = expandJobTemplate(spec, env, e.HelpersImage, direction)
		if err != nil {
			return nil, err
		}
		injected, _ := ctx.Value(jobEnvironmentKey{}).([]failoverv1alpha1.EnvVar)
		job := e.buildJob(name, namespace, spec, append(env, injected...), namePrefix, owner)
		if peer {
			// Kubernetes only supports owner references within the same cluster.
			job.OwnerReferences = nil
			job.Annotations = map[string]string{jobOwnerUIDAnnotation: string(owner.UID)}
		}
		if err := kube.Create(ctx, job); err != nil {
			return nil, fmt.Errorf("creating job %s: %w", name, err)
		}
		return &Result{Completed: false, JobName: name, JobCluster: spec.Cluster, Message: "Job created"}, nil
	}

	required, _ := ctx.Value(jobOwnerVerificationKey{}).(bool)
	if (peer || required) && !JobBelongsTo(existing, owner, peer) {
		return nil, fmt.Errorf("job %s is not controlled by the expected owner", name)
	}
	result := e.checkJobStatus(existing, name)
	result.JobCluster = spec.Cluster
	return result, nil
}

func (e *JobExecutor) checkJobStatus(job *batchv1.Job, name string) *Result {
	for _, cond := range job.Status.Conditions {
		if cond.Type == batchv1.JobComplete && cond.Status == corev1.ConditionTrue {
			return &Result{Completed: true, Succeeded: true, JobName: name, Message: "Job completed successfully"}
		}
		if cond.Type == batchv1.JobFailed && cond.Status == corev1.ConditionTrue {
			return &Result{Completed: true, Succeeded: false, JobName: name, Message: fmt.Sprintf("Job failed: %s", cond.Message)}
		}
	}

	// Still running
	return &Result{Completed: false, JobName: name, Message: "Job running"}
}

func (e *JobExecutor) buildJob(
	name, namespace string,
	spec *failoverv1alpha1.JobAction,
	env []failoverv1alpha1.EnvVar,
	ownerPrefix string,
	ownerRef *metav1.OwnerReference,
) *batchv1.Job {
	activeDeadline := defaultActiveDeadlineSeconds
	if spec.ActiveDeadlineSeconds != nil {
		activeDeadline = *spec.ActiveDeadlineSeconds
	}

	backoffLimit := defaultBackoffLimit
	if spec.MaxRetries != nil {
		backoffLimit = *spec.MaxRetries
	}

	command := spec.Command
	if spec.Script != nil {
		command = []string{"/bin/sh", "-c", *spec.Script}
	}

	envVars := make([]corev1.EnvVar, len(env))
	for i, value := range env {
		envVars[i] = corev1.EnvVar{Name: value.Name, Value: value.Value}
		if value.ValueFrom == nil {
			continue
		}
		source := &corev1.EnvVarSource{}
		if ref := value.ValueFrom.SecretKeyRef; ref != nil {
			source.SecretKeyRef = &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name}, Key: ref.Key,
			}
		}
		if ref := value.ValueFrom.ConfigMapKeyRef; ref != nil {
			source.ConfigMapKeyRef = &corev1.ConfigMapKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name}, Key: ref.Key,
			}
		}
		envVars[i].ValueFrom = source
	}

	volumes := make([]corev1.Volume, 0, len(spec.FileMounts))
	mounts := make([]corev1.VolumeMount, 0, len(spec.FileMounts))
	writableClaim := false
	for index, file := range spec.FileMounts {
		name := fmt.Sprintf("inputs-%d", index)
		volume := corev1.Volume{Name: name}
		readOnly := true
		if data := file.Secret; data != nil {
			volume.Secret = &corev1.SecretVolumeSource{SecretName: data.SecretName, Items: fileKeys(data.Items)}
		}
		if data := file.ConfigMap; data != nil {
			volume.ConfigMap = &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: data.Name}, Items: fileKeys(data.Items),
			}
		}
		if claim := file.PersistentVolumeClaim; claim != nil {
			volume.PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{
				ClaimName: claim.ClaimName, ReadOnly: claim.ReadOnly,
			}
			readOnly = claim.ReadOnly
			writableClaim = writableClaim || !readOnly
		}
		volumes = append(volumes, volume)
		mounts = append(mounts, corev1.VolumeMount{
			Name: name, MountPath: file.MountPath, ReadOnly: readOnly,
		})
	}

	objectMeta := metav1.ObjectMeta{
		Name:      name,
		Namespace: namespace,
		Labels: map[string]string{
			"app.kubernetes.io/managed-by": "k8s-failover-manager",
			"k8s-failover.zyno.io/owner":   truncateLabel(ownerPrefix),
		},
	}
	if ownerRef != nil {
		objectMeta.OwnerReferences = []metav1.OwnerReference{*ownerRef}
	}

	podLabels := map[string]string{}
	maps.Copy(podLabels, spec.PodLabels)
	podLabels["kfm.zyno.io/action-job"] = enabledLabelValue

	job := &batchv1.Job{
		ObjectMeta: objectMeta,
		Spec: batchv1.JobSpec{
			ActiveDeadlineSeconds: &activeDeadline,
			BackoffLimit:          &backoffLimit,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: podLabels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					ServiceAccountName:           spec.ServiceAccountName,
					AutomountServiceAccountToken: spec.AutomountServiceAccountToken,
					Volumes:                      volumes,
					Containers: []corev1.Container{
						{
							Name:         "action",
							Image:        spec.Image,
							Command:      command,
							Args:         spec.Args,
							Env:          envVars,
							WorkingDir:   spec.WorkingDir,
							VolumeMounts: mounts,
						},
					},
				},
			},
		},
	}

	if spec.RunAsUser != nil {
		pod := &job.Spec.Template.Spec
		pod.SecurityContext = &corev1.PodSecurityContext{
			RunAsNonRoot:   new(true),
			RunAsUser:      spec.RunAsUser,
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		}
		if writableClaim {
			pod.SecurityContext.FSGroup = spec.RunAsUser
		}
		pod.Containers[0].SecurityContext = &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		}
	}

	return job
}

func fileKeys(keys []failoverv1alpha1.JobFileKey) []corev1.KeyToPath {
	items := make([]corev1.KeyToPath, len(keys))
	for i, key := range keys {
		items[i] = corev1.KeyToPath{Key: key.Key, Path: key.Path}
	}
	return items
}

// Cleanup deletes the Job and its pods.
func (e *JobExecutor) Cleanup(ctx context.Context, name, namespace, cluster string) error {
	if cluster == "" {
		// Job results recorded before placement was added were always local.
		cluster = e.LocalCluster
	}
	kube, peer, err := e.clientFor(ctx, cluster)
	if err != nil {
		return err
	}
	job := &batchv1.Job{}
	err = kube.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, job)
	if errors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting job for cleanup: %w", err)
	}

	if peer && !JobBelongsTo(job, OwnerRefFromContext(ctx), true) {
		return fmt.Errorf("peer job %s is not controlled by the expected owner", name)
	}
	propagation := metav1.DeletePropagationBackground
	return kube.Delete(ctx, job, &client.DeleteOptions{
		PropagationPolicy: &propagation,
		Preconditions:     &metav1.Preconditions{UID: &job.UID},
	})
}
