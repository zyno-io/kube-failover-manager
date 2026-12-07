package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
	jobaction "github.com/zyno-io/k8s-failover-manager/internal/action"
)

const (
	maxActionPods = 20
	logTailLines  = 200
	logTailBytes  = 64 * 1024
)

type PodLogReader func(context.Context, string, string, *corev1.PodLogOptions) (io.ReadCloser, error)

type actionJob struct {
	Name           string      `json:"name"`
	Cluster        string      `json:"-"`
	Pods           []actionPod `json:"pods,omitempty"`
	GrafanaLogsURL string      `json:"grafanaLogsUrl,omitempty"`
}

type actionPod struct {
	Name       string            `json:"name"`
	Phase      corev1.PodPhase   `json:"phase"`
	Reason     string            `json:"reason,omitempty"`
	Containers []actionContainer `json:"containers"`
}

type actionContainer struct {
	Name         string `json:"name"`
	Image        string `json:"image"`
	State        string `json:"state"`
	Reason       string `json:"reason,omitempty"`
	Ready        bool   `json:"ready"`
	RestartCount int32  `json:"restartCount"`
}

var errActionObjectNotFound = errors.New("action object not found")

func (s *Server) peerJob(step action) bool {
	return step.Job.Cluster != "" && !strings.EqualFold(s.coordinator.ClusterRole, step.Job.Cluster)
}

func (s *Server) actionKube(step action) (client.Client, PodLogReader, error) {
	if !s.peerJob(step) {
		return s.kube, s.openPodLogs, nil
	}
	if s.peerJobKube == nil {
		return nil, nil, fmt.Errorf("peer Job observation is not configured")
	}
	return s.peerJobKube, s.openPeerJobLogs, nil
}

func (s *Server) actionJob(ctx context.Context, kube client.Client, fs *failover.FailoverService, step action) (*batchv1.Job, error) {
	job := &batchv1.Job{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: fs.Namespace, Name: step.Job.Name}, job)
	if err != nil {
		return nil, err
	}
	owner := metav1.NewControllerRef(fs, failover.GroupVersion.WithKind("FailoverService"))
	if !jobaction.JobBelongsTo(job, owner, s.peerJob(step)) {
		return nil, errActionObjectNotFound
	}
	return job, nil
}

func (s *Server) enrichActions(ctx context.Context, fs *failover.FailoverService, op *operation) {
	current := liveOperation(fs, time.Now().UTC())
	for i := range op.Actions {
		step := &op.Actions[i]
		if step.Job == nil {
			continue
		}
		clusterID := s.coordinator.ClusterID
		if s.peerJob(*step) {
			clusterID = s.siteIDs[step.Job.Cluster]
		}
		step.Job.GrafanaLogsURL = s.grafana.link(fs.Namespace, *step, time.Now(), clusterID)
		if current == nil || current.ID != op.ID {
			continue
		}
		kube, _, err := s.actionKube(*step)
		if err != nil {
			continue
		}
		job, err := s.actionJob(ctx, kube, fs, *step)
		if err != nil {
			continue
		}
		pods := &corev1.PodList{}
		err = kube.List(ctx, pods, client.InNamespace(job.Namespace), client.MatchingLabels{
			batchv1.ControllerUidLabel: string(job.UID),
		}, client.Limit(maxActionPods))
		if err != nil {
			continue
		}
		for i := range pods.Items {
			pod := &pods.Items[i]
			if metav1.IsControlledBy(pod, job) {
				step.Job.Pods = append(step.Job.Pods, podView(pod))
			}
		}
	}
}

func podView(pod *corev1.Pod) actionPod {
	view := actionPod{Name: pod.Name, Phase: pod.Status.Phase, Reason: pod.Status.Reason}
	if view.Reason == "" {
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
				view.Reason = condition.Reason
				break
			}
		}
	}
	view.Containers = make([]actionContainer, 0, len(pod.Spec.InitContainers)+len(pod.Spec.Containers))
	for _, spec := range pod.Spec.InitContainers {
		view.Containers = append(view.Containers, containerView(spec, pod.Status.InitContainerStatuses))
	}
	for _, spec := range pod.Spec.Containers {
		view.Containers = append(view.Containers, containerView(spec, pod.Status.ContainerStatuses))
	}
	return view
}

