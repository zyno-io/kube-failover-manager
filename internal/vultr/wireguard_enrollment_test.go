package vultr

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	worker "github.com/zyno-io/k8s-failover-manager/internal/workerautoscaler"
)

type bootstrapFixture struct {
	instance *worker.Instance
	data     string
	reboots  int
	updates  int
}

func (f *bootstrapFixture) Lookup(context.Context, worker.Pool, worker.Machine) (*worker.Instance, error) {
	return f.instance, nil
}

func (*bootstrapFixture) BootMediaAttached(context.Context, worker.Pool, worker.Machine) (bool, error) {
	return true, nil
}

func (f *bootstrapFixture) bootstrapUserData(context.Context, string) (string, error) {
	return f.data, nil
}

func (f *bootstrapFixture) setBootstrapUserData(_ context.Context, _ string, data string) error {
	f.updates++
	f.data = data
	return nil
}

func (f *bootstrapFixture) rebootBootstrap(context.Context, string) error {
	f.reboots++
	return nil
}

func wireGuardFixture(t *testing.T) (*WireGuardEnrollment, *bootstrapFixture, worker.Pool, worker.Machine) {
	t.Helper()
	pool := worker.Pool{
		Provider: "vultr", DisablePublicIPv4: true, PrivateCIDR: netip.MustParsePrefix("172.24.28.0/24"), BootTimeoutSeconds: 1200,
	}
	seed := make([]byte, 32)
	seed[0] = 17
	w, err := NewWireGuardEnrollment(nil, worker.TalosEnrollment{}, worker.Config{ClusterID: "edge", Pools: []worker.Pool{pool}},
		netip.MustParseAddrPort("172.24.28.4:51871"), netip.MustParsePrefix("10.242.251.0/30"), seed)
	if err != nil {
		t.Fatal(err)
	}
	m := worker.Machine{ID: "request-a", InstanceID: "eaedb42b-51dc-4ecb-a0c1-e68aad162c8f", Revision: "revision-a", Since: time.Now()}
	f := &bootstrapFixture{instance: &worker.Instance{ID: m.InstanceID, Address: netip.MustParseAddr("172.24.28.5"), Active: true}}
	w.provider = f
	return w, f, pool, m
}

func TestWireGuardStagesUserDataAndPersistsProofBeforeApply(t *testing.T) {
	w, provider, pool, m := wireGuardFixture(t)
	now := time.Now()
	w.now = func() time.Time { return now }
	w.probe = func(_ context.Context, relay, peer netip.Addr, port uint16, server *ecdh.PrivateKey, guest *ecdh.PublicKey) (string, error) {
		if relay.String() != "10.242.251.1" || peer.String() != "10.242.251.2" || port != 51871 ||
			server.PublicKey().Equal(guest) {
			t.Fatal("incorrect enrollment peer")
		}
		return "authenticated-fingerprint", nil
	}
	ctx := t.Context()
	if ready, err := w.Prepare(ctx, pool, &m, *provider.instance); err != nil || ready || provider.updates != 0 ||
		m.Bootstrap.UserDataHash == "" || m.Bootstrap.Expires != now.Add(bootstrapLifetime) {
		t.Fatal("first reconciliation must persist the exact data digest and expiry before writing to Vultr")
	}
	if ready, err := w.Prepare(ctx, pool, &m, *provider.instance); err != nil || ready || provider.reboots != 1 || provider.updates != 1 {
		t.Fatalf("prepare exact bootstrap data and boot: ready=%t error=%v", ready, err)
	}
	decoded, err := base64.StdEncoding.DecodeString(provider.data)
	if err != nil || !strings.Contains(string(decoded), `address: 172.24.28.5/24`) ||
		!strings.Contains(string(decoded), `endpoint: 172.24.28.4:51871`) ||
		!strings.Contains(string(decoded), `kind: WireguardConfig`) {
		t.Fatal("bootstrap data must include the verified VPC and the authenticated tunnel")
	}
	if ready, err := w.Prepare(ctx, pool, &m, *provider.instance); err != nil || ready || m.Bootstrap.Fingerprint == "" {
		t.Fatal("fingerprint must be saved before applying a Talos configuration")
	}
	if ready, err := w.Prepare(ctx, pool, &m, *provider.instance); err != nil || !ready || provider.reboots != 1 {
		t.Fatal("persisted proof must prevent any further bootstrap reboot")
	}
	for range 2 {
		if err := w.Revoke(ctx, pool, m); err != nil || provider.data != "" || provider.updates != 2 {
			t.Fatalf("revoke must clear data and remain idempotent: %v", err)
		}
	}
}

func TestExpiredBootstrapCannotReopenPeerOrReboot(t *testing.T) {
	w, provider, pool, m := wireGuardFixture(t)
	now := time.Now()
	w.now = func() time.Time { return now }
	for range 2 {
		if _, err := w.Prepare(t.Context(), pool, &m, *provider.instance); err != nil {
			t.Fatal(err)
		}
	}
	w.probe = func(context.Context, netip.Addr, netip.Addr, uint16, *ecdh.PrivateKey, *ecdh.PublicKey) (string, error) {
		return "", errors.New("maintenance peer unavailable")
	}
	if _, err := w.Prepare(t.Context(), pool, &m, *provider.instance); err != nil || provider.reboots != 1 {
		t.Fatal("reboot retried before its delay")
	}
	now = m.Bootstrap.Expires
	w.probe = func(context.Context, netip.Addr, netip.Addr, uint16, *ecdh.PrivateKey, *ecdh.PublicKey) (string, error) {
		t.Fatal("expired bootstrap opened the peer")
		return "", nil
	}
	if ready, err := w.Prepare(t.Context(), pool, &m, *provider.instance); err == nil || ready || provider.reboots != 1 {
		t.Fatal("expired bootstrap performed a provider action")
	}
	if err := w.Revoke(t.Context(), pool, m); err != nil || provider.data != "" {
		t.Fatalf("clear expired bootstrap data: %v", err)
	}
}

func TestWireGuardRefusesUnexpectedUserDataAndChangedAddress(t *testing.T) {
	w, provider, pool, m := wireGuardFixture(t)
	if _, err := w.Prepare(t.Context(), pool, &m, *provider.instance); err != nil {
		t.Fatal(err)
	}
	provider.data = "different-data"
	if _, err := w.Prepare(t.Context(), pool, &m, *provider.instance); err == nil {
		t.Fatal("unexpected user data overwritten")
	}
	if err := w.Revoke(t.Context(), pool, m); err == nil || provider.updates != 0 {
		t.Fatal("unexpected user data cleared")
	}
	provider.instance.Address = netip.MustParseAddr("172.24.28.6")
	if _, err := w.Prepare(t.Context(), pool, &m, *provider.instance); err == nil || provider.reboots != 0 {
		t.Fatal("worker address change must invalidate pending proof")
	}
}
