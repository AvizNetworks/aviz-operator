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

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones_gfx"

	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

// fakeONES is an in-memory ONES Fabric Manager.
type fakeONES struct {
	mu       sync.Mutex
	tenants  map[string]*ones.Tenant        // fabric/name
	servers  map[string][]string            // fabric/tenant -> attached servers
	gpus     map[string]map[string][]string // fabric/tenant -> server -> GPUs
	peerings map[string]*ones.VPCPeering    // fabric/name
	calls    []string
	// configStatus is what new tenants report.
	configStatus ones.ConfigStatus
}

var _ onesclient.API = (*fakeONES)(nil)

func newFakeONES() *fakeONES {
	return &fakeONES{
		tenants:      map[string]*ones.Tenant{},
		servers:      map[string][]string{},
		gpus:         map[string]map[string][]string{},
		peerings:     map[string]*ones.VPCPeering{},
		configStatus: ones.ConfigStatusPass,
	}
}

func key(a, b string) string { return a + "/" + b }

func notFound(what string) error {
	return &ones.NotFoundError{APIError: ones_gfx.APIError{StatusCode: 404, Message: what + " not found"}}
}

func conflict(what string) error {
	return &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: what + " already exists"}}
}

func (f *fakeONES) record(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

// Calls returns the mutating calls made so far.
func (f *fakeONES) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// AddTenant creates a tenant out of band, as if made outside the operator.
func (f *fakeONES) AddTenant(fabric, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tenants[key(fabric, name)] = &ones.Tenant{ID: 99, Name: name, FabricName: fabric, ConfigStatus: f.configStatus}
}

// AttachOutOfBand attaches a server without the operator.
func (f *fakeONES) AttachOutOfBand(fabric, tenant, server string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(fabric, tenant)
	f.servers[k] = append(f.servers[k], server)
}

func (f *fakeONES) HasTenant(fabric, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.tenants[key(fabric, name)]
	return ok
}

func (f *fakeONES) Servers(fabric, tenant string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := slices.Clone(f.servers[key(fabric, tenant)])
	slices.Sort(s)
	return s
}

func (f *fakeONES) GPUs(fabric, tenant, server string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := slices.Clone(f.gpus[key(fabric, tenant)][server])
	slices.Sort(g)
	return g
}

func (f *fakeONES) HasPeering(fabric, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.peerings[key(fabric, name)]
	return ok
}

func (f *fakeONES) GetTenant(_ context.Context, fabric, name string) (*ones.Tenant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tenants[key(fabric, name)]
	if !ok {
		return nil, nil
	}
	c := *t
	c.AllotedGpus = strings.Join(f.servers[key(fabric, name)], ",")
	return &c, nil
}

func (f *fakeONES) CreateTenant(_ context.Context, req ones.CreateTenantRequest, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(req.FabricName, req.TenantName)
	if _, ok := f.tenants[k]; ok {
		return conflict("tenant")
	}
	f.record("CreateTenant %s", k)
	vni := 10000 + len(f.tenants)
	f.tenants[k] = &ones.Tenant{
		ID: int64(len(f.tenants) + 1), Name: req.TenantName, FabricName: req.FabricName,
		Description: req.Description, MaxGpusAllowed: req.MaxGpusAllowed,
		VniID: &vni, ConfigStatus: f.configStatus,
	}
	return nil
}

func (f *fakeONES) DeleteTenant(_ context.Context, fabric, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(fabric, name)
	if _, ok := f.tenants[k]; !ok {
		return notFound("tenant")
	}
	if len(f.servers[k]) > 0 {
		return &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: "tenant has servers"}}
	}
	f.record("DeleteTenant %s", k)
	delete(f.tenants, k)
	return nil
}

func (f *fakeONES) UpdateTenantServers(_ context.Context, req ones.UpdateTenantServersRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(req.FabricName, req.TenantName)
	if _, ok := f.tenants[k]; !ok {
		return notFound("tenant")
	}
	for _, s := range req.Servers {
		f.record("UpdateTenantServers %s %s %s", k, req.Action, s.ServerName)
		if req.Action == ones.GpuActionAdd {
			if !slices.Contains(f.servers[k], s.ServerName) {
				f.servers[k] = append(f.servers[k], s.ServerName)
			}
		} else {
			if len(f.gpus[k][s.ServerName]) > 0 {
				return &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: "server has GPUs mapped"}}
			}
			f.servers[k] = slices.DeleteFunc(f.servers[k], func(x string) bool { return x == s.ServerName })
		}
	}
	// Like ONES, a tenant is configured on the fabric when servers first attach.
	if t := f.tenants[k]; req.Action == ones.GpuActionAdd && t.ConfigStatus == ones.ConfigStatusNotStarted {
		t.ConfigStatus = ones.ConfigStatusPass
	}
	return nil
}

func (f *fakeONES) ModifyGpuAllocations(_ context.Context, req ones.ModifyAllocationsRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(req.FabricName, req.TenantName)
	if f.gpus[k] == nil {
		f.gpus[k] = map[string][]string{}
	}
	for _, hosts := range req.Suid {
		for host, dg := range hosts {
			if !slices.Contains(f.servers[k], host) {
				return &ones.BadRequestError{APIError: ones_gfx.APIError{StatusCode: 400, Message: "server not attached"}}
			}
			f.record("ModifyGpuAllocations %s %s %s %v", k, req.Action, host, dg.Gpus)
			if req.Action == ones.GpuActionAdd {
				for _, g := range dg.Gpus {
					if !slices.Contains(f.gpus[k][host], g) {
						f.gpus[k][host] = append(f.gpus[k][host], g)
					}
				}
			} else {
				f.gpus[k][host] = slices.DeleteFunc(f.gpus[k][host], func(x string) bool { return slices.Contains(dg.Gpus, x) })
			}
		}
	}
	return nil
}

func (f *fakeONES) GetVpcPeering(_ context.Context, fabric, name string) (*ones.VPCPeering, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.peerings[key(fabric, name)]
	if !ok {
		return nil, nil
	}
	c := *p
	return &c, nil
}

func (f *fakeONES) CreateVpcPeering(_ context.Context, fabric, name, vpc, peer, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(fabric, name)
	if _, ok := f.peerings[k]; ok {
		return conflict("peering")
	}
	f.record("CreateVpcPeering %s", k)
	f.peerings[k] = &ones.VPCPeering{Name: name, Vpc: vpc, PeerVpc: peer, Origin: "API", CreatedAt: "2026-11-21T00:00:00Z"}
	return nil
}

func (f *fakeONES) DeleteVpcPeering(_ context.Context, fabric, name, vpc, peer string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(fabric, name)
	p, ok := f.peerings[k]
	if !ok {
		return notFound("peering")
	}
	if !samePair(p.Vpc, p.PeerVpc, vpc, peer) {
		return &ones.BadRequestError{APIError: ones_gfx.APIError{StatusCode: 400, Message: "VPC_PEERING_PAIR_MISMATCH"}}
	}
	f.record("DeleteVpcPeering %s", k)
	delete(f.peerings, k)
	return nil
}
