package vultr

import (
	"context"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strconv"
	"time"

	worker "github.com/zyno-io/k8s-failover-manager/internal/workerautoscaler"
)

const (
	bootstrapLifetime = 15 * time.Minute
	bootstrapRetry    = 90 * time.Second
	bootstrapProbe    = 8 * time.Second
)

type wireGuardProvider interface {
	Lookup(context.Context, worker.Pool, worker.Machine) (*worker.Instance, error)
	BootMediaAttached(context.Context, worker.Pool, worker.Machine) (bool, error)
	bootstrapUserData(context.Context, string) (string, error)
	setBootstrapUserData(context.Context, string, string) error
	rebootBootstrap(context.Context, string) error
}

type WireGuardEnrollment struct {
	provider  wireGuardProvider
	talos     worker.TalosEnrollment
	seed      [32]byte
	clusterID string
	endpoint  netip.AddrPort
	subnet    netip.Prefix
	now       func() time.Time
	probe     func(context.Context, netip.Addr, netip.Addr, uint16, *ecdh.PrivateKey, *ecdh.PublicKey) (string, error)
}

func NewWireGuardEnrollment(provider *WorkerClient, talos worker.TalosEnrollment, config worker.Config,
	endpoint netip.AddrPort, subnet netip.Prefix, seed []byte,
) (*WireGuardEnrollment, error) {
	if !endpoint.Addr().Is4() || !endpoint.Addr().IsPrivate() || endpoint.Port() < 1024 ||
		!subnet.Addr().Is4() || !subnet.Addr().IsPrivate() || subnet.Bits() != 30 || subnet != subnet.Masked() ||
		len(seed) != 32 {
		return nil, fmt.Errorf("WireGuard enrollment requires a private IPv4 endpoint, a private /30 and a 32-byte seed")
	}
	for _, pool := range config.Pools {
		if pool.Provider != "vultr" || !pool.DisablePublicIPv4 || !pool.PrivateCIDR.Contains(endpoint.Addr()) || pool.PrivateCIDR.Overlaps(subnet) {
			return nil, fmt.Errorf("pool %q requires a Vultr VPC containing the WireGuard endpoint and a distinct tunnel subnet", pool.ID)
		}
	}
	return &WireGuardEnrollment{
		provider: provider, talos: talos, seed: [32]byte(seed), clusterID: config.ClusterID,
		endpoint: endpoint, subnet: subnet, now: time.Now, probe: maintenanceFingerprint,
	}, nil
}

func (w *WireGuardEnrollment) key(purpose string, fields ...string) *ecdh.PrivateKey {
	mac := hmac.New(sha256.New, w.seed[:])
	for _, field := range append([]string{"kfm-wireguard-v1", purpose, w.clusterID}, fields...) {
		_, _ = mac.Write([]byte(strconv.Itoa(len(field)) + ":" + field))
	}
	// X25519 accepts every 32-byte private-key encoding.
	key, _ := ecdh.X25519().NewPrivateKey(mac.Sum(nil))
	return key
}

func (w *WireGuardEnrollment) Prepare(ctx context.Context, pool worker.Pool, m *worker.Machine, instance worker.Instance) (bool, error) {
	if instance.ID != m.InstanceID || !instanceIDPattern.MatchString(m.InstanceID) ||
		!pool.PrivateCIDR.Contains(instance.Address) || instance.Address == w.endpoint.Addr() {
		return false, fmt.Errorf("WireGuard enrollment requires the exact instance and its verified VPC address")
	}
	serverKey := w.key("relay")
	peerKey := w.key("worker", m.ID, m.InstanceID, m.Revision, instance.Address.String())
	relayIP := w.subnet.Addr().Next()
	peerIP := relayIP.Next()
	userData := w.userData(pool, instance, relayIP, peerIP, serverKey.PublicKey(), peerKey)
	now := w.now()
	state := &m.Bootstrap
	if state.UserDataHash == "" {
		state.Address = instance.Address.String()
		state.Expires = now.Add(bootstrapLifetime)
		if bootDeadline := m.Since.Add(time.Duration(pool.BootTimeoutSeconds) * time.Second); bootDeadline.Before(state.Expires) {
			state.Expires = bootDeadline
		}
		state.UserDataHash = userDataHash(userData)
		m.Reason = "PreparingWireGuardEnrollment"
		return false, nil
	}
	if state.Revoked || !state.Expires.After(now) || state.Address != instance.Address.String() ||
		state.UserDataHash != userDataHash(userData) {
		return false, fmt.Errorf("WireGuard bootstrap no longer matches the pending instance")
	}
	if state.Fingerprint != "" {
		return true, nil
	}
	ctx, stop := context.WithDeadline(ctx, state.Expires)
	defer stop()
	attached, err := w.provider.BootMediaAttached(ctx, pool, *m)
	if err != nil || !attached {
		return false, fmt.Errorf("verify mounted bootstrap ISO before WireGuard enrollment: attached=%t, error=%v", attached, err)
	}
	if state.RetryAfter.IsZero() {
		return false, w.startBootstrap(ctx, m, userData)
	}

	deadline := now.Add(bootstrapProbe)
	if state.Expires.Before(deadline) {
		deadline = state.Expires
	}
	probeCtx, cancel := context.WithDeadline(ctx, deadline)
	fingerprint, err := w.probe(probeCtx, relayIP, peerIP, w.endpoint.Port(), serverKey, peerKey.PublicKey())
	cancel()
	if err == nil {
		state.Fingerprint = fingerprint
		m.Reason = "WireGuardEndpointVerified"
		return false, nil
	}
	now = w.now()
	if ctx.Err() == nil && now.Before(state.Expires) && !now.Before(state.RetryAfter) {
		// A crash or an ambiguous reboot response can leave a prepared worker
		// in maintenance. Reboot retries stop before any join material is sent.
		return false, w.startBootstrap(ctx, m, userData)
	}
	m.Reason = "WaitingForWireGuardPeer"
	return false, nil
}

