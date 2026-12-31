/*
Copyright 2026 Aviz Networks.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package onesclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	ones_gfx "github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones_gfx"
)

// newTestClient returns a Client for a test server with a self-signed
// certificate.
func newTestClient(t *testing.T, url string) *Client {
	t.Helper()
	c, err := New(Config{Host: url, Username: "u", Password: "p", Insecure: true, CallTimeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// fakeOperationsServer answers login and an async VPC peering create with
// operation op-1, which reports RUNNING twice and then finalStatus with HTTP
// status finalCode.
func fakeOperationsServer(t *testing.T, polls *atomic.Int32, finalStatus string, finalCode int) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/user/login":
			_, _ = w.Write([]byte(`{"data":{"message":"ok","token":"token-1","isPwdResetNeeded":false}}`))
		case r.URL.Path == "/api/fm/fabrics/fab1/vpcpeering" && r.Method == http.MethodPost:
			if !strings.Contains(r.Header.Get("Prefer"), "respond-async") {
				t.Errorf("create sent Prefer %q, want respond-async", r.Header.Get("Prefer"))
			}
			if r.Header.Get("Idempotency-Key") != "key-1" {
				t.Errorf("create sent Idempotency-Key %q, want key-1", r.Header.Get("Idempotency-Key"))
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"status":"success","message":"Accepted","data":{"operationId":"op-1","status":"PENDING"}}`))
		case r.URL.Path == "/api/fm/operations/op-1":
			status, code := "RUNNING", http.StatusOK
			if polls.Add(1) > 2 {
				status, code = finalStatus, finalCode
			}
			_, _ = fmt.Fprintf(w, `{"id":"op-1","status":%q,"errorMessage":"peering failed","httpStatusCode":%d}`, status, code)
		default:
			http.NotFound(w, r)
		}
	}))
}

// TestCreateVpcPeeringWaitsForOperation checks that a peering is created as an
// async operation, polled until it finishes, and that a failed operation keeps
// the error type its HTTP status implies.
func TestCreateVpcPeeringWaitsForOperation(t *testing.T) {
	defer func(d time.Duration) { operationPollInterval = d }(operationPollInterval)
	operationPollInterval = time.Millisecond

	cases := []struct {
		name        string
		finalStatus string
		finalCode   int
		check       func(error) bool
	}{
		{"success", "SUCCESS", http.StatusOK, func(err error) bool { return err == nil }},
		{"already exists", "FAILED", http.StatusConflict, IsConflict},
		{"bad request", "FAILED", http.StatusBadRequest, IsPermanent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var polls atomic.Int32
			srv := fakeOperationsServer(t, &polls, tc.finalStatus, tc.finalCode)
			defer srv.Close()
			c := newTestClient(t, srv.URL)
			err := c.CreateVpcPeering(context.Background(), "fab1", "p1", "vpc-a", "vpc-b", "key-1")
			if !tc.check(err) {
				t.Fatalf("CreateVpcPeering error = %v", err)
			}
			if got := polls.Load(); got != 3 {
				t.Errorf("operation polled %d times, want 3", got)
			}
		})
	}
}

// TestRouteMissing checks that the web server's own 404 (an FM without the
// route) is told apart from FM's "not found" answer.
func TestRouteMissing(t *testing.T) {
	webServer404 := &ones.NotFoundError{APIError: ones.APIError{StatusCode: http.StatusNotFound,
		ResponseBody: map[string]any{"timestamp": "2026-11-22T00:53:21Z", "status": 404.0, "path": "/fabrics/f/vpcpeering/p"}}}
	fm404 := &ones.NotFoundError{APIError: ones.APIError{StatusCode: http.StatusNotFound,
		ResponseBody: map[string]any{"status": "error", "error": map[string]any{"code": "VPC_PEERING_NOT_FOUND"}}}}
	bare404 := &ones.NotFoundError{APIError: ones.APIError{StatusCode: http.StatusNotFound}}

	if !routeMissing(webServer404) {
		t.Error("web server 404 not recognised as a missing route")
	}
	if routeMissing(fm404) || routeMissing(bare404) {
		t.Error("FM's own 404 taken for a missing route")
	}
}

// TestLogsInAgainAfterExpiredSession checks that a 403 for an expired session
// leads to a new login and a successful retry, as ONES does not answer 401.
func TestLogsInAgainAfterExpiredSession(t *testing.T) {
	var logins, tenantCalls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/user/login":
			n := logins.Add(1)
			_, _ = fmt.Fprintf(w, `{"data":{"message":"ok","token":"token-%d","isPwdResetNeeded":false}}`, n)
		case "/api/fm/fabrics/fab1/tenants/blue":
			tenantCalls.Add(1)
			if r.Header.Get("authorization") == "token-1" { // first session has expired
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"session expired"}`))
				return
			}
			_, _ = w.Write([]byte(`{"tenant":{"id":7,"name":"blue","fabricName":"fab1","config_status":"1"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	tenant, err := c.GetTenant(context.Background(), "fab1", "blue")
	if err != nil {
		t.Fatalf("GetTenant: %v", err)
	}
	if tenant == nil || tenant.Name != "blue" {
		t.Fatalf("GetTenant = %+v, want tenant blue", tenant)
	}
	if got := logins.Load(); got != 2 {
		t.Errorf("logins = %d, want 2 (initial + after 403)", got)
	}
	if got := tenantCalls.Load(); got != 2 {
		t.Errorf("tenant calls = %d, want 2 (403, then retry)", got)
	}
}

// TestLogsInAgainWhenARefreshedTokenIsRejected checks the retry when the SDK
// refreshes the token inside the call and ONES then rejects the new token: the
// operator must log in again rather than retry with the rejected token.
func TestLogsInAgainWhenARefreshedTokenIsRejected(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case loginPath:
			_, _ = fmt.Fprintf(w, `{"data":{"message":"ok","token":"login-%d","isPwdResetNeeded":false}}`, logins.Add(1))
		case refreshPath:
			_, _ = w.Write([]byte(`{"data":{"message":"ok","token":"refreshed"}}`))
		case "/api/fm/fabrics/fab1/tenants/blue":
			if r.Header.Get("authorization") == "refreshed" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"session expired"}`))
				return
			}
			_, _ = w.Write([]byte(`{"tenant":{"id":7,"name":"blue","fabricName":"fab1","config_status":"1"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	c.session.set("old")
	c.session.mu.Lock()
	c.session.renewAt = time.Now().Add(-time.Minute) // due for a proactive refresh
	c.session.mu.Unlock()

	if _, err := c.GetTenant(context.Background(), "fab1", "blue"); err != nil {
		t.Fatalf("GetTenant: %v", err)
	}
	if got := logins.Load(); got != 1 {
		t.Errorf("logins = %d, want 1 (after the refreshed token was rejected)", got)
	}
}

// TestGetTenantGPUs checks that only the tenant's own GPUs are returned from
// the whole fabric's, and that failed or unfinished ones are not configured.
func TestGetTenantGPUs(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case loginPath:
			_, _ = w.Write([]byte(`{"data":{"message":"ok","token":"token-1","isPwdResetNeeded":false}}`))
		case "/api/fm/fabrics/fab1/gpuTenantMappings":
			// Like the ONES 4.5 gateway, which finds nothing for a tenant.
			if r.URL.RawQuery != "" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[
				{"serverName":"h1","logicalGpuName":"G0","tenantName":"blue","configStatus":"1"},
				{"serverName":"h1","logicalGpuName":"G1","tenantName":"green","configStatus":"1"},
				{"serverName":"h1","logicalGpuName":"G2","tenantName":null},
				{"serverName":"h1","logicalGpuName":"G3","tenantName":"blue","configStatus":"0"},
				{"serverName":"h1","logicalGpuName":"G4","tenantName":"blue","configStatus":"3"},
				{"serverName":"h2","logicalGpuName":"G7","tenantName":"blue","configStatus":"1"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	got, err := newTestClient(t, srv.URL).GetTenantGPUs(context.Background(), "fab1", "blue")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]map[string]bool{"h1": {"G0": true, "G3": false, "G4": false}, "h2": {"G7": true}}; !reflect.DeepEqual(got, want) {
		t.Errorf("GetTenantGPUs = %v, want %v", got, want)
	}
}

// TestIsNotAllocated checks that only ONES's "not currently allocated" 409
// counts as a GPU already unmapped, not another conflict such as a busy fabric.
func TestIsNotAllocated(t *testing.T) {
	conflict := func(msg string) error {
		return &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: msg}}
	}
	if !IsNotAllocated(conflict("One or more GPUs are not currently allocated to this tenant.")) {
		t.Error("not-allocated 409 not recognised")
	}
	if IsNotAllocated(conflict("fabric is busy")) {
		t.Error("another 409 taken for not allocated")
	}
}
