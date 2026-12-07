package action

import (
	"context"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	failoverv1alpha1 "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

func jobScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = batchv1.AddToScheme(s)
	return s
}

func TestJobExecutor_MountPersistentClaims(t *testing.T) {
	uid := int64(65532)
	executor := &JobExecutor{}
	action := &failoverv1alpha1.JobAction{
		Cluster:   failoverv1alpha1.OperationTargetPrimary,
		Image:     "alpine",
		RunAsUser: &uid,
		FileMounts: []failoverv1alpha1.JobFileMount{
			{MountPath: "/snapshots", PersistentVolumeClaim: &failoverv1alpha1.JobPersistentVolumeClaim{ClaimName: "snapshot-store"}},
			{MountPath: "/previous", PersistentVolumeClaim: &failoverv1alpha1.JobPersistentVolumeClaim{ClaimName: "older-snapshot", ReadOnly: true}},
			{MountPath: "/runbook", ConfigMap: &failoverv1alpha1.JobConfigMapFiles{Name: "runbook"}},
		},
	}
	job := executor.buildJob("claim-test", "recovery", action, nil, "claim-test", nil)
	pod := job.Spec.Template.Spec
	if pod.SecurityContext.FSGroup == nil || *pod.SecurityContext.FSGroup != uid {
		t.Fatalf("writable claim has no filesystem group: %+v", pod.SecurityContext)
	}
	for index, expected := range []struct {
		name     string
		path     string
		readOnly bool
	}{
		{"snapshot-store", "/snapshots", false},
		{"older-snapshot", "/previous", true},
	} {
		source, mount := pod.Volumes[index].PersistentVolumeClaim, pod.Containers[0].VolumeMounts[index]
		if source == nil || source.ClaimName != expected.name || source.ReadOnly != expected.readOnly ||
			mount.Name != pod.Volumes[index].Name || mount.MountPath != expected.path || mount.ReadOnly != expected.readOnly {
			t.Fatalf("unexpected mount for %s: volume=%+v mount=%+v", expected.name, source, mount)
		}
	}
	if !pod.Containers[0].VolumeMounts[2].ReadOnly {
		t.Fatal("ConfigMap must remain read-only")
	}
}

func TestJobExecutor_Create(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	action := &failoverv1alpha1.FailoverAction{
		Name: "test-job",
		Job: &failoverv1alpha1.JobAction{
			Cluster: failoverv1alpha1.OperationTargetPrimary,
			Image:   "alpine:latest",
			Command: []string{"echo", "hello"},
		},
	}

	result, err := executor.Execute(context.Background(), action, "default", "test-fs", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Completed {
		t.Error("expected Completed=false for newly created job")
	}
	if result.JobName != "test-fs-action-0" {
		t.Errorf("expected job name test-fs-action-0, got %s", result.JobName)
	}

	// Verify job was created
	job := &batchv1.Job{}
	err = c.Get(context.Background(), types.NamespacedName{Name: "test-fs-action-0", Namespace: "default"}, job)
	if err != nil {
		t.Fatalf("job not found: %v", err)
	}
	if job.Spec.Template.Spec.Containers[0].Image != "alpine:latest" {
		t.Errorf("unexpected image: %s", job.Spec.Template.Spec.Containers[0].Image)
	}
	if job.Spec.Template.Labels["kfm.zyno.io/action-job"] != enabledLabelValue {
		t.Fatalf("missing action log discovery label: %v", job.Spec.Template.Labels)
	}
}

func TestJobExecutor_Running(t *testing.T) {
	existingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "test-fs-action-0", Namespace: "default"},
		Spec:       batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "action", Image: "alpine"}}}}},
	}

	c := fake.NewClientBuilder().WithScheme(jobScheme()).WithObjects(existingJob).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	action := &failoverv1alpha1.FailoverAction{
		Name: "test-job",
		Job:  &failoverv1alpha1.JobAction{Cluster: failoverv1alpha1.OperationTargetPrimary, Image: "alpine"},
	}

	result, err := executor.Execute(context.Background(), action, "default", "test-fs", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Completed {
		t.Error("expected Completed=false for running job")
	}
}

