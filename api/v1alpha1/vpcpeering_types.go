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

// VPCPeeringSpec defines a route leak between two VPCs on a fabric. ONES has
// no update call for a peering, so the spec is immutable.
//
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="VPCPeering spec is immutable; delete and recreate it to change it"
// +kubebuilder:validation:XValidation:rule="self.vpc != self.peerVpc",message="vpc and peerVpc must be different VPCs"
type VPCPeeringSpec struct {
	// Fabric is the ONES fabric both VPCs live on.
	// +kubebuilder:validation:MinLength=1
	Fabric string `json:"fabric"`

	// PeeringName is the peering's name in ONES. Defaults to metadata.name.
	// +optional
	PeeringName string `json:"peeringName,omitempty"`

	// VPC is the first VPC, for example tenant1-Fab101-north-south.
	// +kubebuilder:validation:MinLength=1
	VPC string `json:"vpc"`

	// PeerVPC is the second VPC, for example Fab101-Storage-VPC.
	// +kubebuilder:validation:MinLength=1
	PeerVPC string `json:"peerVpc"`

	// DeletionPolicy says what happens to the ONES peering when this object
	// is deleted. Delete (the default) removes it; Retain leaves it.
	// +kubebuilder:validation:Enum=Delete;Retain
	// +kubebuilder:default=Delete
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// VPCPeeringStatus defines the observed state of VPCPeering.
type VPCPeeringStatus struct {
	// Origin is how ONES says the peering was created.
	// +optional
	Origin string `json:"origin,omitempty"`

	// CreatedAt is when ONES recorded the peering, as ONES reports it.
	// +optional
	CreatedAt string `json:"createdAt,omitempty"`

	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ovp
// +kubebuilder:printcolumn:name="Fabric",type=string,JSONPath=`.spec.fabric`
// +kubebuilder:printcolumn:name="VPC",type=string,JSONPath=`.spec.vpc`
// +kubebuilder:printcolumn:name="Peer",type=string,JSONPath=`.spec.peerVpc`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// VPCPeering leaks routes between two VPCs on a ONES fabric.
type VPCPeering struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec VPCPeeringSpec `json:"spec"`

	// +optional
	Status VPCPeeringStatus `json:"status,omitzero"`
}

// ONESName returns the peering's name in ONES.
func (p *VPCPeering) ONESName() string {
	if p.Spec.PeeringName != "" {
		return p.Spec.PeeringName
	}
	return p.Name
}

// +kubebuilder:object:root=true

// VPCPeeringList contains a list of VPCPeering.
type VPCPeeringList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []VPCPeering `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &VPCPeering{}, &VPCPeeringList{})
		return nil
	})
}
