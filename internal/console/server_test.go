package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	failover "github.com/zyno-io/k8s-failover-manager/api/v1alpha1"
)

const (
	testOrigin = "https://kfm.example.test"
	testToken  = "820ec402-375c-45ab-a723-7f0b10205d73"
	testID     = "dedd7f4f-6dec-4a43-8c39-2498f91ef91d"
	testPoint  = "796d21ef-1d7b-4469-beb7-81ac0348d770"
	testPath   = "/api/v1/services/db/postgres/operations"
)

func testProfile() *failover.FailoverService {
	active := false
	job := failover.JobAction{Cluster: failover.OperationTargetFailover, Image: "registry.example.test/action"}
	return &failover.FailoverService{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "postgres", ResourceVersion: "12"},
		Spec: failover.FailoverServiceSpec{
			ServiceName: "postgres", CoordinatorClusterID: "recovery",
			Emergency: &failover.EmergencyWorkflow{
				Targets: []string{failover.OperationTargetFailover}, FenceSource: job,
				RecordRecoveryPoint: job, VerifySourceFence: job, PromoteTarget: job, VerifyTarget: job,
			},
		},
		Status: failover.FailoverServiceStatus{LastKnownFailoverActive: &active, OperationToken: testToken},
	}
}

func testServer(t *testing.T, fs *failover.FailoverService) (http.Handler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := failover.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fs).Build()
	server, err := New(Config{
		Kube: kube, ClusterID: "recovery", ClusterRole: "failover", Environment: "Staging",
		Origin: testOrigin, Profiles: map[client.ObjectKey]string{client.ObjectKeyFromObject(fs): "PostgreSQL"},
		Authenticate: func(_ context.Context, assertion string) (Identity, error) {
			if assertion != "valid" {
				return Identity{}, errors.New("invalid test assertion")
			}
			return Identity{DisplayName: "test@example.test", Role: "Operator"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return server.Handler(http.NotFoundHandler()), kube
}

func request(t *testing.T, handler http.Handler, verb, path, body, origin, match, token string, status int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(verb, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("If-Match", match)
	req.Header.Set("Cf-Access-Jwt-Assertion", token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != status {
		t.Fatalf("%s %s: got %d, expected %d (%s)", verb, path, response.Code, status, response.Body.String())
	}
	return response
}

func TestEmergencySubmission(t *testing.T) {
	fs := testProfile()
	handler, kube := testServer(t, fs)
	body := `{"requestId":"` + testID + `","mode":"Emergency","target":"Failover"}`
	request(t, handler, http.MethodPost, testPath, body, testOrigin, `"12"`, "", http.StatusUnauthorized)
	request(t, handler, http.MethodPost, testPath, body, "https://other.example.test", `"12"`, "valid", http.StatusForbidden)
	request(t, handler, http.MethodPost, testPath, body, testOrigin, `"11"`, "valid", http.StatusPreconditionFailed)
	response := request(t, handler, http.MethodPost, testPath, body, testOrigin, `"12"`, "valid", http.StatusAccepted)
	var queued operation
	if err := json.Unmarshal(response.Body.Bytes(), &queued); err != nil || queued.ID != testID || queued.State != "Queued" {
		t.Fatalf("wrong operation receipt: %s", response.Body.String())
	}
	if strings.Contains(response.Body.String(), testToken) {
		t.Fatal("receipt leaked the controller token")
	}
	request(t, handler, http.MethodGet, testPath+"/"+testID, "", "", "", "valid", http.StatusOK)
	request(t, handler, http.MethodPost, testPath, body, testOrigin, `"12"`, "valid", http.StatusOK)
	request(t, handler, http.MethodPost, testPath, strings.Replace(body, "Emergency", "Planned", 1),
		testOrigin, `"12"`, "valid", http.StatusConflict)
	if err := kube.Get(context.Background(), client.ObjectKeyFromObject(fs), fs); err != nil {
		t.Fatal(err)
	}
	if fs.Spec.Operation.RequestID != testID || fs.Spec.Operation.Token != testToken || fs.Spec.Operation.Mode != failover.OperationModeEmergency {
		t.Fatalf("wrong operation patch: %+v", fs.Spec.Operation)
	}
}

func TestServiceYAMLShowsConfigurationWithoutOperationState(t *testing.T) {
	fs := testProfile()
	fs.Spec.Operation = &failover.OperationRequest{Token: testToken}
	fs.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "private-previous-spec"}
	handler, _ := testServer(t, fs)
	path := "/api/v1/services/db/postgres/yaml"
	request(t, handler, http.MethodGet, path, "", "", "", "", http.StatusUnauthorized)
	response := request(t, handler, http.MethodGet, path, "", "", "", "valid", http.StatusOK)
	body := response.Body.String()
	for _, expected := range []string{"kfm.zyno.io/v1alpha1", "kind: FailoverService", "recordRecoveryPoint"} {
		if !strings.Contains(body, expected) {
			t.Errorf("profile YAML is missing %q", expected)
		}
	}
	for _, private := range []string{testToken, "private-previous-spec", "status:"} {
		if strings.Contains(body, private) {
			t.Errorf("profile YAML contains private state")
		}
	}
	request(t, handler, http.MethodGet, "/api/v1/services/db/other/yaml", "", "", "", "valid", http.StatusNotFound)
}

func TestExactRecoveryApproval(t *testing.T) {
	fs := testProfile()
	req := &failover.OperationRequest{
		Target: failover.OperationTargetFailover, Mode: failover.OperationModeEmergency, RequestID: testID, Token: testToken,
	}
	fs.Spec.Operation = req
	fs.Status.OperationToken = ""
	fs.Status.Transition = &failover.TransitionStatus{
		Phase: failover.PhaseExecutingPreActions, Operation: req.DeepCopy(),
		EmergencyRecovery: &failover.EmergencyRecoveryPoint{
			ID: testPoint, Position: "0/5D3A9F8", PossibleDataLoss: "Writes after this WAL position may be lost.",
		},
	}
	fs.Status.Conditions = []metav1.Condition{{Type: failover.ConditionRecoveryApprovalRequired, Status: metav1.ConditionTrue}}
	handler, kube := testServer(t, fs)
	path := testPath + "/" + testID + "/recovery-approval"
	body := `{"recoveryPointId":"` + testPoint + `"}`
	request(t, handler, http.MethodPost, path, body, testOrigin, "", "valid", http.StatusPreconditionRequired)
	request(t, handler, http.MethodPost, path, `{"recoveryPointId":"wrong"}`, testOrigin, `"12"`, "valid", http.StatusConflict)
	request(t, handler, http.MethodPost, path, body, testOrigin, `"11"`, "valid", http.StatusPreconditionFailed)
	response := request(t, handler, http.MethodPost, path, body, testOrigin, `"12"`, "valid", http.StatusAccepted)
	if strings.Contains(response.Body.String(), testToken) {
		t.Fatal("approval receipt leaked the controller token")
	}
	request(t, handler, http.MethodPost, path, body, testOrigin, `"12"`, "valid", http.StatusOK)
	if err := kube.Get(context.Background(), client.ObjectKeyFromObject(fs), fs); err != nil {
		t.Fatal(err)
	}
	expected := failover.EmergencyApproval{OperationToken: testToken, RecoveryPointID: testPoint}
	if fs.Spec.EmergencyApproval == nil || *fs.Spec.EmergencyApproval != expected || fs.Status.Transition.EmergencyRecovery.ApprovedAt != nil {
		t.Fatal("API must record the exact approval and leave enforcement to the controller")
	}
}
