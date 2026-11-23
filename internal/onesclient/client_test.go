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
	"sync/atomic"
	"testing"
	"time"
)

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

	c := New(Config{Host: srv.URL, Username: "u", Password: "p", Insecure: true, CallTimeout: 10 * time.Second})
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
