package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
	"github.com/zyno-io/k8s-failover-manager/internal/controller"
)

const (
	apiRoot      = "/api/v1"
	httpsScheme  = "https"
	operatorRole = "Operator"
	stateRunning = "Running"
)

type Identity struct {
	DisplayName string `json:"displayName"`
	Role        string `json:"role"`
	subject     string
}

type Config struct {
	OpenPodLogs     PodLogReader
	PeerJobKube     client.Client
	OpenPeerJobLogs PodLogReader
	GrafanaURL      string
	GrafanaLokiUID  string
	Kube            client.Client
	Authenticate    func(context.Context, string) (Identity, error)
	OIDC            *OIDCLogin
	Origin          string
	ClusterID       string
	ClusterRole     string
	Environment     string
	Profiles        map[client.ObjectKey]string
	SiteIDs         map[string]string
	Readiness       map[client.ObjectKey]map[string]EndpointCheck
}

type Server struct {
	openPodLogs     PodLogReader
	peerJobKube     client.Client
	openPeerJobLogs PodLogReader
	grafana         *grafanaLogs
	kube            client.Client
	authenticate    func(context.Context, string) (Identity, error)
	oidc            *OIDCLogin
	origin          string
	environment     string
	coordinator     controller.FailoverServiceReconciler
	profiles        map[client.ObjectKey]string
	siteIDs         map[string]string
	readiness       map[client.ObjectKey]map[string]EndpointCheck
	readinessMu     sync.RWMutex
	readinessCache  map[endpointCheckKey]endpointSample
}

func New(cfg Config) (*Server, error) {
	origin, err := url.Parse(cfg.Origin)
	if err != nil || origin.Scheme != httpsScheme || origin.Host == "" || cfg.Origin != "https://"+origin.Host {
		return nil, fmt.Errorf("console requires a canonical HTTPS origin")
	}
	if cfg.Kube == nil || (cfg.Authenticate == nil) == (cfg.OIDC == nil) || cfg.ClusterID == "" || cfg.Environment == "" || len(cfg.Profiles) == 0 ||
		(cfg.ClusterRole != "primary" && cfg.ClusterRole != "failover") {
		return nil, fmt.Errorf("console requires an authenticated coordinator and explicit profiles")
	}
	grafana, err := newGrafanaLogs(cfg.GrafanaURL, cfg.GrafanaLokiUID)
	if err != nil {
		return nil, err
	}
	return &Server{
		openPodLogs: cfg.OpenPodLogs, grafana: grafana,
		peerJobKube: cfg.PeerJobKube, openPeerJobLogs: cfg.OpenPeerJobLogs,
		kube: cfg.Kube, authenticate: cfg.Authenticate, oidc: cfg.OIDC, origin: cfg.Origin, environment: cfg.Environment,
		coordinator: controller.FailoverServiceReconciler{ClusterID: cfg.ClusterID, ClusterRole: cfg.ClusterRole},
		profiles:    cfg.Profiles, siteIDs: cfg.SiteIDs, readiness: cfg.Readiness,
		readinessCache: make(map[endpointCheckKey]endpointSample),
	}, nil
}

func (s *Server) Handler(static http.Handler) http.Handler {
	mux := http.NewServeMux()
	base := apiRoot + "/services/{namespace}/{name}"
	operations := base + "/operations"
	oneOperation := operations + "/{operationId}"
	mux.HandleFunc("GET "+apiRoot+"/session", s.secure(s.session))
	mux.HandleFunc("GET "+apiRoot+"/session/login", s.login)
	if s.oidc != nil {
		mux.HandleFunc("GET "+oidcCallbackPath, s.oidc.callback)
	}
	mux.HandleFunc("POST "+apiRoot+"/session/logout", s.secure(s.logout))
	mux.HandleFunc("GET "+apiRoot+"/services", s.secure(s.listServices))
	mux.HandleFunc("GET "+base, s.secure(s.getService))
	mux.HandleFunc("GET "+base+"/yaml", s.secure(s.getServiceYAML))
	mux.HandleFunc("GET "+operations, s.secure(s.listOperations))
	mux.HandleFunc("GET "+oneOperation, s.secure(s.getOperation))
	mux.HandleFunc("GET "+oneOperation+"/actions/{actionId}/logs", s.secure(s.readActionLogs))
	mux.HandleFunc("POST "+operations, s.secure(s.submitOperation))
	mux.HandleFunc("POST "+oneOperation+"/recovery-approval", s.secure(s.approveRecovery))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusNotFound, "not-found", "API route not found")
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	content := func(w http.ResponseWriter, r *http.Request, _ Identity) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		static.ServeHTTP(w, r)
	}
	if s.oidc != nil {
		// The SPA renders the sign-in screen; all API reads remain authenticated.
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { content(w, r, Identity{}) })
	} else {
		mux.HandleFunc("/", s.secure(content))
	}
	return mux
}

