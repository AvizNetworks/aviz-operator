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
	"time"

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
	vfs      map[string]string              // fabric/server/DPU interface -> tenant holding the VF
	// policies holds network policies by fabric/name.
	policies map[string]onesclient.NetworkPolicyRequest
	// peeringKeys are the idempotency keys of peerings created.
	peeringKeys map[string]bool
	calls       []string
	// serverHolders is the tenant outside the operator that holds a server's
	// GPUs, by fabric/server; see SetServerHolder.
	serverHolders map[string]string
	// mapErrs is what mapping GPUs fails with, by server, and listErr what
	// listing them does.
	mapErrs map[string]error
	listErr error
	// failedGPUs are mapped GPUs whose configuration failed, by
	// fabric/tenant/server/GPU.
	failedGPUs map[string]bool
	// configStatus is what new tenants report; see SetConfigStatus.
	configStatus ones.ConfigStatus

	// ipam is the fabrics' IPAM settings and the tenants' pools; see ipam.go.
	ipam ipamState
}

var _ onesclient.API = (*Fake)(nil)

// New returns an empty Fake whose new tenants report config status Pass.
func New() *Fake {
	return &Fake{
		tenants:       map[string]*ones.Tenant{},
		servers:       map[string][]string{},
		gpus:          map[string]map[string][]string{},
		peerings:      map[string]*ones.VPCPeering{},
		vfs:           map[string]string{},
		policies:      map[string]onesclient.NetworkPolicyRequest{},
		peeringKeys:   map[string]bool{},
		serverHolders: map[string]string{},
		mapErrs:       map[string]error{},
		failedGPUs:    map[string]bool{},
		configStatus:  ones.ConfigStatusPass,
	}
}

func key(a, b string) string { return a + "/" + b }

func notFound(what string) error {
	return &ones.NotFoundError{APIError: ones_gfx.APIError{StatusCode: 404, Message: what + " not found"}}
}

func conflict(what string) error {
	return &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: what + " already exists"}}
}

// fmError is an FM error answer, with the code FM puts in its body.
func fmError(status int, code, msg string) error {
	api := ones_gfx.APIError{StatusCode: status, Message: msg, ResponseBody: map[string]any{
		"status": "error", "message": msg, "error": map[string]any{"code": code, "detail": msg},
	}}
	if status == 404 {
		return &ones.NotFoundError{APIError: api}
	}
	return &ones.ConflictError{APIError: api}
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

// SetServerHolder makes another tenant hold a server's GPUs, so that ONES
// refuses to attach it, or frees it when tenant is "".
func (f *Fake) SetServerHolder(fabric, server, tenant string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serverHolders[key(fabric, server)] = tenant
}

// SetMapGPUsError makes mapping GPUs on a server fail with err, or succeed
// again with nil.
func (f *Fake) SetMapGPUsError(server string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mapErrs[server] = err
}

// SetListGPUsError makes GetTenantGPUs fail with err, or succeed again with nil.
func (f *Fake) SetListGPUsError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listErr = err
}

