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

// TenantSpec defines the desired state of a ONES Spectrum-X tenant.
//
// ONES has no API to change a tenant's description, GPU quota or sharing mode
// after creation, so every field is immutable. Delete and recreate the Tenant
// to change them.
//
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Tenant spec is immutable; delete and recreate the Tenant to change it"
type TenantSpec struct {
	// Fabric is the ONES fabric the tenant lives on.
	// +kubebuilder:validation:MinLength=1
	Fabric string `json:"fabric"`

	// TenantName is the tenant's name in ONES. Defaults to metadata.name.
	// +optional
	TenantName string `json:"tenantName,omitempty"`

	// Description is a free-form description stored in ONES.
	// +optional
	Description string `json:"description,omitempty"`

	// MaxGpusAllowed is the tenant's GPU quota: a positive number, or -1 for
	// no cap. ONES Fabric Manager 4.5 refuses a tenant without one, so the
	// admission webhook requires it on new Tenants.
	// +kubebuilder:validation:XValidation:rule="self == -1 || self > 0",message="maxGpusAllowed must be -1 (unlimited) or a positive number"
	// +optional
	MaxGpusAllowed *int `json:"maxGpusAllowed,omitempty"`

	// Shared marks the tenant as shared. Omit to take the ONES default.
	// +optional
	Shared *bool `json:"shared,omitempty"`

	// DeletionPolicy says what happens to the ONES tenant when this object is
	// deleted. Delete (the default) removes it from ONES; Retain leaves it.
	// +kubebuilder:validation:Enum=Delete;Retain
	// +kubebuilder:default=Delete
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// DeletionPolicy controls whether the ONES object is removed with the
// Kubernetes object.
type DeletionPolicy string

const (
	DeletionPolicyDelete DeletionPolicy = "Delete"
	DeletionPolicyRetain DeletionPolicy = "Retain"
)

// TenantStatus defines the observed state of Tenant.
type TenantStatus struct {
	// ID is the tenant's numeric id in ONES.
	// +optional
	ID int64 `json:"id,omitempty"`

	// ConfigStatus is the device configuration state reported by ONES:
	// Fail, Pass, NotStarted, InProgress, BrownField or Skipped.
	// +optional
	ConfigStatus string `json:"configStatus,omitempty"`

	// +optional
	VniID *int `json:"vniId,omitempty"`
	// +optional
	VlanID *int `json:"vlanId,omitempty"`
	// +optional
	VlanSubnetCPU string `json:"vlanSubnetCPU,omitempty"`
	// +optional
	VlanSubnetStorage string `json:"vlanSubnetStorage,omitempty"`

	// GpusAllocated is the number of GPUs ONES reports as allocated.
	// +optional
	GpusAllocated int `json:"gpusAllocated,omitempty"`

	// AllottedServers lists every server ONES has attached to the tenant,
	// whether or not a GPUAllocation in this cluster attached it.
	// +optional
	AllottedServers []string `json:"allottedServers,omitempty"`

	// IPAM is how ONES assigns addresses to the tenant's servers, as ONES
	// reports it. The operator only reads it.
	// +optional
	IPAM *TenantIPAM `json:"ipam,omitempty"`

	// ObservedGeneration is the spec generation the status reflects.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions: Ready is True once the tenant exists in ONES and its
	// configuration has reached the devices.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// IPAMMode is how a fabric assigns server addresses.
// +kubebuilder:validation:Enum=Off;Static;DHCP
type IPAMMode string

const (
	// IPAMModeOff means ONES assigns no addresses on the fabric.
	IPAMModeOff IPAMMode = "Off"
	// IPAMModeStatic means ONES picks each server's address from the pool.
	IPAMModeStatic IPAMMode = "Static"
	// IPAMModeDHCP means ONES's DHCP server leases addresses from the pool.
	IPAMModeDHCP IPAMMode = "DHCP"
)

// TenantIPAM is the tenant's addressing in ONES.
type TenantIPAM struct {
	// Mode is how the fabric assigns addresses: Off, Static or DHCP. It is
	// a fabric-wide setting, made in ONES.
	// +optional
	Mode IPAMMode `json:"mode,omitempty"`

	// Pool is the range ONES assigns the tenant's server addresses from,
	// part of vlanSubnetCPU.
	// +optional
	Pool string `json:"pool,omitempty"`

	// DHCPPool is the range ONES's DHCP server leases from. Set only in
	// DHCP mode.
	// +optional
	DHCPPool string `json:"dhcpPool,omitempty"`

	// Allocated is how many addresses of the pool ONES has assigned. Set
	// only while the fabric's IPAM is on.
	// +optional
	Allocated *int64 `json:"allocated,omitempty"`

	// Allocatable is how many addresses the pool can assign. Set only while
	// the fabric's IPAM is on.
	// +optional
	Allocatable *int64 `json:"allocatable,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ot
// +kubebuilder:printcolumn:name="Fabric",type=string,JSONPath=`.spec.fabric`
// +kubebuilder:printcolumn:name="Config",type=string,JSONPath=`.status.configStatus`
// +kubebuilder:printcolumn:name="GPUs",type=integer,JSONPath=`.status.gpusAllocated`
// +kubebuilder:printcolumn:name="IPAM",type=string,JSONPath=`.status.ipam.mode`
// +kubebuilder:printcolumn:name="Pool",type=string,JSONPath=`.status.ipam.pool`,priority=1
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Tenant is a ONES Spectrum-X tenant on one fabric.
type Tenant struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec TenantSpec `json:"spec"`

	// +optional
	Status TenantStatus `json:"status,omitzero"`
}

// ONESName returns the tenant's name in ONES.
func (t *Tenant) ONESName() string {
	if t.Spec.TenantName != "" {
		return t.Spec.TenantName
	}
	return t.Name
}

// +kubebuilder:object:root=true

// TenantList contains a list of Tenant.
type TenantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Tenant `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Tenant{}, &TenantList{})
		return nil
	})
}
