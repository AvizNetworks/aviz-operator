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

package v1alpha1

import (
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// AllocationScope selects whole-server or per-GPU allocation.
// +kubebuilder:validation:Enum=WholeServer;ParticularGPU
type AllocationScope string

const (
	AllocationScopeWholeServer   AllocationScope = "WholeServer"
	AllocationScopeParticularGPU AllocationScope = "ParticularGPU"
)

// GPUServer is one server attached to the tenant, by a GPUAllocation or a
// ServerAllocation.
type GPUServer struct {
	// Name is the server's hostname as ONES knows it.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Shared attaches the server in shared mode, so several tenants can each
	// take some of its GPUs. Omit to keep ONES's default.
	// +optional
	Shared *bool `json:"shared,omitempty"`

	// ScaleUnitIndex is the server's scale-unit index (the outer key of the
	// ONES suid map). Used only with scope ParticularGPU. Defaults to "0".
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	// +optional
	ScaleUnitIndex string `json:"scaleUnitIndex,omitempty"`

	// GPUs lists the GPU ids (for example G0, G1) to map to the tenant.
	// Required with scope ParticularGPU and ignored with WholeServer.
	// +listType=set
	// +optional
	GPUs []string `json:"gpus,omitempty"`

	// VFs lists virtual functions (VFs) of the server's DPU to assign to the
	// tenant, by their host interface name as ONES lists it (serverIf, for
	// example eth17). ONES then puts each VF in the tenant's network, so the
	// host reaches the tenant VLAN through it.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`
	// +optional
	VFs []string `json:"vfs,omitempty"`
}

// GPUAllocationSpec defines which GPU servers (and, optionally, which GPUs on
// them) are attached to a tenant. The operator adds servers and GPUs that are
// listed and removes those it added that are no longer listed. Servers
// attached to the tenant by other means are never touched.
//
// +kubebuilder:validation:XValidation:rule="self.tenantRef == oldSelf.tenantRef",message="tenantRef is immutable"
// +kubebuilder:validation:XValidation:rule="self.scope == oldSelf.scope",message="scope is immutable"
// +kubebuilder:validation:XValidation:rule="self.scope != 'ParticularGPU' || self.servers.all(s, has(s.gpus) && size(s.gpus) > 0)",message="every server needs gpus when scope is ParticularGPU"
type GPUAllocationSpec struct {
	// TenantRef is the name of a Tenant in the same namespace.
	// +kubebuilder:validation:MinLength=1
	TenantRef string `json:"tenantRef"`

	// Scope is WholeServer (the default) to attach whole servers, or
	// ParticularGPU to attach servers and then map individual GPUs to the
	// tenant. ParticularGPU is valid only on externally managed fabrics.
	// +kubebuilder:default=WholeServer
	// +optional
	Scope AllocationScope `json:"scope,omitempty"`

	// Servers is the desired set of servers.
	// +listType=map
	// +listMapKey=name
	// +optional
	Servers []GPUServer `json:"servers,omitempty"`
}

// AppliedServer records a server, and the GPUs on it, that this allocation
// attached in ONES.
type AppliedServer struct {
	Name string `json:"name"`
	// +optional
	ScaleUnitIndex string `json:"scaleUnitIndex,omitempty"`
	// +optional
	GPUs []string `json:"gpus,omitempty"`
	// VFs are the VFs this allocation assigned to the tenant on this server.
	// +listType=map
	// +listMapKey=name
	// +optional
	VFs []AppliedVF `json:"vfs,omitempty"`
}

// AppliedVF records a VF that an allocation assigned to its tenant, with the
// tenant network ONES put it in.
type AppliedVF struct {
	// Name is the VF's host interface, as the spec lists it.
	Name string `json:"name"`
	// +optional
	DPU string `json:"dpu,omitempty"`
	// Interface is the VF's interface on the DPU, for example swp3.
	// +optional
	Interface string `json:"interface,omitempty"`
	// VLAN and VNI identify the tenant network the VF is in.
	// +optional
	VLAN int32 `json:"vlan,omitempty"`
	// +optional
	VNI int32 `json:"vni,omitempty"`
	// Gateway is the tenant gateway on the DPU. Without IPAM, give the host
	// interface an address from the tenant's IP pool and route through it.
	// +optional
	Gateway string `json:"gateway,omitempty"`
	// IPAddress is the address ONES gave the VF, when IPAM or DHCP is enabled
	// on the fabric.
	// +optional
	IPAddress string `json:"ipAddress,omitempty"`
	// IPAssignStatus is ONES's report on that address, for example
	// IP_ASSIGN_FAILED when the VF was assigned but its address was not.
	// +optional
	IPAssignStatus string `json:"ipAssignStatus,omitempty"`
}

// GPUAllocationStatus defines the observed state of a GPUAllocation or a
// ServerAllocation.
type GPUAllocationStatus struct {
	// Fabric and TenantName are the ONES tenant this allocation was applied
	// to, kept so cleanup works even after the Tenant object is gone.
	// +optional
	Fabric string `json:"fabric,omitempty"`
	// +optional
	TenantName string `json:"tenantName,omitempty"`

	// AppliedServers is what this object has attached in ONES. The operator
	// detaches only what is recorded here.
	// +listType=map
	// +listMapKey=name
	// +optional
	AppliedServers []AppliedServer `json:"appliedServers,omitempty"`

	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=oga
// +kubebuilder:printcolumn:name="Tenant",type=string,JSONPath=`.spec.tenantRef`
// +kubebuilder:printcolumn:name="Scope",type=string,JSONPath=`.spec.scope`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// GPUAllocation attaches GPU servers, or individual GPUs, to a Tenant.
type GPUAllocation struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec GPUAllocationSpec `json:"spec"`

	// +optional
	Status GPUAllocationStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// GPUAllocationList contains a list of GPUAllocation.
type GPUAllocationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []GPUAllocation `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &GPUAllocation{}, &GPUAllocationList{})
		return nil
	})
}

// ConflictWith says why two allocations cannot both list this server, one
// as s and the other as o, or "" when they can: only for different tenants,
// both marking it shared, with no GPU in common.
func (s GPUServer) ConflictWith(o GPUServer, sameTenant bool) string {
	switch {
	case sameTenant:
		return "for the same tenant"
	case s.Shared == nil || !*s.Shared || o.Shared == nil || !*o.Shared:
		return "for another tenant; set shared: true in both to share it"
	}
	var common []string
	for _, g := range s.GPUs {
		if slices.Contains(o.GPUs, g) {
			common = append(common, g)
		}
	}
	if len(common) > 0 {
		return fmt.Sprintf("with GPUs %v for another tenant", common)
	}
	return ""
}