func TestJobExecutor_Succeeded(t *testing.T) {
	existingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "test-fs-action-0", Namespace: "default"},
		Spec:       batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "action", Image: "alpine"}}}}},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		},
	}

	c := fake.NewClientBuilder().WithScheme(jobScheme()).WithObjects(existingJob).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	action := &failoverv1alpha1.FailoverAction{
		Name: "test-job",
		Job:  &failoverv1alpha1.JobAction{Cluster: failoverv1alpha1.OperationTargetPrimary, Image: "alpine"},
	}

	result, err := executor.Execute(context.Background(), action, "default", "test-fs", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Completed {
		t.Error("expected Completed=true for succeeded job")
	}
	if !result.Succeeded {
		t.Error("expected Succeeded=true")
	}
}

func TestJobExecutor_Failed(t *testing.T) {
	existingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "test-fs-action-0", Namespace: "default"},
		Spec:       batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "action", Image: "alpine"}}}}},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Message: "BackoffLimitExceeded"},
			},
		},
	}

	c := fake.NewClientBuilder().WithScheme(jobScheme()).WithObjects(existingJob).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	action := &failoverv1alpha1.FailoverAction{
		Name: "test-job",
		Job:  &failoverv1alpha1.JobAction{Cluster: failoverv1alpha1.OperationTargetPrimary, Image: "alpine"},
	}

	result, err := executor.Execute(context.Background(), action, "default", "test-fs", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Completed {
		t.Error("expected Completed=true for failed job")
	}
	if result.Succeeded {
		t.Error("expected Succeeded=false")
	}
}

func TestJobExecutor_Script(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	script := "echo hello && sleep 1"
	action := &failoverv1alpha1.FailoverAction{
		Name: "script-job",
		Job: &failoverv1alpha1.JobAction{
			Cluster: failoverv1alpha1.OperationTargetPrimary,
			Image:   "alpine:latest",
			Script:  &script,
		},
	}

	_, err := executor.Execute(context.Background(), action, "default", "test-fs", 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	job := &batchv1.Job{}
	err = c.Get(context.Background(), types.NamespacedName{Name: "test-fs-action-1", Namespace: "default"}, job)
	if err != nil {
		t.Fatalf("job not found: %v", err)
	}

	cmd := job.Spec.Template.Spec.Containers[0].Command
	if len(cmd) != 3 || cmd[0] != "/bin/sh" || cmd[1] != "-c" || cmd[2] != script {
		t.Errorf("expected script command, got %v", cmd)
	}
}

func TestJobExecutor_ServiceAccountAndRetries(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	retries := int32(3)
	deadline := int64(120)
	action := &failoverv1alpha1.FailoverAction{
		Name: "test-job",
		Job: &failoverv1alpha1.JobAction{
			Cluster:               failoverv1alpha1.OperationTargetPrimary,
			Image:                 "alpine",
			ServiceAccountName:    "my-sa",
			MaxRetries:            &retries,
			ActiveDeadlineSeconds: &deadline,
		},
	}

	_, err := executor.Execute(context.Background(), action, "default", "test-fs", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	job := &batchv1.Job{}
	err = c.Get(context.Background(), types.NamespacedName{Name: "test-fs-action-0", Namespace: "default"}, job)
	if err != nil {
		t.Fatalf("job not found: %v", err)
	}

	if job.Spec.Template.Spec.ServiceAccountName != "my-sa" {
		t.Errorf("expected serviceAccountName my-sa, got %s", job.Spec.Template.Spec.ServiceAccountName)
	}
	if *job.Spec.BackoffLimit != 3 {
		t.Errorf("expected backoffLimit 3, got %d", *job.Spec.BackoffLimit)
	}
	if *job.Spec.ActiveDeadlineSeconds != 120 {
		t.Errorf("expected activeDeadlineSeconds 120, got %d", *job.Spec.ActiveDeadlineSeconds)
	}
}

func TestJobExecutor_Cleanup(t *testing.T) {
	existingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "test-fs-action-0", Namespace: "default"},
		Spec:       batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "action", Image: "alpine"}}}}},
	}

	c := fake.NewClientBuilder().WithScheme(jobScheme()).WithObjects(existingJob).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	err := executor.Cleanup(context.Background(), "test-fs-action-0", "default", "")
	if err != nil {
		t.Fatalf("cleanup error: %v", err)
	}

	// Verify job is deleted
	job := &batchv1.Job{}
	err = c.Get(context.Background(), types.NamespacedName{Name: "test-fs-action-0", Namespace: "default"}, job)
	if err == nil {
		t.Error("expected job to be deleted")
	}
}