// SetGPUFailed makes ONES list a GPU as one whose mapping failed, until it is
// mapped again.
func (f *Fake) SetGPUFailed(fabric, tenant, server, gpu string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failedGPUs[key(fabric, tenant)+"/"+server+"/"+gpu] = true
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

// VFHolder returns the tenant holding a VF, named by its DPU or host
// interface, or "" when it is free.
func (f *Fake) VFHolder(fabric, server, vf string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vfs[vfKey(fabric, server, vfInterface(vf))]
}

// SetVFHolder assigns a VF to tenant, or frees it when tenant is "", without
// the operator.
func (f *Fake) SetVFHolder(fabric, server, vf, tenant string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tenant == "" {
		delete(f.vfs, vfKey(fabric, server, vfInterface(vf)))
		return
	}
	f.vfs[vfKey(fabric, server, vfInterface(vf))] = tenant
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

// SetPeeringOrigin sets how ONES says a peering was made, such as by a network
// policy.
func (f *Fake) SetPeeringOrigin(fabric, name string, origin ones.VPCPeeringOrigin) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.peerings[key(fabric, name)]; ok {
		p.Origin = origin
	}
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
	vni, vlan, nsVni := 10000+len(f.tenants), 100+len(f.tenants), 6000+len(f.tenants)
	f.tenants[k] = &ones.Tenant{
		ID: int64(len(f.tenants) + 1), Name: req.TenantName, FabricName: req.FabricName,
		Description: req.Description, MaxGpusAllowed: req.MaxGpusAllowed,
		VniID: &vni, VlanID: &vlan, NsVniID: &nsVni, ConfigStatus: f.configStatus,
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
			if h := f.serverHolders[key(req.FabricName, s.ServerName)]; h != "" {
				return fmError(409, "GPU_ALREADY_ALLOCATED",
					fmt.Sprintf("GPUs of server '%s' are already allocated to tenant '%s'.", s.ServerName, h))
			}
			if !slices.Contains(f.servers[k], s.ServerName) {
				f.servers[k] = append(f.servers[k], s.ServerName)
			}
		} else {
			if len(f.gpus[k][s.ServerName]) > 0 {
				return &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: "server has GPUs mapped"}}
			}
			f.servers[k] = slices.DeleteFunc(f.servers[k], func(x string) bool { return x == s.ServerName })
			// Like ONES, which frees the tenant's VFs on a server that leaves it.
			for _, v := range serverVFs {
				if vk := vfKey(req.FabricName, s.ServerName, v[0]); f.vfs[vk] == req.TenantName {
					delete(f.vfs, vk)
				}
			}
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
				return fmError(409, "SERVER_NOT_ATTACHED_TO_TENANT",
					fmt.Sprintf("Server '%s' is not attached to tenant '%s'.", host, req.TenantName))
			}
			f.record("ModifyGpuAllocations %s %s %s %v", k, req.Action, host, dg.Gpus)
			if req.Action == ones.GpuActionAdd {
				if err := f.mapErrs[host]; err != nil {
					return err
				}
				// Like ONES, which knows only the scale unit "0" of its servers.
				if su != "0" {
					return &ones.BadRequestError{APIError: ones_gfx.APIError{StatusCode: 400, Message: "no server in scale unit " + su}}
				}
				for _, g := range dg.Gpus {
					delete(f.failedGPUs, k+"/"+host+"/"+g)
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

func (f *Fake) GetTenantGPUs(_ context.Context, fabric, tenant string) (map[string]map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	k, gpus := key(fabric, tenant), map[string]map[string]bool{}
	for server, names := range f.gpus[k] {
		gpus[server] = map[string]bool{}
		for _, g := range names {
			gpus[server][g] = !f.failedGPUs[k+"/"+server+"/"+g]
		}
	}
	return gpus, nil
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

func (f *Fake) CreateVpcPeering(_ context.Context, fabric, name, vpc, peer, idempotencyKey string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := knownVPCs(vpc, peer); err != nil {
		return err
	}
	// Like ONES, a key that made a peering gets that create's answer again
	// and makes nothing, even once the peering is deleted.
	if f.peeringKeys[idempotencyKey] {
		return nil
	}
	k := key(fabric, name)
	if _, ok := f.peerings[k]; ok {
		return conflict("peering")
	}
	f.record("CreateVpcPeering %s", k)
	f.peerings[k] = &ones.VPCPeering{Name: name, Vpc: vpc, PeerVpc: peer, Origin: "API",
		CreatedAt: ones_gfx.Timestamp(time.Now().UTC().Format(time.RFC3339Nano))}
	if idempotencyKey != "" {
		f.peeringKeys[idempotencyKey] = true
	}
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

// serverVFs are the VFs that every server's single DPU presents, as DPU
// interface and host interface, as on the GTC_Berlin lab fabric.
var serverVFs = [][2]string{{"swp3", "eth17"}, {"swp4", "eth18"}, {"swp5", "eth19"}, {"swp6", "eth20"}}

// vfInterface returns the DPU interface of a VF named by either interface, or
// "" when the server has no such VF.
func vfInterface(name string) string {
	for _, v := range serverVFs {
		if name == v[0] || name == v[1] {
			return v[0]
		}
	}
	return ""
}

func vfKey(fabric, server, dpuIf string) string { return fabric + "/" + server + "/" + dpuIf }

func (f *Fake) ListVFs(_ context.Context, fabric, server string) (*ones.VFInterfaceList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dpu := ones.VFDpuEntry{DpuName: server + "-dpu-00"}
	for _, v := range serverVFs {
		vf := ones.VFInterface{IfName: v[0], ServerIf: v[1], Status: "free"}
		if t := f.vfs[vfKey(fabric, server, v[0])]; t != "" {
			vf.Status, vf.TenantName = "provisioned", t
		}
		dpu.VfInterfaces = append(dpu.VfInterfaces, vf)
	}
	return &ones.VFInterfaceList{ServerName: server, FabricName: fabric, DpuCount: 1, Dpus: []ones.VFDpuEntry{dpu}}, nil
}

func (f *Fake) AssignVF(_ context.Context, fabric, server, vf, tenant string) (*ones.VFAssignment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tenants[key(fabric, tenant)]
	if !ok {
		return nil, notFound("tenant")
	}
	if !slices.Contains(f.servers[key(fabric, tenant)], server) {
		return nil, fmError(409, "SERVER_NOT_IN_TENANT",
			fmt.Sprintf("Server '%s' is not a member of tenant '%s'.", server, tenant))
	}
	dpuIf := vfInterface(vf)
	if dpuIf == "" {
		return nil, fmError(404, "VF_NOT_FOUND", fmt.Sprintf("VF interface '%s' not found for server '%s'.", vf, server))
	}
	k := vfKey(fabric, server, dpuIf)
	if holder := f.vfs[k]; holder != "" {
		return nil, fmError(409, "VF_ALREADY_PROVISIONED",
			fmt.Sprintf("VF '%s' is already provisioned to tenant '%s'.", vf, holder))
	}
	f.record("AssignVF %s/%s %s %s", fabric, server, dpuIf, tenant)
	f.vfs[k] = tenant
	a := &ones.VFAssignment{
		VfID: vf, ServerName: server, FabricName: fabric, TenantName: tenant,
		Status: "provisioned", Gateway: "192.8.128.21/16",
	}
	if t.VlanID != nil {
		a.VlanID = *t.VlanID
	}
	if t.NsVniID != nil {
		a.VniID = *t.NsVniID
	}
	return a, nil
}

func (f *Fake) UnassignVF(_ context.Context, fabric, server, vf string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	dpuIf := vfInterface(vf)
	if dpuIf == "" {
		return fmError(404, "VF_NOT_FOUND", fmt.Sprintf("VF interface '%s' not found for server '%s'.", vf, server))
	}
	k := vfKey(fabric, server, dpuIf)
	if f.vfs[k] == "" {
		return fmError(409, "VF_ALREADY_FREE", fmt.Sprintf("VF '%s' is already free (not assigned to any tenant).", vf))
	}
	f.record("UnassignVF %s/%s %s", fabric, server, dpuIf)
	delete(f.vfs, k)
	return nil
}

// NetworkPolicy returns the policy as the operator created it.
func (f *Fake) NetworkPolicy(fabric, name string) (onesclient.NetworkPolicyRequest, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.policies[key(fabric, name)]
	return p, ok
}

func (f *Fake) GetNetworkPolicy(_ context.Context, fabric, name string) (*ones.NetworkPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.policies[key(fabric, name)]
	if !ok {
		return nil, nil
	}
	np := &ones.NetworkPolicy{
		Policy: ones.NetworkPolicyName{Name: p.Name},
		Spec:   ones.NetworkPolicySpec{Source: p.Source, Destination: p.Destination},
	}
	if len(p.Rules) > 0 {
		np.Spec.Traffic = &ones.NetworkPolicyTraffic{}
		for _, r := range p.Rules {
			np.Spec.Traffic.Rules = append(np.Spec.Traffic.Rules, ones.NetworkPolicyRule{Protocol: r.Protocol,
				Port: ones.NetworkPolicyPort(r.Port), SourcePort: ones.NetworkPolicyPort(r.SourcePort), Action: r.Action})
		}
	}
	return np, nil
}

// SetNetworkPolicyRules changes a policy's rules, as a change made in ONES
// would.
func (f *Fake) SetNetworkPolicyRules(fabric, name string, rules []onesclient.NetworkPolicyRule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.policies[key(fabric, name)]
	p.Rules = slices.Clone(rules)
	f.policies[key(fabric, name)] = p
}

// PutNetworkPolicy makes or replaces a policy, as a change made in ONES
// would.
func (f *Fake) PutNetworkPolicy(fabric string, req onesclient.NetworkPolicyRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req.Source.Endpoints = slices.Clone(req.Source.Endpoints)
	req.Destination.Endpoints = slices.Clone(req.Destination.Endpoints)
	req.Rules = slices.Clone(req.Rules)
	f.policies[key(fabric, req.Name)] = req
}

func (f *Fake) CreateNetworkPolicy(_ context.Context, fabric string, req onesclient.NetworkPolicyRequest, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(fabric, req.Name)
	if _, ok := f.policies[k]; ok {
		return conflict("network policy")
	}
	// Like ONES, which keeps one policy per pair of tenants.
	for pk, p := range f.policies {
		if strings.HasPrefix(pk, fabric+"/") && p.Source.TenantName == req.Source.TenantName &&
			p.Destination.TenantName == req.Destination.TenantName {
			return fmError(409, "NETWORK_POLICY_CONFLICT", fmt.Sprintf("A network policy '%s' already exists between '%s' and '%s'.",
				p.Name, req.Source.TenantName, req.Destination.TenantName))
		}
	}
	f.record("CreateNetworkPolicy %s", k)
	req.Rules = slices.Clone(req.Rules)
	f.policies[k] = req
	return nil
}

func (f *Fake) DeleteNetworkPolicy(_ context.Context, fabric, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(fabric, name)
	if _, ok := f.policies[k]; !ok {
		return notFound("network policy")
	}
	f.record("DeleteNetworkPolicy %s", k)
	delete(f.policies, k)
	return nil
}
