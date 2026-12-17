package workerautoscaler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

// TalosEnrollment uses an out-of-band attestation from a trusted enrollment
// authority. Neither the to-be-enrolled node nor a first connection to its
// maintenance API can establish that node's identity.
type TalosEnrollment struct {
	Attestations coreclient.ConfigMapInterface
	ConfigDir    string
	RuntimeDir   string
	Binary       string
}

type attestation struct {
	RequestID      string    `json:"requestID"`
	InstanceID     string    `json:"instanceID"`
	PrivateAddress string    `json:"privateAddress"`
	PoolRevision   string    `json:"poolRevision"`
	Fingerprint    string    `json:"fingerprint"`
	Expires        time.Time `json:"expires"`
}

func (t TalosEnrollment) Apply(ctx context.Context, p Pool, m Machine, instance Instance) error {
	cm, err := t.Attestations.Get(ctx, "attest-"+m.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("waiting for trusted Talos endpoint attestation: %w", err)
	}
	var proof attestation
	if err := json.Unmarshal([]byte(cm.Data["attestation.json"]), &proof); err != nil {
		return fmt.Errorf("invalid Talos endpoint attestation")
	}
	if proof.RequestID != m.ID || proof.PoolRevision != m.Revision ||
		proof.InstanceID != instance.ID || proof.PrivateAddress != instance.Address.String() ||
		!proof.Expires.After(time.Now()) || proof.Expires.After(time.Now().Add(15*time.Minute)) {
		return fmt.Errorf("the Talos endpoint attestation does not match the pending worker")
	}
	return t.ApplyPinned(ctx, p, m, instance, proof.Fingerprint, nil)
}

// ApplyPinned delivers the configured worker template to an authenticated
// maintenance endpoint using its verified public-key fingerprint.
func (t TalosEnrollment) ApplyPinned(ctx context.Context, p Pool, m Machine, instance Instance, fingerprint string, networkPatch []byte) error {
	decoded, err := base64.StdEncoding.DecodeString(fingerprint)
	if err != nil || len(decoded) != sha256.Size {
		return fmt.Errorf("invalid maintenance public-key fingerprint")
	}
	file := filepath.Join(t.ConfigDir, p.ID+".yaml")
	config, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read rendered Talos worker config: %w", err)
	}
	sum := sha256.Sum256(config)
	if hex.EncodeToString(sum[:]) != p.WorkerConfigSHA256 {
		return fmt.Errorf("rendered Talos worker config digest differs from pool profile")
	}
	patch, err := workerPatch(config, p, m)
	if err != nil {
		return err
	}
	if len(networkPatch) != 0 {
		patch = append(append(patch, "\n---\n"...), networkPatch...)
	}
	// Kubernetes can swap the mounted Secret between the digest check and
	// talosctl opening the file. Apply the exact worker bytes we checked.
	verified, err := writePrivateFile(t.RuntimeDir, "worker-config-*.yaml", config)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(verified) }()
	overlay, err := writePrivateFile(t.RuntimeDir, "worker-patch-*.yaml", patch)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(overlay) }()
	bounded, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(bounded, t.Binary, "apply-config", "--insecure", "--nodes", instance.Address.String(),
		"--cert-fingerprint", fingerprint, "--file", verified, "--config-patch", "@"+overlay)
	if err := cmd.Run(); err != nil {
		// Talos CLI output may contain parts of the worker configuration.
		return fmt.Errorf("apply Talos configuration to the attested worker: %w", err)
	}
	return nil
}

func writePrivateFile(directory, pattern string, data []byte) (string, error) {
	file, err := os.CreateTemp(directory, pattern)
	if err != nil {
		return "", err
	}
	name := file.Name()
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(name)
		return "", errors.Join(writeErr, closeErr)
	}
	return name, nil
}

func workerPatch(config []byte, p Pool, m Machine) ([]byte, error) {
	decoder := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(config), 4096)
	var machineDocument bool
	for {
		var doc struct {
			Version string `json:"version"`
			Kind    string `json:"kind"`
			Machine struct {
				Type string `json:"type"`
			} `json:"machine"`
		}
		err := decoder.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil || doc.Kind == "HostnameConfig" {
			return nil, fmt.Errorf("invalid worker config or a machine-specific hostname is already assigned")
		}
		if doc.Version == "v1alpha1" && doc.Machine.Type == "worker" && !machineDocument {
			machineDocument = true
		} else if doc.Version != "" || doc.Machine.Type != "" {
			return nil, fmt.Errorf("expected exactly one Talos v1alpha1 worker config")
		}
	}
	if !machineDocument {
		return nil, fmt.Errorf("rendered Talos config must contain a worker document")
	}
	labels := map[string]string{PoolLabel: p.ID}
	for key, value := range p.Labels {
		if p.CSI == nil || key != p.CSI.TopologyKey {
			labels[key] = value
		}
	}
	taints := map[string]string{StartupTaint: "pending:" + string(corev1.TaintEffectNoSchedule)}
	for _, taint := range p.Taints {
		taints[taint.Key] = strings.Join([]string{taint.Value, string(taint.Effect)}, ":")
	}
	machine, err := json.Marshal(map[string]any{"machine": map[string]any{"nodeLabels": labels, "nodeTaints": taints,
		"kubelet": map[string]any{"nodeIP": map[string]any{"validSubnets": []string{p.PrivateCIDR.String()}}}}})
	if err != nil {
		return nil, err
	}
	hostname, err := json.Marshal(map[string]string{"apiVersion": "v1alpha1", "kind": "HostnameConfig", "auto": "off", "hostname": m.Name})
	if err != nil {
		return nil, err
	}
	return bytes.Join([][]byte{machine, hostname}, []byte("\n---\n")), nil
}
