/*
Copyright 2026.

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

package controller

import (
	"testing"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"

	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

func TestEndpointDrift(t *testing.T) {
	tenant := ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: "a"}
	service := func(endpoints ...string) ones.NetworkPolicySide {
		return ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeService, TenantName: "b", ServiceName: "db", Endpoints: endpoints}
	}
	want := onesclient.NetworkPolicyRequest{Name: "p", Source: tenant, Destination: service("10.0.0.5", "10.0.0.6")}
	remote := &ones.NetworkPolicy{Spec: ones.NetworkPolicySpec{Source: tenant, Destination: service("10.0.0.6/32", "10.0.0.5")}}
	if msg := endpointDrift("p", want, remote); msg != "" {
		t.Fatalf("order and /32 must not matter: %s", msg)
	}
	if !inONES(want, remote) {
		t.Fatal("inONES must read 10.0.0.6/32 as 10.0.0.6")
	}
	remote.Spec.Source.Endpoints = []string{"10.9.9.9"}
	if msg := endpointDrift("p", want, remote); msg != "" {
		t.Fatalf("a tenant side's endpoints are not compared: %s", msg)
	}
	remote.Spec.Destination = service("10.0.0.5")
	if got, exp := endpointDrift("p", want, remote),
		`the endpoints of ONES network policy "p" differ from the spec; destination only in the spec: 10.0.0.6`; got != exp {
		t.Fatalf("got %q, want %q", got, exp)
	}
}