func TestJobExecutor_ProjectsJobInputs(t *testing.T) {
	kube := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	executor := &JobExecutor{Client: kube, LocalCluster: failoverv1alpha1.OperationTargetPrimary}
	automount := false
	uid := int64(65532)
	action := &failoverv1alpha1.FailoverAction{Job: &failoverv1alpha1.JobAction{
		Cluster:                      failoverv1alpha1.OperationTargetPrimary,
		Image:                        "example/image:version",
		Command:                      []string{"/bin/tool"},
		Args:                         []string{"--config", "target.json"},
		WorkingDir:                   "/inputs/config",
		AutomountServiceAccountToken: &automount,
		RunAsUser:                    &uid,
		Env: jobTestEnv(`[
			{"name":"MODE","value":"verify"},
			{"name":"TOKEN","valueFrom":{"secretKeyRef":{"name":"credential","key":"token"}}}
		]`),
		FileMounts: []failoverv1alpha1.JobFileMount{
			{MountPath: "/inputs/config", ConfigMap: &failoverv1alpha1.JobConfigMapFiles{
				Name:  "target",
				Items: []failoverv1alpha1.JobFileKey{{Key: "target", Path: "target.json"}},
			}},
			{MountPath: "/inputs/credential", Secret: &failoverv1alpha1.JobSecretFiles{
				SecretName: "credential",
			}},
		},
	}}

	ctx := t.Context()
	if _, err := executor.Execute(ctx, action, "operator", "transition", 1); err != nil {
		t.Fatal(err)
	}
	var job batchv1.Job
	if err := kube.Get(ctx, types.NamespacedName{Namespace: "operator", Name: "transition-action-1"}, &job); err != nil {
		t.Fatal(err)
	}
	pod := job.Spec.Template.Spec
	container := pod.Containers[0]
	if container.WorkingDir != "/inputs/config" || container.Args[1] != "target.json" ||
		pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("Job did not receive the requested execution settings")
	}

	assertRestrictedJob(t, pod, uid)
	if container.Env[0].Value != "verify" || container.Env[1].Value != "" ||
		container.Env[1].ValueFrom.SecretKeyRef.Name != "credential" ||
		container.Env[1].ValueFrom.SecretKeyRef.Key != "token" {
		t.Fatal("Job did not preserve literal values and Secret references")
	}
	if len(pod.Volumes) != 2 || len(container.VolumeMounts) != 2 ||
		pod.Volumes[0].ConfigMap.Items[0].Path != "target.json" ||
		pod.Volumes[1].Secret.SecretName != "credential" {
		t.Fatal("Job did not project the requested files")
	}
	for i, mount := range container.VolumeMounts {
		if !mount.ReadOnly || mount.Name != pod.Volumes[i].Name {
			t.Fatal("Job did not mount the file input read-only")
		}
	}
}

