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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
)

// TestNetworkPolicyCalls checks that the SDK's policy calls reach FM's own
// port with the paths and body FM takes, with the rules only when there are
// any, and that a listed policy's rules are read whether FM reports a port as
// a number or a string.
func TestNetworkPolicyCalls(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == loginPath:
			_, _ = w.Write([]byte(`{"data":{"message":"ok","token":"token-1","isPwdResetNeeded":false}}`))
		case r.URL.Path == "/fabrics/fab1/networkpolicy" && r.Method == http.MethodPost:
			var b map[string]any
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				t.Errorf("decode create body: %v", err)
			}
			mu.Lock()
			bodies = append(bodies, b)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"policyName":"p1"}`))
		case r.URL.Path == "/fabrics/fab1/networkpolicy" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"status":"success","fabricName":"fab1","count":1,"policies":[` +
				`{"policy":{"name":"p1"},"spec":{"source":{"type":"tenant","tenantName":"a"},"destination":{"type":"tenant","tenantName":"b"},` +
				`"traffic":{"rules":[{"protocol":"tcp","port":443,"action":"allow"},{"protocol":"udp","port":"8000-8100","sourcePort":53,"action":"deny"}]}}}]}`))
		case r.URL.Path == "/fabrics/fab1/networkpolicy/p1" && r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{"policyName":"p1"}`))
		case r.URL.Path == "/fabrics/gone/networkpolicy":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status":"error","error":{"code":"FABRIC_NOT_FOUND"}}`))
		case r.URL.Path == "/fabrics/empty/networkpolicy":
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/fabrics/old/networkpolicy":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"timestamp":"2026-12-14T00:00:00Z","status":404,"path":"/fabrics/old/networkpolicy"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	c.c.GetTransport().SetFMDirectURL(srv.URL)
	ctx := context.Background()

	a := ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: "a"}
	db := ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeService, TenantName: "b", ServiceName: "db", Endpoints: []string{"10.0.0.5"}}
	rules := []NetworkPolicyRule{
		{Protocol: "tcp", Port: "5432", Action: ones.NetworkPolicyActionAllow},
		{Protocol: "udp", Port: "8000-8100", SourcePort: "53", Action: "deny"},
		{Protocol: "icmp", Action: ones.NetworkPolicyActionAllow},
	}
	if err := c.CreateNetworkPolicy(ctx, "fab1", NetworkPolicyRequest{Name: "p1", Source: a, Destination: db, Rules: rules}, "k1"); err != nil {
		t.Fatalf("create with rules: %v", err)
	}
	if err := c.CreateNetworkPolicy(ctx, "fab1", NetworkPolicyRequest{Name: "p2", Source: a, Destination: db}, "k2"); err != nil {
		t.Fatalf("create: %v", err)
	}
	var want []map[string]any
	if err := json.Unmarshal([]byte(`[
		{"policy": {"name": "p1"}, "spec": {
			"source": {"type": "tenant", "tenantName": "a"},
			"destination": {"type": "service", "tenantName": "b", "serviceName": "db", "endpoints": ["10.0.0.5"]},
			"traffic": {"rules": [
				{"protocol": "tcp", "port": "5432", "action": "allow"},
				{"protocol": "udp", "port": "8000-8100", "sourcePort": "53", "action": "deny"},
				{"protocol": "icmp", "action": "allow"}]}}},
		{"policy": {"name": "p2"}, "spec": {
			"source": {"type": "tenant", "tenantName": "a"},
			"destination": {"type": "service", "tenantName": "b", "serviceName": "db", "endpoints": ["10.0.0.5"]}}}
	]`), &want); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := bodies
	mu.Unlock()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("create bodies:\n got %v\nwant %v", got, want)
	}

	p, err := c.GetNetworkPolicy(ctx, "fab1", "p1")
	if err != nil || p == nil || p.Spec.Destination.TenantName != "b" || p.Spec.Traffic == nil {
		t.Fatalf("get p1 = %+v, %v", p, err)
	}
	wantRules := []ones.NetworkPolicyRule{
		{Protocol: "tcp", Port: "443", Action: ones.NetworkPolicyActionAllow},
		{Protocol: "udp", Port: "8000-8100", SourcePort: "53", Action: "deny"},
	}
	if !reflect.DeepEqual(p.Spec.Traffic.Rules, wantRules) {
		t.Errorf("p1 rules = %+v, want %+v", p.Spec.Traffic.Rules, wantRules)
	}
	if p, err := c.GetNetworkPolicy(ctx, "fab1", "p9"); err != nil || p != nil {
		t.Errorf("get missing policy = %+v, %v; want nil, nil", p, err)
	}
	if p, err := c.GetNetworkPolicy(ctx, "gone", "p1"); err != nil || p != nil {
		t.Errorf("get on a missing fabric = %+v, %v; want nil, nil", p, err)
	}
	if p, err := c.GetNetworkPolicy(ctx, "empty", "p1"); err == nil {
		t.Errorf("get with no content = %+v, nil; want an error", p)
	}
	if _, err := c.GetNetworkPolicy(ctx, "old", "p1"); !IsNetworkPoliciesUnsupported(err) {
		t.Errorf("get on an FM without policies: err = %v, want unsupported", err)
	}
	if err := c.DeleteNetworkPolicy(ctx, "fab1", "p1"); err != nil {
		t.Errorf("delete: %v", err)
	}
}
