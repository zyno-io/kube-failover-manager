package vultr

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

func TestMaintenanceFingerprintThroughWireGuard(t *testing.T) {
	relayIP := netip.MustParseAddr("10.242.251.1")
	peerIP := netip.MustParseAddr("10.242.251.2")
	relayKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	peerKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	reserved, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	endpoint := reserved.LocalAddr().(*net.UDPAddr).AddrPort()
	if err := reserved.Close(); err != nil {
		t.Fatal(err)
	}

	tun, workerNet, err := netstack.CreateNetTUN([]netip.Addr{peerIP}, nil, 1380)
	if err != nil {
		t.Fatal(err)
	}
	guest := device.NewDevice(tun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	t.Cleanup(guest.Close)
	config := fmt.Sprintf("private_key=%x\npublic_key=%x\nallowed_ip=%s/32\nendpoint=%s\npersistent_keepalive_interval=1\n",
		peerKey.Bytes(), relayKey.PublicKey().Bytes(), relayIP, endpoint)
	if err := guest.IpcSet(config); err != nil {
		t.Fatal(err)
	}
	if err := guest.Up(); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := workerNet.ListenTCPAddrPort(netip.AddrPortFrom(peerIP, 50000))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	done := make(chan error, 1)
	go func() {
		raw, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = raw.Close() }()
		server := tls.Server(raw, &tls.Config{
			MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		})
		done <- server.Handshake()
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	got, err := maintenanceFingerprint(ctx, relayIP, peerIP, endpoint.Port(), relayKey, peerKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	if got != base64.StdEncoding.EncodeToString(want[:]) {
		t.Fatal("fingerprint must match the certificate observed through the authenticated peer")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	released, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(endpoint))
	if err != nil {
		t.Fatal("issuer left its enrollment socket open after attestation")
	}
	_ = released.Close()
}