func TestJobExecutor_Cleanup_NotFound(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	err := executor.Cleanup(context.Background(), "nonexistent", "default", "")
	if err != nil {
		t.Fatalf("expected no error for missing job, got: %v", err)
	}
}

func TestJobName_Short(t *testing.T) {
	name := jobName("test-fs", 0)
	if name != "test-fs-action-0" {
		t.Errorf("expected test-fs-action-0, got %s", name)
	}
}

func TestJobName_ExactLimit(t *testing.T) {
	// "x" * 54 + "-action-0" = 63 chars exactly
	prefix := strings.Repeat("x", 54)
	name := jobName(prefix, 0)
	if len(name) != 63 {
		t.Errorf("expected length 63, got %d", len(name))
	}
	if name != prefix+"-action-0" {
		t.Error("expected no truncation at exactly 63 chars")
	}
}

func TestJobName_Truncated(t *testing.T) {
	// Create a prefix that will exceed 63 chars
	prefix := strings.Repeat("a", 60)
	name := jobName(prefix, 0)
	if len(name) > maxJobNameLen {
		t.Errorf("name exceeds max length: %d > %d", len(name), maxJobNameLen)
	}
	if len(name) != maxJobNameLen {
		t.Errorf("expected exactly %d chars, got %d", maxJobNameLen, len(name))
	}
}

func TestJobName_DeterministicHash(t *testing.T) {
	prefix := strings.Repeat("b", 60)
	name1 := jobName(prefix, 5)
	name2 := jobName(prefix, 5)
	if name1 != name2 {
		t.Errorf("expected deterministic name, got %q and %q", name1, name2)
	}
	// Different index should produce a different name
	name3 := jobName(prefix, 6)
	if name1 == name3 {
		t.Error("expected different names for different action indices")
	}
}