func containerView(spec corev1.Container, statuses []corev1.ContainerStatus) actionContainer {
	view := actionContainer{Name: spec.Name, Image: spec.Image, State: "Unknown"}
	index := slices.IndexFunc(statuses, func(status corev1.ContainerStatus) bool { return status.Name == spec.Name })
	if index < 0 {
		return view
	}
	status := statuses[index]
	view.Ready, view.RestartCount = status.Ready, status.RestartCount
	switch {
	case status.State.Waiting != nil:
		view.State, view.Reason = "Waiting", status.State.Waiting.Reason
	case status.State.Running != nil:
		view.State = stateRunning
	case status.State.Terminated != nil:
		view.State, view.Reason = "Terminated", status.State.Terminated.Reason
	}
	return view
}

func (s *Server) readActionLogs(w http.ResponseWriter, r *http.Request, identity Identity) {
	if identity.Role != operatorRole {
		problem(w, http.StatusForbidden, "forbidden", "Operator access is required for container logs")
		return
	}
	fs := s.profile(w, r)
	if fs == nil {
		return
	}
	op := liveOperation(fs, time.Now().UTC())
	if op == nil || op.ID != r.PathValue("operationId") {
		problem(w, http.StatusNotFound, "not-found", "Active operation not found")
		return
	}
	index := slices.IndexFunc(op.Actions, func(step action) bool { return step.ID == r.PathValue("actionId") })
	if index < 0 || op.Actions[index].Job == nil {
		problem(w, http.StatusNotFound, "not-found", "Action Job not found")
		return
	}
	step := op.Actions[index]
	kube, openLogs, err := s.actionKube(step)
	if err != nil {
		unavailable(w, err)
		return
	}
	job, err := s.actionJob(r.Context(), kube, fs, step)
	if err != nil {
		actionObjectError(w, err)
		return
	}
	pod := &corev1.Pod{}
	key := client.ObjectKey{Namespace: job.Namespace, Name: r.URL.Query().Get("pod")}
	if key.Name == "" {
		problem(w, http.StatusNotFound, "not-found", "Action pod not found")
		return
	}
	if err := kube.Get(r.Context(), key, pod); err != nil {
		actionObjectError(w, err)
		return
	}
	container := r.URL.Query().Get("container")
	if !metav1.IsControlledBy(pod, job) || !slices.ContainsFunc(podView(pod).Containers, func(candidate actionContainer) bool {
		return candidate.Name == container
	}) {
		problem(w, http.StatusNotFound, "not-found", "Action container not found")
		return
	}
	if openLogs == nil {
		unavailable(w, fmt.Errorf("pod logs are unavailable"))
		return
	}
	stream, err := openLogs(r.Context(), pod.Namespace, pod.Name, &corev1.PodLogOptions{
		Container: container, TailLines: new(int64(logTailLines)), LimitBytes: new(int64(logTailBytes)), Timestamps: true,
	})
	if apierrors.IsBadRequest(err) {
		problem(w, http.StatusConflict, "logs-unavailable", "Container logs are not available yet")
		return
	}
	if err != nil {
		actionObjectError(w, err)
		return
	}
	defer func() { _ = stream.Close() }()
	raw, err := io.ReadAll(io.LimitReader(stream, logTailBytes))
	if err != nil {
		unavailable(w, err)
		return
	}
	latest := &corev1.Pod{}
	if err := kube.Get(r.Context(), key, latest); err != nil {
		actionObjectError(w, err)
		return
	}
	if latest.UID != pod.UID || !metav1.IsControlledBy(latest, job) {
		problem(w, http.StatusNotFound, "not-found", "Action pod changed")
		return
	}
	write(w, http.StatusOK, map[string]string{"text": string(raw)})
}

func actionObjectError(w http.ResponseWriter, err error) {
	if apierrors.IsNotFound(err) || errors.Is(err, errActionObjectNotFound) {
		problem(w, http.StatusNotFound, "not-found", "Action pod no longer exists")
	} else {
		unavailable(w, err)
	}
}
