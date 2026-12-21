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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ServerType says what kind of servers a ServerAllocation attaches.
// +kubebuilder:validation:Enum=CPU;GPU
type ServerType string

const (
	// ServerTypeCPU is servers without accelerators. They join the tenant's
	// network; no GPUs are listed or mapped.
	ServerTypeCPU ServerType = "CPU"
	// ServerTypeGPU is GPU servers: whole servers, or individual GPUs with
	// scope ParticularGPU.
	ServerTypeGPU ServerType = "GPU"
)

// ServerAllocationSpec defines which servers are attached to a tenant. It is
// GPUAllocation's spec with a type: the operator attaches the servers the
// same way. Listed servers are added and those it added that are no longer
// listed are removed. Servers attached to the tenant by other means are never
// touched.
//
// +kubebuilder:validation:XValidation:rule="self.tenantRef == oldSelf.tenantRef",message="tenantRef is immutable"
// +kubebuilder:validation:XValidation:rule="self.type == oldSelf.type",message="type is immutable"
// +kubebuilder:validation:XValidation:rule="self.scope == oldSelf.scope",message="scope is immutable"
// +kubebuilder:validation:XValidation:rule="self.scope != 'ParticularGPU' || self.servers.all(s, has(s.gpus) && size(s.gpus) > 0)",message="every server needs gpus when scope is ParticularGPU"
// +kubebuilder:validation:XValidation:rule="self.type != 'CPU' || self.scope != 'ParticularGPU'",message="scope ParticularGPU needs type GPU"
// +kubebuilder:validation:XValidation:rule="self.type != 'CPU' || !has(self.servers) || self.servers.all(s, !has(s.gpus) && (!has(s.shared) || !s.shared))",message="servers of type CPU list no gpus and are not shared"
type ServerAllocationSpec struct {
	// TenantRef is the name of a Tenant in the same namespace.
	// +kubebuilder:validation:MinLength=1
	TenantRef string `json:"tenantRef"`

	// Type is CPU for servers without accelerators, or GPU for GPU servers.
	// It only states the intent, so that it is checked and shown: ONES
	// attaches both the same way.
	// +required
	Type ServerType `json:"type"`

	// Scope is WholeServer (the default) to attach whole servers, or, with
	// type GPU, ParticularGPU to attach servers and then map individual GPUs
	// to the tenant. ParticularGPU is valid only on externally managed fabrics.
	// +kubebuilder:default=WholeServer
	// +optional
	Scope AllocationScope `json:"scope,omitempty"`

	// Servers is the desired set of servers.
	// +listType=map
	// +listMapKey=name
	// +optional
	Servers []GPUServer `json:"servers,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=osa
// +kubebuilder:printcolumn:name="Tenant",type=string,JSONPath=`.spec.tenantRef`
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Scope",type=string,JSONPath=`.spec.scope`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ServerAllocation attaches servers, CPU or GPU, to a Tenant, and with type
// GPU optionally individual GPUs. It does what GPUAllocation does, under a
// name that also fits servers without GPUs.
type ServerAllocation struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec ServerAllocationSpec `json:"spec"`

	// +optional
	Status GPUAllocationStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// ServerAllocationList contains a list of ServerAllocation.
type ServerAllocationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []ServerAllocation `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &ServerAllocation{}, &ServerAllocationList{})
		return nil
	})
}

// Allocation is what GPUAllocation and ServerAllocation have in common. The
// operator attaches servers the same way for both, through this interface.
// +kubebuilder:object:generate=false
type Allocation interface {
	metav1.Object
	runtime.Object
	// AllocationKind is the object's kind, for messages.
	AllocationKind() string
	AllocationTenantRef() string
	AllocationScope() AllocationScope
	AllocationServers() []GPUServer
	// AllocationStatus points at the object's status, so it can be changed in
	// place.
	AllocationStatus() *GPUAllocationStatus
}

var (
	_ Allocation = (*GPUAllocation)(nil)
	_ Allocation = (*ServerAllocation)(nil)
)

func (a *GPUAllocation) AllocationKind() string                 { return "GPUAllocation" }
func (a *GPUAllocation) AllocationTenantRef() string            { return a.Spec.TenantRef }
func (a *GPUAllocation) AllocationScope() AllocationScope       { return a.Spec.Scope }
func (a *GPUAllocation) AllocationServers() []GPUServer         { return a.Spec.Servers }
func (a *GPUAllocation) AllocationStatus() *GPUAllocationStatus { return &a.Status }

func (a *ServerAllocation) AllocationKind() string                 { return "ServerAllocation" }
func (a *ServerAllocation) AllocationTenantRef() string            { return a.Spec.TenantRef }
func (a *ServerAllocation) AllocationScope() AllocationScope       { return a.Spec.Scope }
func (a *ServerAllocation) AllocationServers() []GPUServer         { return a.Spec.Servers }
func (a *ServerAllocation) AllocationStatus() *GPUAllocationStatus { return &a.Status }
