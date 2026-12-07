package console

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

func TestActionPodsAndLogs(t *testing.T) {
	t.Run("local", func(t *testing.T) { testActionPodsAndLogs(t, false) })
	t.Run("peer", func(t *testing.T) { testActionPodsAndLogs(t, true) })
}

func testActionPodsAndLogs(t *testing.T, peer bool) {
	t.Helper()
	fs := testProfile()
	fs.UID = "profile-uid"
	requested := metav1.NewTime(time.Date(2026, 12, 6, 22, 51, 0, 0, time.UTC))
	fs.Status.Transition = &failover.TransitionStatus{
		Phase:     failover.PhaseExecutingPreActions,
		Operation: &failover.OperationRequest{Mode: failover.OperationModePlanned, Target: failover.OperationTargetPrimary, RequestID: testID},
		PreActionResults: []failover.ActionResult{
			{Name: "handoff", Status: "Running", JobName: "handoff-job", StartedAt: &requested},
		},
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "handoff-job", Namespace: fs.Namespace, UID: "job-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(fs, failover.GroupVersion.WithKind("FailoverService"))},
	}}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "retry-pod", Namespace: fs.Namespace, UID: "pod-uid",
			Labels:          map[string]string{batchv1.ControllerUidLabel: string(job.UID)},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job"))},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "action", Image: "handoff:latest"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "action", RestartCount: 2,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
			}},
		},
	}
	other := pod.DeepCopy()
	other.Name, other.UID, other.OwnerReferences[0].UID = "other-pod", "other-pod-uid", "other-job-uid"
	scheme := runtime.NewScheme()
	schemes := runtime.SchemeBuilder{failover.AddToScheme, batchv1.AddToScheme, corev1.AddToScheme}
	if err := schemes.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	calls := 0
	cfg := Config{
		ClusterID: "recovery", ClusterRole: "failover", Environment: "Staging",
		Origin: testOrigin, Profiles: map[client.ObjectKey]string{client.ObjectKeyFromObject(fs): "PostgreSQL"},
		GrafanaURL: "https://grafana.example.test", GrafanaLokiUID: "loki",
		SiteIDs: map[string]string{failover.OperationTargetPrimary: "primary-site"},
		Authenticate: func(_ context.Context, assertion string) (Identity, error) {
			return Identity{DisplayName: "test@example.test", Role: assertion}, nil
		},
		OpenPodLogs: func(_ context.Context, namespace, name string, options *corev1.PodLogOptions) (io.ReadCloser, error) {
			calls++
			if namespace != "db" || name != pod.Name || options.Container != "action" || !options.Timestamps ||
				options.Follow || *options.TailLines != logTailLines || *options.LimitBytes != logTailBytes {
				t.Fatalf("unexpected log request: %s/%s %+v", namespace, name, options)
			}
			return io.NopCloser(strings.NewReader(strings.Repeat("x", logTailBytes+1))), nil
		},
	}
	clusterID := "recovery"
	if peer {
		clusterID = "primary-site"
		fs.Status.Transition.PreActionResults[0].JobCluster = failover.OperationTargetPrimary
		job.OwnerReferences = nil
		job.Annotations = map[string]string{"kfm.zyno.io/owner-uid": string(fs.UID)}
		cfg.Kube = fake.NewClientBuilder().WithScheme(scheme).WithObjects(fs).Build()
		cfg.PeerJobKube = fake.NewClientBuilder().WithScheme(scheme).WithObjects(job, pod, other).Build()
		cfg.OpenPeerJobLogs, cfg.OpenPodLogs = cfg.OpenPodLogs, nil
	} else {
		cfg.Kube = fake.NewClientBuilder().WithScheme(scheme).WithObjects(fs, job, pod, other).Build()
	}
	server, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler(http.NotFoundHandler())
	path := testPath + "/" + testID
	res := request(t, handler, http.MethodGet, path, "", "", "", "Operator", http.StatusOK)
	var op operation
	if err := json.Unmarshal(res.Body.Bytes(), &op); err != nil {
		t.Fatal(err)
	}
	if len(op.Actions) != 1 || op.Actions[0].Job == nil || len(op.Actions[0].Job.Pods) != 1 {
		t.Fatalf("expected one visible action Pod: %s", res.Body.String())
	}
	if !strings.Contains(op.Actions[0].Job.GrafanaLogsURL, clusterID) {
		t.Fatalf("Grafana logs did not use cluster %s", clusterID)
	}
	visible := op.Actions[0].Job.Pods[0]
	if visible.Name != pod.Name || len(visible.Containers) != 1 || visible.Containers[0].Reason != "ImagePullBackOff" ||
		visible.Containers[0].RestartCount != 2 {
		t.Fatalf("unexpected Pod status: %+v", visible)
	}
	logs := path + "/actions/pre-0/logs?container=action&pod="
	request(t, handler, http.MethodGet, logs+other.Name, "", "", "", "Operator", http.StatusNotFound)
	request(t, handler, http.MethodGet, logs+pod.Name, "", "", "", "Viewer", http.StatusForbidden)
	res = request(t, handler, http.MethodGet, logs+pod.Name, "", "", "", "Operator", http.StatusOK)
	var output struct{ Text string }
	if err := json.Unmarshal(res.Body.Bytes(), &output); err != nil || len(output.Text) != logTailBytes || calls != 1 {
		t.Fatalf("unexpected log response: bytes=%d calls=%d err=%v", len(output.Text), calls, err)
	}
}

func TestHistoricalGrafanaLink(t *testing.T) {
	grafana, err := newGrafanaLogs("https://grafana.example.test/team", "loki")
	if err != nil {
		t.Fatal(err)
	}
	finish := metav1.NewTime(time.Unix(1800, 0))
	start := metav1.NewTime(time.Unix(1600, 0))
	step := action{Job: &actionJob{Name: "handoff-job"}, StartedAt: &start, CompletedAt: &finish}
	link, err := url.Parse(grafana.link("db", step, time.Unix(3600, 0), "recovery"))
	if err != nil {
		t.Fatal(err)
	}
	query := link.Query()
	if link.Host != "grafana.example.test" || link.Path != "/team/explore" || query.Get("schemaVersion") != "1" {
		t.Fatalf("unexpected Grafana URL: %s", link)
	}
	var panes map[string]struct {
		Datasource string
		Queries    []struct{ Expr string }
		Range      map[string]string
	}
	if err := json.Unmarshal([]byte(query.Get("panes")), &panes); err != nil {
		t.Fatal(err)
	}
	pane := panes["kfm"]
	if pane.Datasource != "loki" || len(pane.Queries) != 1 ||
		pane.Queries[0].Expr != `{cluster="recovery", namespace="db", kfm_action_job="handoff-job"}` ||
		pane.Range["from"] != "1540000" || pane.Range["to"] != "1860000" {
		t.Fatalf("unexpected Grafana query: %+v", pane)
	}
}