type endpoint func(http.ResponseWriter, *http.Request, Identity)

func (s *Server) secure(next endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		var identity Identity
		var err error
		if s.oidc != nil {
			identity, err = s.oidc.authenticate(r)
		} else {
			identity, err = s.authenticate(r.Context(), r.Header.Get("Cf-Access-Jwt-Assertion"))
		}
		if err != nil {
			problem(w, http.StatusUnauthorized, "session-expired", "Console sign-in required")
			return
		}
		logout := s.oidc != nil && r.URL.Path == apiRoot+"/session/logout"
		if r.Method == http.MethodPost && (r.Header.Get("Origin") != s.origin || (!logout && identity.Role != operatorRole)) {
			problem(w, http.StatusForbidden, "forbidden", "Operator access and the console origin are required")
			return
		}
		next(w, r, identity)
	}
}

func write(w http.ResponseWriter, status int, value any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Debug("write console response", "error", err)
	}
}

func problem(w http.ResponseWriter, status int, code, title string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/problem+json")
	write(w, status, map[string]any{"status": status, "code": code, "title": title})
}

func unavailable(w http.ResponseWriter, err error) {
	// Provider errors can include protected action inputs or connection details.
	slog.Warn("KFM console could not read or write the coordinator", "reason", apierrors.ReasonForError(err))
	problem(w, http.StatusServiceUnavailable, "coordinator-unavailable", "Coordinator is unavailable")
}

