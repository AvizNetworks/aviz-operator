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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newIPAMTestClient returns a Client for a fake FM that answers the IPAM reads.
// Its bodies are FM's answers on a fabric with IPAM off ("off"), FM's
// documented shape with DHCP on ("on"), and an FM without the routes ("old").
func newIPAMTestClient(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != loginPath && r.Method != http.MethodGet {
			t.Errorf("IPAM read sent %s %s, want GET", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case loginPath:
			_, _ = w.Write([]byte(`{"data":{"message":"ok","token":"token-1","isPwdResetNeeded":false}}`))
		case "/fabrics/off/ipam/config":
			_, _ = w.Write([]byte(`{"status":"success","message":"IPAM configuration retrieved successfully.",` +
				`"data":{"fabricName":"off","enableIpam":false,"static":{"enabled":false},"dhcp":{"enabled":false}}}`))
		case "/fabrics/on/ipam/config":
			_, _ = w.Write([]byte(`{"status":"success","data":{"fabricName":"on","enableIpam":true,` +
				`"static":{"enabled":false},"dhcp":{"enabled":true,"leaseTimeSeconds":7200}}}`))
		case "/fabrics/on/tenants/t1/ip-addresses":
			if q := r.URL.Query(); q.Get("page") != "0" || q.Get("size") != "1" {
				t.Errorf("pool read asked for page %q size %q, want 0 and 1", q.Get("page"), q.Get("size"))
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"fabricName":"on","tenantName":"t1",` +
				`"pool":{"cidr":"192.6.64.0/18","allocatableAddressCount":16382,"allocatedCount":12},` +
				`"allocations":[{"ipAddress":"192.6.64.10"}],"pagination":{"page":0,"size":1,"totalElements":12,"totalPages":12}}}`))
		case "/fabrics/off/tenants/t1/ip-addresses":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status":"error","message":"No IPAM pool exists for the tenant.",` +
				`"error":{"code":"IPAM_NOT_CONFIGURED","detail":"No IPAM pool exists for the tenant."}}`))
		case "/fabrics/gone/ipam/config":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status":"error","error":{"code":"FABRIC_NOT_FOUND"}}`))
		case "/fabrics/old/ipam/config", "/fabrics/old/tenants/t1/ip-addresses":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"timestamp":"2026-12-21T00:00:00Z","status":404,"path":"` + r.URL.Path + `"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL)
	c.c.GetTransport().SetFMDirectURL(srv.URL)
	return c
}

// TestGetIPAMConfig checks the fabric's IPAM read, and that an FM without the
// route is told apart from FM's own "not found".
func TestGetIPAMConfig(t *testing.T) {
	c := newIPAMTestClient(t)
	ctx := context.Background()

	off, err := c.GetIPAMConfig(ctx, "off")
	if err != nil || off.EnableIpam || off.Dhcp == nil || off.Dhcp.Enabled {
		t.Fatalf("GetIPAMConfig(off) = %+v, %v; want IPAM off", off, err)
	}
	on, err := c.GetIPAMConfig(ctx, "on")
	if err != nil || !on.EnableIpam || on.Dhcp == nil || !on.Dhcp.Enabled {
		t.Fatalf("GetIPAMConfig(on) = %+v, %v; want DHCP on", on, err)
	}
	if _, err := c.GetIPAMConfig(ctx, "gone"); !IsNotFound(err) || IsIPAMUnsupported(err) {
		t.Errorf("GetIPAMConfig(gone) error = %v, want FM's not found", err)
	}
	if _, err := c.GetIPAMConfig(ctx, "old"); !IsIPAMUnsupported(err) {
		t.Errorf("GetIPAMConfig(old) error = %v, want IPAM unsupported", err)
	}
}

// TestGetTenantIPPool checks that the pool read asks for one allocation and
// returns the counters, and that a tenant without a pool reads as nil.
func TestGetTenantIPPool(t *testing.T) {
	c := newIPAMTestClient(t)
	ctx := context.Background()

	pool, err := c.GetTenantIPPool(ctx, "on", "t1")
	if err != nil || pool == nil || pool.Cidr != "192.6.64.0/18" || pool.AllocatedCount != 12 || pool.AllocatableAddressCount != 16382 {
		t.Fatalf("GetTenantIPPool(on) = %+v, %v", pool, err)
	}
	if pool, err := c.GetTenantIPPool(ctx, "off", "t1"); err != nil || pool != nil {
		t.Errorf("GetTenantIPPool(off) = %+v, %v; want nil, nil", pool, err)
	}
	if _, err := c.GetTenantIPPool(ctx, "old", "t1"); !IsIPAMUnsupported(err) {
		t.Errorf("GetTenantIPPool(old) error = %v, want IPAM unsupported", err)
	}
}

// TestEnableDHCP checks that the switch sends only DHCP on, without force, and
// that ONES's refusal is told apart from a failure that can pass.
func TestEnableDHCP(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == loginPath || r.URL.Path == refreshPath {
			_, _ = w.Write([]byte(`{"data":{"message":"ok","token":"token-1","isPwdResetNeeded":false}}`))
			return
		}
		if r.Method != http.MethodPatch || r.URL.RawQuery != "" {
			t.Errorf("switch sent %s %s?%s, want PATCH without a query", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		body, _ := io.ReadAll(r.Body)
		if got, want := strings.TrimSpace(string(body)), `{"enableIpam":true,"dhcp":{"enabled":true}}`; got != want {
			t.Errorf("switch sent body %s, want %s", got, want)
		}
		switch r.URL.Path {
		case "/fabrics/ok/ipam/config":
			_, _ = w.Write([]byte(`{"status":"success","data":{"fabricName":"ok","enableIpam":true,` +
				`"static":{"enabled":false},"dhcp":{"enabled":true,"leaseTimeSeconds":7200}}}`))
		case "/fabrics/managed/ipam/config":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status":"error","message":"The fabric is managed by ONES.",` +
				`"error":{"code":"FABRIC_NOT_EXTERNALLY_MANAGED","detail":"The fabric is managed by ONES."}}`))
		case "/fabrics/syncing/ipam/config":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status":"error","message":"Fabric not found.",` +
				`"error":{"code":"FABRIC_NOT_FOUND","detail":"Fabric not found."}}`))
		case "/fabrics/session/ipam/config":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"error","message":"Session expired."}`))
		case "/fabrics/down/ipam/config":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"status":"error","message":"An unexpected error occurred."}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL)
	c.c.GetTransport().SetFMDirectURL(srv.URL)
	ctx := context.Background()

	if err := c.EnableDHCP(ctx, "ok"); err != nil {
		t.Fatalf("EnableDHCP(ok) = %v", err)
	}
	if err := c.EnableDHCP(ctx, "managed"); !IsRefused(err) || errorCode(err) != "FABRIC_NOT_EXTERNALLY_MANAGED" {
		t.Errorf("EnableDHCP(managed) = %v, want ONES's refusal FABRIC_NOT_EXTERNALLY_MANAGED", err)
	}
	for _, fabric := range []string{"down", "syncing", "session"} {
		if err := c.EnableDHCP(ctx, fabric); err == nil || IsRefused(err) {
			t.Errorf("EnableDHCP(%s) = %v, want a failure that is not a refusal", fabric, err)
		}
	}
}
