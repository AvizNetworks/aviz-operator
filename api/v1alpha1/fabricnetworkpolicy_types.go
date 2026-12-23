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

// FabricNetworkPolicySpec defines a ONES network policy: which source may
// reach which destination on a fabric, and over what traffic.
//
// ONES can only add to a policy, not replace it, so the operator applies a
// change to the source, destination or rules by deleting the ONES policy and
// creating it again. Traffic the policy allows is cut while that happens.
//
// +kubebuilder:validation:XValidation:rule="self.fabric == oldSelf.fabric",message="fabric is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.policyName) == has(oldSelf.policyName) && (!has(self.policyName) || self.policyName == oldSelf.policyName)",message="policyName is immutable"
type FabricNetworkPolicySpec struct {
	// Fabric is the ONES fabric the policy applies on.
	// +kubebuilder:validation:MinLength=1
	Fabric string `json:"fabric"`

	// PolicyName is the policy's name in ONES, at most 24 characters.
	// Defaults to metadata.name.
	// +kubebuilder:validation:MaxLength=24
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9_-]*$`
	// +optional
	PolicyName string `json:"policyName,omitempty"`

	// Source is the side the traffic comes from.
	Source NetworkPolicyPeer `json:"source"`

	// Destination is the side the traffic goes to.
	Destination NetworkPolicyPeer `json:"destination"`

	// Rules limit the traffic the policy allows or denies. Without rules the
	// policy allows all traffic from source to destination. ONES refuses a
	// rule that repeats another.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:rule="self.all(r, self.exists_one(o, o == r))",message="rules must not repeat"
	// +listType=atomic
	// +optional
	Rules []NetworkPolicyRule `json:"rules,omitempty"`

	// DeletionPolicy says what happens to the ONES policy when this object is
	// deleted. Delete (the default) removes it; Retain leaves it.
	// +kubebuilder:validation:Enum=Delete;Retain
	// +kubebuilder:default=Delete
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// NetworkPolicyPeerType says what one side of a policy is.
// +kubebuilder:validation:Enum=Tenant;Service
type NetworkPolicyPeerType string

const (
	// NetworkPolicyPeerTenant is every workload in a tenant.
	NetworkPolicyPeerTenant NetworkPolicyPeerType = "Tenant"
	// NetworkPolicyPeerService is a named set of endpoints in a tenant.
	NetworkPolicyPeerService NetworkPolicyPeerType = "Service"
)

// NetworkPolicyPeer is one side of a policy: a whole tenant, or a service, a
// named set of endpoints in a tenant.
//
// +kubebuilder:validation:XValidation:rule="self.type == 'Tenant' ? !has(self.serviceName) && !has(self.endpoints) : has(self.serviceName) && has(self.endpoints)",message="a Tenant side takes no serviceName or endpoints; a Service side needs both"
type NetworkPolicyPeer struct {
	// Type is Tenant or Service.
	Type NetworkPolicyPeerType `json:"type"`

	// TenantName is the tenant's name in ONES.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	TenantName string `json:"tenantName"`

	// ServiceName names the service. Required when type is Service.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +optional
	ServiceName string `json:"serviceName,omitempty"`

	// Endpoints are the service's IPv4 addresses. Required when type is
	// Service.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:Pattern=`^((25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])$`
	// +listType=set
	// +optional
	Endpoints []string `json:"endpoints,omitempty"`
}

// NetworkPolicyProtocol is the IP protocol a rule matches.
// +kubebuilder:validation:Enum=TCP;UDP;ICMP
type NetworkPolicyProtocol string

const (
	NetworkPolicyProtocolTCP  NetworkPolicyProtocol = "TCP"
	NetworkPolicyProtocolUDP  NetworkPolicyProtocol = "UDP"
	NetworkPolicyProtocolICMP NetworkPolicyProtocol = "ICMP"
)

// NetworkPolicyAction says whether a rule allows or denies its traffic.
// +kubebuilder:validation:Enum=Allow;Deny
type NetworkPolicyAction string

const (
	NetworkPolicyActionAllow NetworkPolicyAction = "Allow"
	NetworkPolicyActionDeny  NetworkPolicyAction = "Deny"
)

// PortRange is a port, such as "443", or a range from the lower port to the
// higher, such as "8000-8080".
// +kubebuilder:validation:MaxLength=11
// +kubebuilder:validation:Pattern=`^([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])(-([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?$`
// +kubebuilder:validation:XValidation:rule="!self.contains('-') || int(self.split('-')[0]) <= int(self.split('-')[1])",message="a port range must run from the lower port to the higher"
type PortRange string

// NetworkPolicyRule matches traffic by protocol and port, and allows or denies
// it.
//
// +kubebuilder:validation:XValidation:rule="self.protocol != 'ICMP' || (!has(self.port) && !has(self.sourcePort))",message="ICMP rules take no port or sourcePort"
type NetworkPolicyRule struct {
	// Protocol is TCP, UDP or ICMP.
	Protocol NetworkPolicyProtocol `json:"protocol"`

	// Port is the destination port or range. Omit to match every port.
	// +optional
	Port PortRange `json:"port,omitempty"`

	// SourcePort is the source port or range.
	// +optional
	SourcePort PortRange `json:"sourcePort,omitempty"`

	// Action is Allow (the default) or Deny.
	// +kubebuilder:default=Allow
	// +optional
	Action NetworkPolicyAction `json:"action,omitempty"`
}

// FabricNetworkPolicyStatus defines the observed state of FabricNetworkPolicy.
type FabricNetworkPolicyStatus struct {
	// ObservedGeneration is the generation last reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// SpecHash fingerprints the source, destination and rules the ONES
	// policy was made from. Only a change to them re-creates the policy.
	// +optional
	SpecHash string `json:"specHash,omitempty"`

	// AppliedSides are the source and destination of the ONES policy the
	// operator last created or accepted. Deleting the object deletes the ONES
	// policy only if it joins these or the spec's sides, so a policy of the
	// same name that joins other tenants is left alone.
	// +optional
	AppliedSides string `json:"appliedSides,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=onp
// +kubebuilder:printcolumn:name="Fabric",type=string,JSONPath=`.spec.fabric`
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.source.tenantName`
// +kubebuilder:printcolumn:name="Destination",type=string,JSONPath=`.spec.destination.tenantName`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// FabricNetworkPolicy allows or denies traffic between tenants or services on
// a ONES fabric. It is a ONES network policy, enforced by the fabric's
// switches and DPUs, not a Kubernetes NetworkPolicy.
type FabricNetworkPolicy struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec FabricNetworkPolicySpec `json:"spec"`

	// +optional
	Status FabricNetworkPolicyStatus `json:"status,omitzero"`
}

// ONESName returns the policy's name in ONES.
func (p *FabricNetworkPolicy) ONESName() string {
	if p.Spec.PolicyName != "" {
		return p.Spec.PolicyName
	}
	return p.Name
}

// +kubebuilder:object:root=true

// FabricNetworkPolicyList contains a list of FabricNetworkPolicy.
type FabricNetworkPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []FabricNetworkPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &FabricNetworkPolicy{}, &FabricNetworkPolicyList{})
		return nil
	})
}
