package vultr

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net/netip"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

func maintenanceFingerprint(ctx context.Context, relayIP, peerIP netip.Addr, port uint16,
	serverKey *ecdh.PrivateKey, workerKey *ecdh.PublicKey,
) (string, error) {
	tun, network, err := netstack.CreateNetTUN([]netip.Addr{relayIP}, nil, 1380)
	if err != nil {
		return "", fmt.Errorf("start WireGuard enrollment network: %w", err)
	}
	relay := device.NewDevice(tun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	defer relay.Close()
	// The socket and this request's only authorized peer disappear when
	// the probe ends, including on timeout, leader loss, and shutdown.
	config := fmt.Sprintf("private_key=%x\nlisten_port=%d\npublic_key=%x\nallowed_ip=%s/32\n",
		serverKey.Bytes(), port, workerKey.Bytes(), peerIP)
	if err := relay.IpcSet(config); err != nil {
		return "", fmt.Errorf("configure WireGuard enrollment peer")
	}
	if err := relay.Up(); err != nil {
		return "", fmt.Errorf("start WireGuard enrollment socket: %w", err)
	}
	raw, err := network.DialContextTCPAddrPort(ctx, netip.AddrPortFrom(peerIP, 50000))
	if err != nil {
		return "", err
	}
	defer func() { _ = raw.Close() }()
	// The WireGuard peer has already authenticated the remote endpoint.
	// Read the self-signed Talos key so talosctl can pin the later connection.
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} // #nosec G402
	talos := tls.Client(raw, tlsConfig)
	if err := talos.HandshakeContext(ctx); err != nil {
		return "", err
	}
	certificates := talos.ConnectionState().PeerCertificates
	if len(certificates) == 0 {
		return "", fmt.Errorf("maintenance endpoint supplied no Talos certificate")
	}
	digest := sha256.Sum256(certificates[0].RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(digest[:]), nil
}