func (s *Server) session(w http.ResponseWriter, _ *http.Request, identity Identity) {
	write(w, http.StatusOK, map[string]any{
		"user": identity, "environment": s.environment, "coordinatorClusterId": s.coordinator.ClusterID,
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("returnTo")
	if path == "" {
		path = "/"
	}
	next, err := url.Parse(path)
	if err != nil || len(path) > 2048 || next.IsAbs() || next.Host != "" ||
		!strings.HasPrefix(next.Path, "/") || strings.HasPrefix(next.Path, "//") || strings.ContainsAny(path+next.Path, "\\\r\n\t") {
		problem(w, http.StatusBadRequest, "invalid-request", "Invalid console return path")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.oidc != nil {
		s.oidc.login(w, r, path)
		return
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ Identity) {
	if s.oidc != nil {
		s.oidc.logout(w, r)
		return
	}
	w.Header().Set("Location", "/cdn-cgi/access/logout")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) load(ctx context.Context, key client.ObjectKey) (*failover.FailoverService, error) {
	if _, ok := s.profiles[key]; !ok {
		return nil, errUnknownProfile
	}
	fs := &failover.FailoverService{}
	if err := s.kube.Get(ctx, key, fs); err != nil {
		return nil, err
	}
	if fs.Spec.CoordinatorClusterID != s.coordinator.ClusterID || fs.Spec.ServiceName != key.Name {
		return nil, errUnknownProfile
	}
	return fs, nil
}

var errUnknownProfile = errors.New("profile is outside this coordinator's inventory")

func (s *Server) profile(w http.ResponseWriter, r *http.Request) *failover.FailoverService {
	fs, err := s.load(r.Context(), client.ObjectKey{Namespace: r.PathValue("namespace"), Name: r.PathValue("name")})
	if errors.Is(err, errUnknownProfile) || apierrors.IsNotFound(err) {
		problem(w, http.StatusNotFound, "not-found", "Service not found")
	} else if err != nil {
		unavailable(w, err)
	}
	return fs
}

func (s *Server) listServices(w http.ResponseWriter, r *http.Request, _ Identity) {
	result := make([]service, 0, len(s.profiles))
	now := time.Now().UTC()
	for key := range s.profiles {
		fs, err := s.load(r.Context(), key)
		if errors.Is(err, errUnknownProfile) || apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			unavailable(w, err)
			return
		}
		result = append(result, s.serviceView(fs, now))
	}
	slices.SortFunc(result, func(a, b service) int {
		return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})
	write(w, http.StatusOK, map[string]any{"services": result, "observedAt": now})
}

func (s *Server) getService(w http.ResponseWriter, r *http.Request, _ Identity) {
	if fs := s.profile(w, r); fs != nil {
		w.Header().Set("ETag", revision(fs))
		write(w, http.StatusOK, s.serviceView(fs, time.Now().UTC()))
	}
}

func (s *Server) listOperations(w http.ResponseWriter, r *http.Request, _ Identity) {
	fs := s.profile(w, r)
	if fs == nil {
		return
	}
	limit := 25
	if value := r.URL.Query().Get("limit"); value != "" {
		number, err := strconv.Atoi(value)
		if err != nil || number < 1 || number > 100 {
			problem(w, http.StatusBadRequest, "invalid-request", "Invalid operation page size")
			return
		}
		limit = number
	}
	operations, err := s.history(r.Context(), fs)
	if err != nil {
		unavailable(w, err)
		return
	}
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		index := slices.IndexFunc(operations, func(op operation) bool { return op.ID == cursor })
		if index < 0 {
			problem(w, http.StatusBadRequest, "invalid-request", "Invalid operation cursor")
			return
		}
		operations = operations[index+1:]
	}
	result := map[string]any{"operations": operations[:min(limit, len(operations))]}
	if len(operations) > limit {
		result["nextCursor"] = operations[limit-1].ID
	}
	write(w, http.StatusOK, result)
}

func (s *Server) findOperation(ctx context.Context, fs *failover.FailoverService, id string) (*operation, error) {
	if current := liveOperation(fs, time.Now().UTC()); current != nil && current.ID == id {
		return current, nil
	}
	history, err := s.history(ctx, fs)
	if err != nil {
		return nil, err
	}
	for _, op := range history {
		if op.ID == id {
			return &op, nil
		}
	}
	return nil, nil
}

func (s *Server) getOperation(w http.ResponseWriter, r *http.Request, _ Identity) {
	fs := s.profile(w, r)
	if fs == nil {
		return
	}
	op, err := s.findOperation(r.Context(), fs, r.PathValue("operationId"))
	if err != nil {
		unavailable(w, err)
	} else if op == nil {
		problem(w, http.StatusNotFound, "not-found", "Operation not found")
	} else {
		s.enrichActions(r.Context(), fs, op)
		write(w, http.StatusOK, op)
	}
}

func readRequest(w http.ResponseWriter, r *http.Request, into any) bool {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		problem(w, http.StatusBadRequest, "invalid-request", "Expected a JSON request")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(into) != nil || decoder.Decode(new(any)) != io.EOF {
		problem(w, http.StatusBadRequest, "invalid-request", "Invalid request body")
		return false
	}
	return true
}

func checkRevision(w http.ResponseWriter, r *http.Request, fs *failover.FailoverService) bool {
	value := r.Header.Get("If-Match")
	if value == "" {
		problem(w, http.StatusPreconditionRequired, "confirmation-required", "Review the current revision first")
		return false
	}
	if value != revision(fs) {
		problem(w, http.StatusPreconditionFailed, "stale-revision", "The reviewed revision has changed")
		return false
	}
	return true
}

func (s *Server) patch(w http.ResponseWriter, r *http.Request, fs *failover.FailoverService, field string, value any) bool {
	patch, err := json.Marshal([]map[string]any{
		{"op": "test", "path": "/metadata/resourceVersion", "value": fs.ResourceVersion},
		{"op": "add", "path": "/spec/" + field, "value": value},
	})
	if err == nil {
		err = s.kube.Patch(r.Context(), fs, client.RawPatch(types.JSONPatchType, patch))
	}
	if apierrors.IsConflict(err) || apierrors.IsInvalid(err) {
		problem(w, http.StatusPreconditionFailed, "stale-revision", "The reviewed revision could not be written")
	} else if err != nil {
		unavailable(w, err)
	}
	return err == nil
}

func (s *Server) submitOperation(w http.ResponseWriter, r *http.Request, identity Identity) {
	var request struct {
		ID     string `json:"requestId"`
		Mode   string `json:"mode"`
		Target string `json:"target"`
	}
	if !readRequest(w, r, &request) {
		return
	}
	parsed, err := uuid.Parse(request.ID)
	if err != nil || parsed == uuid.Nil || parsed.String() != request.ID || !slices.Contains(sites, request.Target) ||
		(request.Mode != failover.OperationModePlanned && request.Mode != failover.OperationModeEmergency) {
		problem(w, http.StatusBadRequest, "invalid-request", "Invalid request ID, target, or mode")
		return
	}
	fs := s.profile(w, r)
	if fs == nil {
		return
	}
	prior, err := s.findOperation(r.Context(), fs, request.ID)
	if err != nil {
		unavailable(w, err)
		return
	}
	if prior != nil {
		if prior.Mode != request.Mode || prior.Target != request.Target {
			problem(w, http.StatusConflict, "request-id-conflict", "This request ID already belongs to another target or mode")
			return
		}
		write(w, http.StatusOK, prior)
		return
	}
	if !checkRevision(w, r, fs) {
		return
	}
	if capability := s.capability(fs, request.Mode, request.Target); !capability.Allowed {
		if capability.Reason == "Busy" {
			problem(w, http.StatusConflict, "busy", "The service already has a pending change")
		} else {
			problem(w, http.StatusConflict, "target-unavailable", "This target and mode are unavailable")
		}
		return
	}
	now := time.Now().UTC()
	req := failover.OperationRequest{
		Mode: request.Mode, Target: request.Target, Token: fs.Status.OperationToken,
		RequestID: request.ID, RequestedAt: now.Format(time.RFC3339Nano),
	}
	if !s.patch(w, r, fs, "operation", req) {
		return
	}
	if fs.Spec.Operation == nil || fs.Spec.Operation.RequestID != request.ID {
		unavailable(w, errors.New("coordinator did not persist the console request ID"))
		return
	}
	slog.Info("KFM console operation submitted", "actor", identity.DisplayName, "subject", identity.subject,
		"profile", client.ObjectKeyFromObject(fs).String(), "operation", request.ID, "mode", request.Mode, "target", request.Target)
	w.Header().Set("Location", r.URL.Path+"/"+request.ID)
	write(w, http.StatusAccepted, liveOperation(fs, now))
}

func awaitingRecoveryApproval(fs *failover.FailoverService, op *operation) *failover.OperationRequest {
	transition := fs.Status.Transition
	if transition == nil || transition.Operation == nil || fs.Spec.Operation == nil ||
		*fs.Spec.Operation != *transition.Operation || operationID(transition.Operation) != op.ID ||
		transition.Phase != failover.PhaseExecutingPreActions || op.State != stateRunning ||
		!fs.DeletionTimestamp.IsZero() || !meta.IsStatusConditionTrue(fs.Status.Conditions, failover.ConditionRecoveryApprovalRequired) {
		return nil
	}
	return transition.Operation
}

func (s *Server) approveRecovery(w http.ResponseWriter, r *http.Request, identity Identity) {
	var request struct {
		PointID string `json:"recoveryPointId"`
	}
	if !readRequest(w, r, &request) {
		return
	}
	if request.PointID == "" || len(request.PointID) > 253 || strings.TrimSpace(request.PointID) != request.PointID {
		problem(w, http.StatusBadRequest, "invalid-request", "A recovery point ID is required")
		return
	}
	fs := s.profile(w, r)
	if fs == nil {
		return
	}
	id := r.PathValue("operationId")
	op, err := s.findOperation(r.Context(), fs, id)
	if err != nil {
		unavailable(w, err)
		return
	}
	if op == nil || op.Mode != failover.OperationModeEmergency {
		problem(w, http.StatusNotFound, "not-found", "Emergency operation not found")
		return
	}
	point := op.EmergencyRecovery
	if point != nil && point.ID == request.PointID && point.ApprovedAt != nil {
		write(w, http.StatusOK, op)
		return
	}
	pending := awaitingRecoveryApproval(fs, op)
	if pending == nil {
		problem(w, http.StatusConflict, "not-awaiting-approval", "The operation is not awaiting recovery approval")
		return
	}
	if point == nil || strings.TrimSpace(point.Position) == "" || strings.TrimSpace(point.PossibleDataLoss) == "" ||
		len(point.Position) > 512 || len(point.PossibleDataLoss) > 1024 {
		problem(w, http.StatusConflict, "recovery-point-invalid", "The recorded recovery point is invalid")
		return
	}
	if point.ID != request.PointID {
		problem(w, http.StatusConflict, "recovery-point-mismatch", "The recorded recovery point has changed")
		return
	}
	approval := failover.EmergencyApproval{OperationToken: pending.Token, RecoveryPointID: point.ID}
	if fs.Spec.EmergencyApproval != nil && *fs.Spec.EmergencyApproval == approval {
		write(w, http.StatusOK, op)
		return
	}
	if checkRevision(w, r, fs) && s.patch(w, r, fs, "emergencyApproval", approval) {
		slog.Info("KFM console recovery approved", "actor", identity.DisplayName, "subject", identity.subject,
			"profile", client.ObjectKeyFromObject(fs).String(), "operation", id, "recoveryPoint", point.ID)
		write(w, http.StatusAccepted, liveOperation(fs, time.Now().UTC()))
	}
}
