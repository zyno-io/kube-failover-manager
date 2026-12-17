package workerautoscaler

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestApplyUsesVerifiedSnapshotWhenSecretRotates(t *testing.T) {
	dir := t.TempDir()
	pool := testPool()
	workerYAML := []byte("version: v1alpha1\nmachine:\n  type: worker\n")
	sum := sha256.Sum256(workerYAML)
	pool.WorkerConfigSHA256 = hex.EncodeToString(sum[:])
	source := filepath.Join(dir, pool.ID+".yaml")
	if err := os.WriteFile(source, workerYAML, 0600); err != nil {
		t.Fatal(err)
	}

	machine := Machine{ID: "request", Name: "kfm-edge-fixture", Revision: pool.revision()}
	instance := Instance{ID: "provider-id", Address: netip.MustParseAddr("10.5.0.3")}
	proof := attestation{
		RequestID: machine.ID, InstanceID: instance.ID, PrivateAddress: instance.Address.String(),
		PoolRevision: machine.Revision, Fingerprint: base64.StdEncoding.EncodeToString(sum[:]),
		Expires: time.Now().Add(time.Minute),
	}
	data, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "attest-" + machine.Name, Namespace: "kfm"},
		Data:       map[string]string{"attestation.json": string(data)},
	})

	t.Setenv("TEST_WORKER_SOURCE", source)
	t.Setenv("TEST_WORKER_SUM", pool.WorkerConfigSHA256)
	t.Setenv("TEST_WORKER_FINGERPRINT", proof.Fingerprint)
	binary := filepath.Join(dir, "talosctl")
	const cli = `#!/bin/sh
set -eu
[ "$1" = "apply-config" ]
[ "$5" = "--cert-fingerprint" ]
[ "$6" = "$TEST_WORKER_FINGERPRINT" ]
[ "$7" = "--file" ]
[ "$8" != "$TEST_WORKER_SOURCE" ]
printf 'rotated Secret\n' > "$TEST_WORKER_SOURCE"
case "$(uname -s)" in
    Linux) actual=$(sha256sum "$8") ;;
    *) actual=$(shasum -a 256 "$8") ;;
esac
[ "${actual%% *}" = "$TEST_WORKER_SUM" ]
`
	if err := os.WriteFile(binary, []byte(cli), 0700); err != nil {
		t.Fatal(err)
	}
	enroller := TalosEnrollment{
		Attestations: client.CoreV1().ConfigMaps("kfm"), ConfigDir: dir, RuntimeDir: dir, Binary: binary,
	}
	if err := enroller.Apply(t.Context(), pool, machine, instance); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("verified configuration or patch was retained: %v %v", entries, err)
	}
}