func TestJobExecutor_EnvVars(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	action := &failoverv1alpha1.FailoverAction{
		Name: "env-job",
		Job: &failoverv1alpha1.JobAction{
			Cluster: failoverv1alpha1.OperationTargetPrimary,
			Image:   "alpine",
			Env:     jobTestEnv(`{"FOO":"bar","BAZ":"qux"}`),
		},
	}

	_, err := executor.Execute(context.Background(), action, "default", "test-fs", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	job := &batchv1.Job{}
	err = c.Get(context.Background(), types.NamespacedName{Name: "test-fs-action-0", Namespace: "default"}, job)
	if err != nil {
		t.Fatalf("job not found: %v", err)
	}

	envVars := job.Spec.Template.Spec.Containers[0].Env
	if len(envVars) != 2 {
		t.Fatalf("expected 2 env vars, got %d", len(envVars))
	}
	if envVars[0].Name != "BAZ" || envVars[0].Value != "qux" {
		t.Errorf("unexpected env var: %+v", envVars[0])
	}
	if envVars[1].Name != "FOO" || envVars[1].Value != "bar" {
		t.Errorf("unexpected env var: %+v", envVars[1])
	}
}

func jobTestEnv(raw string) *apiextensionsv1.JSON {
	return &apiextensionsv1.JSON{Raw: []byte(raw)}
}

func TestJobExecutor_BuiltInSQLVerificationUsesOperationDirection(t *testing.T) {
	kube := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	image := "ghcr.io/zyno-io/kube-failover-manager-helpers:release"
	executor := &JobExecutor{Client: kube, LocalCluster: failoverv1alpha1.OperationTargetFailover, HelpersImage: image}
	step := &failoverv1alpha1.FailoverAction{Job: &failoverv1alpha1.JobAction{
		Cluster:  failoverv1alpha1.OperationTargetFailover,
		Template: "postgres/verify", ServiceAccountName: "handoff", RunbookConfigMap: "sites", AccessSecret: "access",
	}}
	ctx := ContextWithTransitionDirection(t.Context(), "failback")
	result, err := executor.Execute(ctx, step, "db", "planned", 0)
	if err != nil {
		t.Fatal(err)
	}
	var job batchv1.Job
	if err := kube.Get(ctx, types.NamespacedName{Namespace: "db", Name: result.JobName}, &job); err != nil {
		t.Fatal(err)
	}
	pod := job.Spec.Template.Spec
	container := pod.Containers[0]
	if container.Image != image || strings.Join(container.Command, " ") != "python3 -u /opt/kfm/handoff.py postgres verify" {
		t.Fatal("unexpected built-in verification command")
	}
	if container.Env[0].Value != "fo" || container.Env[1].Value != "pri" {
		t.Fatalf("unexpected failback environment: %+v", container.Env)
	}
	if pod.ServiceAccountName != "handoff" || !*pod.AutomountServiceAccountToken ||
		pod.Volumes[0].ConfigMap.Name != "sites" || pod.Volumes[1].Secret.SecretName != "access" ||
		*job.Spec.BackoffLimit != 1 || *job.Spec.ActiveDeadlineSeconds != 1800 {
		t.Fatal("incorrect inputs or defaults for built-in SQL verification")
	}
}

func TestJobExecutor_OwnerRef(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	ownerRef := &metav1.OwnerReference{
		APIVersion: "kfm.zyno.io/v1alpha1",
		Kind:       "FailoverService",
		Name:       "test-fs",
		UID:        "test-uid",
	}
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	action := &failoverv1alpha1.FailoverAction{
		Name: "owner-job",
		Job:  &failoverv1alpha1.JobAction{Cluster: failoverv1alpha1.OperationTargetPrimary, Image: "alpine"},
	}

	ctx := ContextWithOwnerRef(context.Background(), ownerRef)
	_, err := executor.Execute(ctx, action, "default", "test-fs", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	job := &batchv1.Job{}
	err = c.Get(context.Background(), types.NamespacedName{Name: "test-fs-action-0", Namespace: "default"}, job)
	if err != nil {
		t.Fatalf("job not found: %v", err)
	}

	if len(job.OwnerReferences) != 1 {
		t.Fatalf("expected 1 owner reference, got %d", len(job.OwnerReferences))
	}
	if job.OwnerReferences[0].Name != "test-fs" {
		t.Errorf("expected owner name test-fs, got %s", job.OwnerReferences[0].Name)
	}
}

func TestJobExecutor_LongOwnerLabel(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
	executor := &JobExecutor{Client: c, LocalCluster: failoverv1alpha1.OperationTargetPrimary}

	longPrefix := strings.Repeat("z", 80)
	action := &failoverv1alpha1.FailoverAction{
		Name: "label-job",
		Job:  &failoverv1alpha1.JobAction{Cluster: failoverv1alpha1.OperationTargetPrimary, Image: "alpine"},
	}

	_, err := executor.Execute(context.Background(), action, "default", longPrefix, 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	job := &batchv1.Job{}
	jobN := jobName(longPrefix, 0)
	err = c.Get(context.Background(), types.NamespacedName{Name: jobN, Namespace: "default"}, job)
	if err != nil {
		t.Fatalf("job not found: %v", err)
	}

	ownerLabel := job.Labels["k8s-failover.zyno.io/owner"]
	if len(ownerLabel) > 63 {
		t.Errorf("owner label exceeds 63 chars: %d", len(ownerLabel))
	}
}

func TestTruncateLabel(t *testing.T) {
	short := "my-service"
	if got := truncateLabel(short); got != short {
		t.Errorf("expected no truncation, got %q", got)
	}

	exact := strings.Repeat("x", 63)
	if got := truncateLabel(exact); got != exact {
		t.Errorf("expected no truncation at 63 chars, got len %d", len(got))
	}

	long := strings.Repeat("a", 80)
	got := truncateLabel(long)
	if len(got) > 63 {
		t.Errorf("expected truncation to 63, got %d", len(got))
	}
	// Deterministic
	if got2 := truncateLabel(long); got != got2 {
		t.Error("expected deterministic output")
	}
}

func assertRestrictedJob(t *testing.T, pod corev1.PodSpec, uid int64) {
	t.Helper()
	if security := pod.SecurityContext; security == nil || security.RunAsUser == nil ||
		*security.RunAsUser != uid || security.RunAsNonRoot == nil || !*security.RunAsNonRoot ||
		security.SeccompProfile == nil || security.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatal("Job pod does not enforce a non-root user and the default seccomp profile")
	}
	if security := pod.Containers[0].SecurityContext; security == nil || security.AllowPrivilegeEscalation == nil ||
		*security.AllowPrivilegeEscalation || security.Capabilities == nil ||
		len(security.Capabilities.Drop) != 1 || security.Capabilities.Drop[0] != "ALL" {
		t.Fatal("Job container did not restrict privileges and drop capabilities")
	}
}

func TestJobExecutor_ExplicitPeerPlacementAndCleanup(t *testing.T) {
	ctx := ContextWithOwnerRef(t.Context(), &metav1.OwnerReference{
		APIVersion: failoverv1alpha1.GroupVersion.String(), Kind: "FailoverService",
		Name: "verify", UID: "profile-uid", Controller: new(true),
	})
	for _, pair := range [][2]string{
		{failoverv1alpha1.OperationTargetFailover, failoverv1alpha1.OperationTargetPrimary},
		{failoverv1alpha1.OperationTargetPrimary, failoverv1alpha1.OperationTargetFailover},
	} {
		t.Run(pair[1], func(t *testing.T) {
			local := fake.NewClientBuilder().WithScheme(jobScheme()).Build()
			peer := fake.NewClientBuilder().WithScheme(jobScheme()).WithStatusSubresource(&batchv1.Job{}).Build()
			executor := &JobExecutor{Client: local, LocalCluster: pair[0], Peer: &fakeRemoteClientProvider{client: peer}}
			step := &failoverv1alpha1.FailoverAction{Job: &failoverv1alpha1.JobAction{Cluster: pair[1], Image: "verify:1"}}
			result, err := executor.Execute(ctx, step, "db", "verify", 0)
			if err != nil || result.JobCluster != pair[1] || result.Completed {
				t.Fatalf("creating peer Job: result=%+v, error=%v", result, err)
			}
			key := types.NamespacedName{Namespace: "db", Name: result.JobName}
			if err := local.Get(ctx, key, &batchv1.Job{}); !apierrors.IsNotFound(err) {
				t.Fatalf("found an unintended Job on the coordinator: %v", err)
			}
			job := &batchv1.Job{}
			if err := peer.Get(ctx, key, job); err != nil {
				t.Fatal(err)
			}
			if len(job.OwnerReferences) != 0 || !JobBelongsTo(job, OwnerRefFromContext(ctx), true) {
				t.Fatalf("unexpected peer ownership on %+v", job.ObjectMeta)
			}
			job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
			if err := peer.Status().Update(ctx, job); err != nil {
				t.Fatal(err)
			}
			result, err = executor.Execute(ctx, step, "db", "verify", 0)
			if err != nil || !result.Completed || !result.Succeeded || result.JobCluster != pair[1] {
				t.Fatalf("reading peer Job: result=%+v, error=%v", result, err)
			}
			wrong := ContextWithOwnerRef(ctx, &metav1.OwnerReference{UID: "another-profile"})
			if err := executor.Cleanup(wrong, key.Name, key.Namespace, pair[1]); err == nil {
				t.Fatal("cleanup accepted a different profile UID")
			}
			if err := executor.Cleanup(ctx, key.Name, key.Namespace, pair[1]); err != nil {
				t.Fatal(err)
			}
			if err := peer.Get(ctx, key, &batchv1.Job{}); !apierrors.IsNotFound(err) {
				t.Fatalf("peer Job still exists after cleanup: %v", err)
			}
		})
	}
}