func (w *WireGuardEnrollment) startBootstrap(ctx context.Context, m *worker.Machine, data string) error {
	current, err := w.provider.bootstrapUserData(ctx, m.InstanceID)
	if err != nil {
		return err
	}
	switch current {
	case "":
		if err := w.provider.setBootstrapUserData(ctx, m.InstanceID, data); err != nil {
			return err
		}
		stored, err := w.provider.bootstrapUserData(ctx, m.InstanceID)
		if err != nil {
			return err
		}
		if stored != data {
			return fmt.Errorf("provider returned different WireGuard bootstrap data")
		}
	case data:
	default:
		return fmt.Errorf("refusing to replace unrelated Vultr user data")
	}
	m.Bootstrap.RetryAfter = w.now().Add(bootstrapRetry)
	m.Reason = "WaitingForWireGuardPeer"
	return w.provider.rebootBootstrap(ctx, m.InstanceID)
}

func (w *WireGuardEnrollment) Apply(ctx context.Context, pool worker.Pool, m worker.Machine, instance worker.Instance) error {
	state := m.Bootstrap
	if state.Revoked || !state.Expires.After(w.now()) || instance.ID != m.InstanceID ||
		state.Address != instance.Address.String() || state.Fingerprint == "" {
		return fmt.Errorf("the verified WireGuard maintenance fingerprint is unavailable")
	}
	bounded, cancel := context.WithDeadline(ctx, state.Expires)
	defer cancel()
	return w.talos.ApplyPinned(bounded, pool, m, instance, state.Fingerprint, vpcLink(pool, instance))
}

func (w *WireGuardEnrollment) Revoke(ctx context.Context, pool worker.Pool, m worker.Machine) error {
	instance, err := w.provider.Lookup(ctx, pool, m)
	if err != nil || instance == nil {
		return err
	}
	current, err := w.provider.bootstrapUserData(ctx, instance.ID)
	if err != nil || current == "" {
		return err
	}
	if userDataHash(current) != m.Bootstrap.UserDataHash {
		return fmt.Errorf("refusing to clear unrelated Vultr user data")
	}
	if err := w.provider.setBootstrapUserData(ctx, instance.ID, ""); err != nil {
		return err
	}
	remaining, err := w.provider.bootstrapUserData(ctx, instance.ID)
	if err != nil {
		return err
	}
	if remaining != "" {
		return fmt.Errorf("provider still reports worker bootstrap user data")
	}
	return nil
}

func vpcLink(pool worker.Pool, instance worker.Instance) []byte {
	address := netip.PrefixFrom(instance.Address, pool.PrivateCIDR.Bits())
	return fmt.Appendf(nil, `apiVersion: v1alpha1
kind: LinkConfig
name: eth1
up: true
mtu: 1450
addresses:
  - address: %s
`, address)
}

func (w *WireGuardEnrollment) userData(pool worker.Pool, instance worker.Instance, relayIP, peerIP netip.Addr,
	serverKey *ecdh.PublicKey, peerKey *ecdh.PrivateKey,
) string {
	address := netip.PrefixFrom(peerIP, w.subnet.Bits())
	relayKey := base64.StdEncoding.EncodeToString(serverKey.Bytes())
	workerKey := base64.StdEncoding.EncodeToString(peerKey.Bytes())
	tunnel := fmt.Appendf(nil, `apiVersion: v1alpha1
kind: WireguardConfig
name: wg-enroll
mtu: 1380
addresses:
  - address: %s
privateKey: %s
peers:
  - publicKey: %s
    endpoint: %s
    persistentKeepaliveInterval: 5s
    allowedIPs:
      - %s/32
---
`, address, workerKey, relayKey, w.endpoint, relayIP)
	return base64.StdEncoding.EncodeToString(append(tunnel, vpcLink(pool, instance)...))
}

func userDataHash(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func (c *WorkerClient) bootstrapUserData(ctx context.Context, id string) (string, error) {
	var result struct {
		UserData struct {
			Data *string `json:"data"`
		} `json:"user_data"`
	}
	if err := c.request(ctx, "GET", "/instances/"+id+"/user-data", nil, &result); err != nil {
		return "", err
	}
	if result.UserData.Data == nil {
		return "", fmt.Errorf("provider returned an unknown user data state")
	}
	return *result.UserData.Data, nil
}

func (c *WorkerClient) setBootstrapUserData(ctx context.Context, id, data string) error {
	return c.request(ctx, "PATCH", "/instances/"+id, map[string]string{"user_data": data}, nil)
}

func (c *WorkerClient) rebootBootstrap(ctx context.Context, id string) error {
	return c.request(ctx, "POST", "/instances/"+id+"/reboot", nil, nil)
}
