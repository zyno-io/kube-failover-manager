package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strings"
	"syscall"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
	"github.com/zyno-io/k8s-failover-manager/internal/console"
)

func profiles(raw string) (map[client.ObjectKey]string, error) {
	var labels map[string]string
	if err := json.Unmarshal([]byte(raw), &labels); err != nil {
		return nil, fmt.Errorf("decode KFM_CONSOLE_PROFILES: %w", err)
	}
	profiles := make(map[client.ObjectKey]string, len(labels))
	for key, label := range labels {
		namespace, name, ok := strings.Cut(key, "/")
		if !ok || len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Label(name)) != 0 ||
			strings.TrimSpace(label) == "" {
			return nil, fmt.Errorf("KFM_CONSOLE_PROFILES requires namespace/name keys and display labels")
		}
		profiles[client.ObjectKey{Namespace: namespace, Name: name}] = label
	}
	return profiles, nil
}

func assets(dir string) (http.Handler, error) {
	root := os.DirFS(dir)
	if _, err := fs.Stat(root, "index.html"); err != nil {
		return nil, fmt.Errorf("read console assets: %w", err)
	}
	files := http.FileServerFS(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" && path.Ext(name) == "" {
			// Vue owns extensionless page routes; missing asset URLs stay 404.
			r = r.Clone(r.Context())
			r.URL.Path = "/"
			r.URL.RawPath = ""
		}
		files.ServeHTTP(w, r)
	}), nil
}

func podLogReader(core *coreclient.CoreV1Client) console.PodLogReader {
	return func(ctx context.Context, namespace, pod string, options *corev1.PodLogOptions) (io.ReadCloser, error) {
		return core.Pods(namespace).GetLogs(pod, options).Stream(ctx)
	}
}

func peerJobAccess(scheme *runtime.Scheme) (client.Client, console.PodLogReader, error) {
	kubeconfigPath := os.Getenv("KFM_PEER_JOB_KUBECONFIG")
	if kubeconfigPath == "" {
		return nil, nil, nil
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	if err != nil {
		return nil, nil, fmt.Errorf("load peer Job kubeconfig: %w", err)
	}
	cfg.Timeout = 10 * time.Second
	kube, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, err
	}
	core, err := coreclient.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	return kube, podLogReader(core), nil
}

func run(ctx context.Context) error {
	origin := os.Getenv("KFM_CONSOLE_ORIGIN")
	issuer := os.Getenv("KFM_OIDC_ISSUER")
	var native *console.OIDCLogin
	var authenticate func(context.Context, string) (console.Identity, error)
	var err error
	if issuer != "" {
		if os.Getenv("KFM_ACCESS_ISSUER") != "" || os.Getenv("KFM_ACCESS_AUDIENCE") != "" {
			return fmt.Errorf("select either native OIDC or Cloudflare Access for the KFM console")
		}
		native, err = console.NewOIDCLogin(ctx, console.OIDCConfig{
			Origin: origin, Issuer: issuer, ClientID: os.Getenv("KFM_OIDC_CLIENT_ID"),
			ClientSecret:   os.Getenv("KFM_OIDC_CLIENT_SECRET"),
			OperatorGroups: strings.Fields(os.Getenv("KFM_OIDC_OPERATOR_GROUPS")),
			ViewerGroups:   strings.Fields(os.Getenv("KFM_OIDC_VIEWER_GROUPS")),
		})
	} else {
		authenticate, err = console.CloudflareAccess(ctx, os.Getenv("KFM_ACCESS_ISSUER"), os.Getenv("KFM_ACCESS_AUDIENCE"))
	}
	if err != nil {
		return err
	}
	profiles, err := profiles(os.Getenv("KFM_CONSOLE_PROFILES"))
	if err != nil {
		return err
	}
	siteIDs := map[string]string{
		failover.OperationTargetPrimary:  os.Getenv("KFM_PRIMARY_SITE"),
		failover.OperationTargetFailover: os.Getenv("KFM_FAILOVER_SITE"),
	}
	readiness, err := console.ParseReadiness(os.Getenv("KFM_CONSOLE_READINESS"), profiles, siteIDs)
	if err != nil {
		return err
	}
	static, err := assets("/srv")
	if err != nil {
		return err
	}
	scheme := runtime.NewScheme()
	schemes := runtime.SchemeBuilder{
		failover.AddToScheme, batchv1.AddToScheme, corev1.AddToScheme, discoveryv1.AddToScheme,
	}
	if err := schemes.AddToScheme(scheme); err != nil {
		return err
	}
	config, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	config.Timeout = 10 * time.Second
	kube, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		return err
	}
	core, err := coreclient.NewForConfig(config)
	if err != nil {
		return err
	}
	peerKube, peerLogs, err := peerJobAccess(scheme)
	if err != nil {
		return err
	}
	api, err := console.New(console.Config{
		OpenPodLogs: podLogReader(core), PeerJobKube: peerKube, OpenPeerJobLogs: peerLogs,
		GrafanaURL: os.Getenv("KFM_GRAFANA_URL"), GrafanaLokiUID: os.Getenv("KFM_GRAFANA_LOKI_UID"),
		Kube: kube, Authenticate: authenticate, OIDC: native, Profiles: profiles,
		Origin: origin, Environment: os.Getenv("KFM_CONSOLE_ENVIRONMENT"),
		ClusterID: os.Getenv("CLUSTER_ID"), ClusterRole: os.Getenv("CLUSTER_ROLE"),
		SiteIDs: siteIDs, Readiness: readiness,
	})
	if err != nil {
		return err
	}
	go api.RunReadinessChecks(ctx)
	server := &http.Server{
		Addr: ":8080", Handler: api.Handler(static),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 12 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: 60 * time.Second,
	}
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := server.Shutdown(shutdown); err != nil {
				slog.Error("stop console", "error", err)
			}
		case <-stopped:
		}
	}()
	defer close(stopped)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("start KFM console", "error", err)
		os.Exit(1)
	}
}
