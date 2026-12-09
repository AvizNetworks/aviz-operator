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

// GPUNetworkSubnet picks which of the tenant's ONES subnets pods are
// addressed from.
// +kubebuilder:validation:Enum=CPU;Storage
type GPUNetworkSubnet string

const (
	GPUNetworkSubnetCPU     GPUNetworkSubnet = "CPU"
	GPUNetworkSubnetStorage GPUNetworkSubnet = "Storage"
)

// GPUNetworkCNI is the CNI plugin that creates the pod's extra interface.
// +kubebuilder:validation:Enum=macvlan;ipvlan
type GPUNetworkCNI string

const (
	GPUNetworkCNIMacvlan GPUNetworkCNI = "macvlan"
	GPUNetworkCNIIpvlan  GPUNetworkCNI = "ipvlan"
)

// VLANMode says whether pod traffic carries the tenant's ONES VLAN tag.
// +kubebuilder:validation:Enum=Tagged;Untagged
type VLANMode string

const (
	// VLANModeTagged attaches pods to <master>.<vlanId>, the VLAN subinterface
	// for the tenant's ONES VLAN. The subinterface must exist on each node.
	VLANModeTagged VLANMode = "Tagged"
	// VLANModeUntagged attaches pods to master itself, for an access port that
	// the fabric already places in the tenant's VLAN.
	VLANModeUntagged VLANMode = "Untagged"
)

// GPUNetworkIPAM controls how pod addresses are handed out. Addresses come
// from Whereabouts, which allocates cluster-wide, so two nodes never hand out
// the same address.
type GPUNetworkIPAM struct {
	// Range is the CIDR addresses are handed out from. It must lie inside the
	// tenant subnet. Defaults to the whole subnet.
	// +optional
	Range string `json:"range,omitempty"`

	// Exclude lists CIDRs that are never handed out. Defaults to the subnet's
	// first address, which is normally the gateway.
	// +listType=set
	// +optional
	Exclude []string `json:"exclude,omitempty"`

	// Gateway is the pod's gateway on this network. Omit it, the default, so
	// pods reach only the subnet itself and keep eth0 as their default route.
	// +optional
	Gateway string `json:"gateway,omitempty"`
}

// GPUNetworkSpec describes a pod network on a Tenant's ONES fabric segment.
type GPUNetworkSpec struct {
	// TenantRef is the name of a Tenant in the same namespace. Its VLAN and
	// subnet, as ONES reports them, define this network.
	// +kubebuilder:validation:MinLength=1
	TenantRef string `json:"tenantRef"`

	// Subnet picks the tenant subnet pods are addressed from.
	// +kubebuilder:default=CPU
	// +optional
	Subnet GPUNetworkSubnet `json:"subnet,omitempty"`

	// CNI is the plugin that creates the pod interface.
	// +kubebuilder:default=macvlan
	// +optional
	CNI GPUNetworkCNI `json:"cni,omitempty"`

	// Master is the node's parent interface toward the fabric, for example
	// ens34. It must have the same name on every node that runs these pods.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]{1,15}$`
	Master string `json:"master"`

	// VLANMode says whether pods attach to the tenant's VLAN subinterface
	// (Tagged, the default) or to master itself (Untagged).
	// +kubebuilder:default=Tagged
	// +optional
	VLANMode VLANMode `json:"vlanMode,omitempty"`

	// MTU of the pod interface. Omit to inherit the parent interface's MTU.
	// +kubebuilder:validation:Minimum=576
	// +kubebuilder:validation:Maximum=9216
	// +optional
	MTU *int `json:"mtu,omitempty"`

	// IPAM controls pod addressing.
	// +optional
	IPAM GPUNetworkIPAM `json:"ipam,omitempty"`

	// NetworkName is the name of the NetworkAttachmentDefinition the operator
	// writes, which pods name in their k8s.v1.cni.cncf.io/networks
	// annotation. Defaults to metadata.name.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	// +optional
	NetworkName string `json:"networkName,omitempty"`
}

// GPUNetworkStatus reports the network the operator rendered.
type GPUNetworkStatus struct {
	// NetworkAttachmentDefinition is the name of the Multus network the
	// operator wrote in this namespace.
	// +optional
	NetworkAttachmentDefinition string `json:"networkAttachmentDefinition,omitempty"`

	// Master is the interface pods attach to, for example ens34.106.
	// +optional
	Master string `json:"master,omitempty"`

	// VlanID is the tenant's ONES VLAN.
	// +optional
	VlanID *int `json:"vlanId,omitempty"`

	// Subnet is the tenant subnet the network uses.
	// +optional
	Subnet string `json:"subnet,omitempty"`

	// Range is the CIDR pod addresses are handed out from.
	// +optional
	Range string `json:"range,omitempty"`

	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions: Ready is True once the NetworkAttachmentDefinition matches
	// the tenant's current ONES VLAN and subnet.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ogn
// +kubebuilder:printcolumn:name="Tenant",type=string,JSONPath=`.spec.tenantRef`
// +kubebuilder:printcolumn:name="Network",type=string,JSONPath=`.status.networkAttachmentDefinition`
// +kubebuilder:printcolumn:name="Master",type=string,JSONPath=`.status.master`
// +kubebuilder:printcolumn:name="Range",type=string,JSONPath=`.status.range`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// GPUNetwork gives pods a second interface on a Tenant's fabric segment. The
// operator turns the Tenant's ONES VLAN and subnet into a Multus
// NetworkAttachmentDefinition once ONES reports the tenant configured.
type GPUNetwork struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec GPUNetworkSpec `json:"spec"`

	// +optional
	Status GPUNetworkStatus `json:"status,omitzero"`
}

// NADName is the NetworkAttachmentDefinition name: spec.networkName, or
// metadata.name when that is empty.
func (g *GPUNetwork) NADName() string {
	if g.Spec.NetworkName != "" {
		return g.Spec.NetworkName
	}
	return g.Name
}

// +kubebuilder:object:root=true

// GPUNetworkList contains a list of GPUNetwork.
type GPUNetworkList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []GPUNetwork `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &GPUNetwork{}, &GPUNetworkList{})
		return nil
	})
}
