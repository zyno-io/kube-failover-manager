package vultr

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	worker "github.com/zyno-io/k8s-failover-manager/internal/workerautoscaler"
)

func TestWorkerCreateRecognizesDefinitiveAuthorizationRejections(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			api := NewWorkerClient("test-token", "edge")
			api.baseURL = server.URL + "/v2"
			_, err := api.Create(t.Context(), worker.Pool{}, worker.Machine{})
			wantRejection := status == http.StatusUnauthorized || status == http.StatusForbidden
			if err == nil || errors.Is(err, worker.ErrCreateRejected) != wantRejection {
				t.Fatalf("unexpected error for HTTP %d: %v", status, err)
			}
		})
	}
}

func TestWorkerProviderUsesVPCAndRejectsForeignInventory(t *testing.T) {
	const id = "ac95bf4d-0f6d-4017-b94f-0ef500f9085f"
	const req = "request-id"
	const name = "kfm-edge-request"
	var foreign atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "missing token", http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /v2/instances":
			var request struct {
				AttachVPC []string `json:"attach_vpc"`
				UserData  string   `json:"user_data"`
				Hostname  string   `json:"hostname"`
				ISOID     string   `json:"iso_id"`
			}
			err := json.NewDecoder(r.Body).Decode(&request)
			if err != nil || len(request.AttachVPC) != 1 || request.AttachVPC[0] != "vpc" ||
				request.UserData != "" || request.Hostname != name || request.ISOID != "iso" {
				http.Error(w, "invalid create request", http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprintf(w, `{"instance":{"id":%q}}`, id)
		case "GET /v2/instances":
			cluster := "kfm-cluster-edge"
			if foreign.Load() {
				cluster = "kfm-cluster-other"
			}
			_, _ = fmt.Fprintf(w, `{"instances":[{"id":%q,"hostname":%q,"label":%q,"plan":"vc2-4c-8gb","region":"atl",
				"firewall_group_id":"fw","status":"active","power_status":"running","server_status":"ok",
				"tags":[%q,"kfm-worker","kfm-request-request-id"]}],"meta":{"links":{"next":""}}}`, id, name, name, cluster)
		case "GET /v2/instances/" + id + "/vpcs":
			_, _ = fmt.Fprint(w, `{"vpcs":[{"id":"vpc","ip_address":"10.1.1.8"}],"meta":{"links":{"next":""}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api := NewWorkerClient("test-token", "edge")
	api.baseURL = server.URL + "/v2"
	pool := worker.Pool{Plan: "vc2-4c-8gb", Region: "atl", VPCID: "vpc", FirewallGroupID: "fw", ISOID: "iso",
		PrivateCIDR: netip.MustParsePrefix("10.1.1.0/24")}
	machine := worker.Machine{ID: req, Name: name}
	ctx := t.Context()
	created, err := api.Create(ctx, pool, machine)
	if err != nil || created != id {
		t.Fatalf("create returned %s %v", created, err)
	}
	found, err := api.Lookup(ctx, pool, machine)
	if err != nil || found == nil || found.ID != id || found.Address.String() != "10.1.1.8" {
		t.Fatalf("lookup returned %+v %v", found, err)
	}
	foreign.Store(true)
	if _, err := api.Lookup(ctx, pool, machine); err == nil {
		t.Fatal("cluster ownership mismatch should block adoption")
	}
}

func TestBootMediaStatusUsesObservedVultrStates(t *testing.T) {
	pool := worker.Pool{ISOID: "expected-iso"}
	machine := worker.Machine{InstanceID: "observed-worker"}
	cases := []struct {
		name      string
		state     string
		id        string
		attached  bool
		wantError bool
	}{
		{name: "mounted", state: "isomounted", id: pool.ISOID, attached: true},
		{name: "unmounted", state: "isounmounted"},
		{name: "empty ready", state: "ready"},
		{name: "unexpected ISO", state: "isomounted", id: "other-iso", wantError: true},
		{name: "transition", state: "ismounting", id: pool.ISOID, wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v2/instances/observed-worker/iso" {
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprintf(w, `{"iso_status":{"state":%q,"iso_id":%q}}`, tc.state, tc.id)
			}))
			defer server.Close()
			api := NewWorkerClient("test-token", "edge")
			api.baseURL = server.URL + "/v2"
			attached, err := api.BootMediaAttached(t.Context(), pool, machine)
			if attached != tc.attached || (err != nil) != tc.wantError {
				t.Fatalf("BootMediaAttached = %v, %v; expected attached=%v error=%v", attached, err, tc.attached, tc.wantError)
			}
		})
	}
}
