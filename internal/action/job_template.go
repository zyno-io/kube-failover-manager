package action

import (
	"fmt"
	"strings"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

// ValidateJob validates the configured Job before an operation starts.
func ValidateJob(spec *failover.JobAction) error {
	if spec.Cluster != failover.OperationTargetPrimary && spec.Cluster != failover.OperationTargetFailover {
		return fmt.Errorf("job.cluster must be Primary or Failover")
	}
	env, err := spec.Environment()
	if err != nil {
		return err
	}
	return validateJobTemplate(spec, env)
}

func validateJobTemplate(spec *failover.JobAction, env []failover.EnvVar) error {
	if spec.Template == "" {
		if spec.Image == "" {
			return fmt.Errorf("a Job image is required")
		}
		return nil
	}
	switch spec.Template {
	case "postgres/handoff", "postgres/verify", "pxc/handoff", "pxc/verify":
	default:
		return fmt.Errorf("unknown Job template %q", spec.Template)
	}
	if spec.Cluster != failover.OperationTargetFailover {
		return fmt.Errorf("SQL Job templates require job.cluster: Failover")
	}
	if spec.Image != "" || len(spec.Command) != 0 || len(spec.Args) != 0 || spec.Script != nil {
		return fmt.Errorf("the Job template supplies the image and command")
	}
	if spec.RunbookConfigMap == "" || spec.AccessSecret == "" || spec.ServiceAccountName == "" {
		return fmt.Errorf("SQL templates require runbookConfigMap, accessSecret and serviceAccountName")
	}
	if spec.AutomountServiceAccountToken != nil && !*spec.AutomountServiceAccountToken {
		return fmt.Errorf("SQL templates require a mounted service account token")
	}
	for _, mount := range spec.FileMounts {
		if mount.MountPath == "/runbook" || mount.MountPath == "/access" {
			return fmt.Errorf("the Job template supplies the /runbook and /access mounts")
		}
	}
	for _, item := range env {
		if item.Name == "SOURCE" || item.Name == "TARGET" {
			return fmt.Errorf("the Job template derives SOURCE and TARGET from the operation")
		}
		if spec.Template == "postgres/handoff" && item.Name == "KFM_OPERATION_TOKEN" {
			return fmt.Errorf("the PostgreSQL Job template derives KFM_OPERATION_TOKEN from the operation")
		}
	}
	return nil
}

func expandJobTemplate(
	spec *failover.JobAction, env []failover.EnvVar, image, direction string,
) (*failover.JobAction, []failover.EnvVar, error) {
	if err := validateJobTemplate(spec, env); err != nil {
		return nil, nil, err
	}
	if spec.Template == "" {
		return spec, env, nil
	}
	if image == "" {
		return nil, nil, fmt.Errorf("configure the KFM helpers image to run a Job template")
	}
	source, target := "pri", "fo"
	switch direction {
	case "failover":
	case "failback":
		source, target = target, source
	default:
		return nil, nil, fmt.Errorf("SQL templates require a failover or failback direction")
	}

	expanded := spec.DeepCopy()
	engine, phase, _ := strings.Cut(expanded.Template, "/")
	expanded.Image = image
	expanded.Command = []string{"python3", "-u", "/opt/kfm/handoff.py", engine, phase}
	expanded.AutomountServiceAccountToken = new(true)
	if expanded.RunAsUser == nil {
		expanded.RunAsUser = new(int64(65532))
	}
	if expanded.ActiveDeadlineSeconds == nil {
		expanded.ActiveDeadlineSeconds = new(int64(1800))
	}
	if expanded.MaxRetries == nil && expanded.Template == "postgres/verify" {
		expanded.MaxRetries = new(int32(1))
	}
	if expanded.PodLabels == nil {
		expanded.PodLabels = make(map[string]string, 2)
	}
	expanded.PodLabels["s24.dev/trusted-mesh-access"] = enabledLabelValue
	expanded.PodLabels["app"] = "sql-handoff"
	expanded.FileMounts = append([]failover.JobFileMount{
		{MountPath: "/runbook", ConfigMap: &failover.JobConfigMapFiles{Name: expanded.RunbookConfigMap}},
		{MountPath: "/access", Secret: &failover.JobSecretFiles{SecretName: expanded.AccessSecret}},
	}, expanded.FileMounts...)
	env = append([]failover.EnvVar{{Name: "SOURCE", Value: source}, {Name: "TARGET", Value: target}}, env...)
	return expanded, env, nil
}
