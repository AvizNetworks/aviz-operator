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

// Package onesfake is an in-memory ONES Fabric Manager. The controller tests
// use it, and the operator runs on it when ONES_SIMULATOR is set.
package onesfake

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

// Fake is an in-memory ONES Fabric Manager. It is safe for concurrent use.
type Fake struct {
	mu       sync.Mutex
	tenants  map[string]*ones.Tenant        // fabric/name
	servers  map[string][]string            // fabric/tenant -> attached servers
	gpus     map[string]map[string][]string // fabric/tenant -> server -> GPUs
	peerings map[string]*ones.VPCPeering    // fabric/name
	calls    []string
	// configStatus is what new tenants report; see SetConfigStatus.
	configStatus ones.ConfigStatus
}

var _ onesclient.API = (*Fake)(nil)

// New returns an empty Fake whose new tenants report config status Pass.
func New() *Fake {
	return &Fake{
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

func (f *Fake) record(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

// NewSimulator returns a Fake that behaves like ONES for a running operator:
// a new tenant is NotStarted until servers attach.
func NewSimulator() *Fake {
	f := New()
	f.configStatus = ones.ConfigStatusNotStarted
	return f
}

// SetConfigStatus sets the config status new tenants report. With
// ConfigStatusNotStarted a tenant turns Pass when servers first attach, as in
// ONES.
func (f *Fake) SetConfigStatus(s ones.ConfigStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configStatus = s
}

// Ping always succeeds.
func (f *Fake) Ping(context.Context) error { return nil }

// Calls returns the mutating calls made so far.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// AddTenant creates a tenant out of band, as if made outside the operator.
func (f *Fake) AddTenant(fabric, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tenants[key(fabric, name)] = &ones.Tenant{ID: 99, Name: name, FabricName: fabric, ConfigStatus: f.configStatus}
}

// AttachOutOfBand attaches a server without the operator.
func (f *Fake) AttachOutOfBand(fabric, tenant, server string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(fabric, tenant)
	f.servers[k] = append(f.servers[k], server)
}

// UnmapOutOfBand unmaps GPUs without the operator.
func (f *Fake) UnmapOutOfBand(fabric, tenant, server string, gpus ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(fabric, tenant)
	if f.gpus[k] != nil {
		f.gpus[k][server] = slices.DeleteFunc(f.gpus[k][server], func(x string) bool { return slices.Contains(gpus, x) })
	}
}

func (f *Fake) HasTenant(fabric, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.tenants[key(fabric, name)]
	return ok
}

func (f *Fake) Servers(fabric, tenant string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := slices.Clone(f.servers[key(fabric, tenant)])
	slices.Sort(s)
	return s
}

func (f *Fake) GPUs(fabric, tenant, server string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := slices.Clone(f.gpus[key(fabric, tenant)][server])
	slices.Sort(g)
	return g
}

func (f *Fake) HasPeering(fabric, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.peerings[key(fabric, name)]
	return ok
}

func (f *Fake) GetTenant(_ context.Context, fabric, name string) (*ones.Tenant, error) {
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

func (f *Fake) CreateTenant(_ context.Context, req ones.CreateTenantRequest, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(req.FabricName, req.TenantName)
	if _, ok := f.tenants[k]; ok {
		return conflict("tenant")
	}
	f.record("CreateTenant %s", k)
	n := len(f.tenants)
	vni, vlan := 10000+n, 100+n%3900
	// Like ONES, give each tenant its own VLAN and CPU and storage subnets.
	f.tenants[k] = &ones.Tenant{
		ID: int64(n + 1), Name: req.TenantName, FabricName: req.FabricName,
		Description: req.Description, MaxGpusAllowed: req.MaxGpusAllowed,
		VniID: &vni, VlanID: &vlan, ConfigStatus: f.configStatus,
		VlanSubnetCPU:     fmt.Sprintf("192.%d.0.0/16", n%250),
		VlanSubnetStorage: fmt.Sprintf("10.3.%d.%d/27", n/8%250, n%8*32),
	}
	return nil
}

func (f *Fake) DeleteTenant(_ context.Context, fabric, name string) error {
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

func (f *Fake) UpdateTenantServers(_ context.Context, req ones.UpdateTenantServersRequest) error {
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

func (f *Fake) ModifyGpuAllocations(_ context.Context, req ones.ModifyAllocationsRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(req.FabricName, req.TenantName)
	if f.gpus[k] == nil {
		f.gpus[k] = map[string][]string{}
	}
	for su, hosts := range req.Suid {
		if su == "" {
			// Like the SDK, which checks this before calling ONES.
			return &ones.ValidationError{Field: "suid[]", Message: "server index must be a whole number"}
		}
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
				// Like ONES, refuse to unmap GPUs the tenant does not hold.
				for _, g := range dg.Gpus {
					if !slices.Contains(f.gpus[k][host], g) {
						return &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409,
							Message: "One or more GPUs are not currently allocated to this tenant."}}
					}
				}
				f.gpus[k][host] = slices.DeleteFunc(f.gpus[k][host], func(x string) bool { return slices.Contains(dg.Gpus, x) })
			}
		}
	}
	return nil
}

func (f *Fake) GetVpcPeering(_ context.Context, fabric, name string) (*ones.VPCPeering, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.peerings[key(fabric, name)]
	if !ok {
		return nil, nil
	}
	// Like ONES, a read by name reports the pair as Vpcs, sorted, not as Vpc
	// and PeerVpc.
	c := *p
	c.Vpcs, c.Vpc, c.PeerVpc = slices.Sorted(slices.Values([]string{p.Vpc, p.PeerVpc})), "", ""
	return &c, nil
}

// unknownVPC reports whether a VPC name is one the Fake treats as missing:
// like ONES, it rejects such a name with 400 on create and on delete.
func unknownVPC(vpc string) bool { return strings.HasPrefix(vpc, "no-such-") }

func tenantVPC(vpc string) bool { return strings.HasSuffix(vpc, "-north-south") }

// knownVPCs refuses, like ONES, a peering naming an unknown VPC, and names it.
func knownVPCs(vpcs ...string) error {
	for _, vpc := range vpcs {
		if unknownVPC(vpc) {
			return &ones.BadRequestError{APIError: ones_gfx.APIError{StatusCode: 400, Message: "invalid VPC name " + vpc}}
		}
	}
	return nil
}

func (f *Fake) CreateVpcPeering(_ context.Context, fabric, name, vpc, peer, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := knownVPCs(vpc, peer); err != nil {
		return err
	}
	k := key(fabric, name)
	if _, ok := f.peerings[k]; ok {
		return conflict("peering")
	}
	f.record("CreateVpcPeering %s", k)
	f.peerings[k] = &ones.VPCPeering{Name: name, Vpc: vpc, PeerVpc: peer, Origin: "API", CreatedAt: "2026-11-21T00:00:00Z"}
	return nil
}

func (f *Fake) DeleteVpcPeering(_ context.Context, fabric, name, vpc, peer string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := knownVPCs(vpc, peer); err != nil {
		return err
	}
	// Like ONES, the first VPC must be the tenant's.
	if !tenantVPC(vpc) && tenantVPC(peer) {
		return &ones.BadRequestError{APIError: ones_gfx.APIError{StatusCode: 400,
			Message: "VPC name must follow the format '<tenant-name>-<fabric-name>-north-south'."}}
	}
	k := key(fabric, name)
	p, ok := f.peerings[k]
	if !ok {
		return notFound("peering")
	}
	if (p.Vpc != vpc || p.PeerVpc != peer) && (p.Vpc != peer || p.PeerVpc != vpc) {
		return &ones.BadRequestError{APIError: ones_gfx.APIError{StatusCode: 400, Message: "VPC_PEERING_PAIR_MISMATCH"}}
	}
	f.record("DeleteVpcPeering %s", k)
	delete(f.peerings, k)
	return nil
}
