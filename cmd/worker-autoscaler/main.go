package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/zyno-io/k8s-failover-manager/internal/vultr"
	worker "github.com/zyno-io/k8s-failover-manager/internal/workerautoscaler"
)

type options struct {
	config, inventory, namespace, address, tlsDir, caIdentity, tokenFile, workerConfigs, runtimeDir, talosctl string
	wireGuardEndpoint, wireGuardSubnet, wireGuardKeyFile                                                      string
	slackChannel, slackTokenFile                                                                              string
}

func main() {
	var o options
	flag.StringVar(&o.config, "config", "/etc/kfm-workers/pools.json", "pool configuration file")
	flag.StringVar(&o.inventory, "inventory", "", "pre-provisioned inventory ConfigMap")
	flag.StringVar(&o.namespace, "namespace", os.Getenv("POD_NAMESPACE"), "controller and inventory namespace")
	flag.StringVar(&o.address, "listen", ":9443", "Cluster Autoscaler gRPC listen address")
	flag.StringVar(&o.tlsDir, "tls", "/etc/kfm-workers-tls", "TLS certificate, key and client CA directory")
	flag.StringVar(&o.caIdentity, "client-identity", "", "required URI SAN on the Cluster Autoscaler client certificate")
	flag.StringVar(&o.tokenFile, "vultr-token", "/etc/kfm-vultr/token", "Vultr worker API token file")
	flag.StringVar(&o.workerConfigs, "worker-configs", "/etc/kfm-worker-configs", "rendered Talos worker config directory")
	flag.StringVar(&o.runtimeDir, "runtime-dir", "/run/kfm-workers", "private scratch directory")
	flag.StringVar(&o.talosctl, "talosctl", "/talosctl", "pinned talosctl executable")
	flag.StringVar(&o.wireGuardEndpoint, "wireguard-endpoint", "", "private VPC IPv4:UDP port for WireGuard enrollment")
	flag.StringVar(&o.wireGuardSubnet, "wireguard-subnet", "", "dedicated IPv4 /30 for the enrollment tunnel")
	flag.StringVar(&o.wireGuardKeyFile, "wireguard-key-file", "", "raw 32-byte WireGuard enrollment seed file")
	flag.StringVar(&o.slackChannel, "slack-channel", "", "Slack channel ID for completed worker scale events")
	flag.StringVar(&o.slackTokenFile, "slack-token-file", "/etc/kfm-slack/token", "Slack bot token file")
	flag.Parse()
	ctrl.SetLogger(zap.New())
	if err := run(ctrl.SetupSignalHandler(), o); err != nil {
		slog.Error("Worker autoscaler stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, o options) error {
	if o.namespace == "" || o.inventory == "" || o.caIdentity == "" {
		return errors.New("namespace, inventory ConfigMap and Cluster Autoscaler client identity are required")
	}
	data, err := os.ReadFile(o.config)
	if err != nil {
		return err
	}
	var config worker.Config
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return fmt.Errorf("invalid worker pool configuration: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("worker pool configuration must contain exactly one JSON object")
	}
	token, err := os.ReadFile(o.tokenFile)
	if err != nil || strings.TrimSpace(string(token)) == "" {
		return errors.New("a Vultr worker API token is required")
	}
	transport, err := serverTLS(o)
	if err != nil {
		return err
	}
	restConfig, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return err
	}
	configMaps := client.CoreV1().ConfigMaps(o.namespace)
	talos := worker.TalosEnrollment{
		Attestations: configMaps, ConfigDir: o.workerConfigs, RuntimeDir: o.runtimeDir, Binary: o.talosctl,
	}
	provider := vultr.NewWorkerClient(strings.TrimSpace(string(token)), config.ClusterID)
	enrollment, err := enrollmentMethod(o, provider, talos, config)
	if err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(restConfig, manager.Options{
		LeaderElection: true, LeaderElectionID: config.ClusterID + "-kfm-workers", LeaderElectionNamespace: o.namespace,
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	if err != nil {
		return err
	}
	var events chan<- worker.ScaleEvent
	if channel := strings.TrimSpace(o.slackChannel); channel != "" {
		slack := newSlackNotifier(channel, o.slackTokenFile)
		events = slack.events
		if err := mgr.Add(slack); err != nil {
			return err
		}
	}
	controller, err := worker.New(config, worker.ConfigMapStore{Client: configMaps, Name: o.inventory}, client,
		map[string]worker.Provider{"vultr": provider}, enrollment, events)
	if err != nil {
		return err
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(transport)), grpc.MaxRecvMsgSize(1<<20))
	controller.RegisterGRPC(server)
	if err := mgr.Add(&workerService{address: o.address, server: server, controller: controller}); err != nil {
		return err
	}
	return mgr.Start(ctx)
}

func enrollmentMethod(
	o options, provider *vultr.WorkerClient, talos worker.TalosEnrollment, config worker.Config,
) (worker.Enrollment, error) {
	if o.wireGuardEndpoint == "" && o.wireGuardSubnet == "" && o.wireGuardKeyFile == "" {
		return talos, nil
	}
	endpoint, err := netip.ParseAddrPort(o.wireGuardEndpoint)
	if err != nil {
		return nil, errors.New("configure a valid WireGuard enrollment endpoint")
	}
	subnet, err := netip.ParsePrefix(o.wireGuardSubnet)
	if err != nil {
		return nil, errors.New("configure a valid WireGuard enrollment subnet")
	}
	key, err := os.ReadFile(o.wireGuardKeyFile)
	if err != nil {
		return nil, errors.New("read the WireGuard enrollment seed")
	}
	return vultr.NewWireGuardEnrollment(provider, talos, config, endpoint, subnet, key)
}

type workerService struct {
	address    string
	server     *grpc.Server
	controller *worker.Controller
}

func (*workerService) NeedLeaderElection() bool { return true }

func (s *workerService) Start(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.address)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	reconcileDone := make(chan struct{})
	runContext, cancel := context.WithCancel(ctx)
	defer func() { cancel(); <-reconcileDone }()
	go func() { defer close(reconcileDone); s.controller.Run(runContext) }()
	stop := context.AfterFunc(ctx, s.server.Stop)
	defer stop()
	err = s.server.Serve(listener)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func serverTLS(o options) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(filepath.Join(o.tlsDir, "tls.crt"), filepath.Join(o.tlsDir, "tls.key"))
	if err != nil {
		return nil, err
	}
	clientCA, err := os.ReadFile(filepath.Join(o.tlsDir, "ca.crt"))
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(clientCA) {
		return nil, errors.New("missing Cluster Autoscaler client CA certificates")
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.VerifiedChains) == 0 {
				return errors.New("unverified Cluster Autoscaler client")
			}
			for _, uri := range state.PeerCertificates[0].URIs {
				if uri.String() == o.caIdentity {
					return nil
				}
			}
			return errors.New("unexpected Cluster Autoscaler client identity")
		},
	}, nil
}
