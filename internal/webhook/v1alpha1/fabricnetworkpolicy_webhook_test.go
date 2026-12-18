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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

func networkPolicy(namespace, name, fabric string) *onesv1alpha1.FabricNetworkPolicy {
	return &onesv1alpha1.FabricNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: onesv1alpha1.FabricNetworkPolicySpec{
			Fabric:      fabric,
			Source:      onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerTenant, TenantName: "t1"},
			Destination: onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerTenant, TenantName: "t2"},
		},
	}
}

func service(tenant, name string, endpoints ...string) onesv1alpha1.NetworkPolicyPeer {
	return onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerService,
		TenantName: tenant, ServiceName: name, Endpoints: endpoints}
}

var _ = Describe("FabricNetworkPolicy Webhook", func() {
	var validator FabricNetworkPolicyValidator

	BeforeEach(func() {
		validator = FabricNetworkPolicyValidator{Client: k8sClient, Namespaces: testNamespaces}
		ensureNamespace(otherNamespace)
	})

	It("rejects a ONES name ONES would refuse, unless spec.policyName replaces it", func() {
		for _, name := range []string{"twenty-five-characters-xx", "has.a.dot"} {
			Expect(validator.ValidateCreate(ctx, networkPolicy("default", name, "fab9"))).Error().
				To(MatchError(ContainSubstring("set spec.policyName")), name)
		}
		p := networkPolicy("default", "twenty-five-characters-xx", "fab9")
		p.Spec.PolicyName = "short"
		Expect(validator.ValidateCreate(ctx, p)).To(BeNil())
	})

	It("rejects a policy another FabricNetworkPolicy already manages", func() {
		Expect(k8sClient.Create(ctx, networkPolicy("default", "t1-to-t2", "fab9"))).To(Succeed())

		Expect(validator.ValidateCreate(ctx, networkPolicy(otherNamespace, "t1-to-t2", "fab9"))).Error().
			To(MatchError(ContainSubstring("already managed by FabricNetworkPolicy default/t1-to-t2")))
		renamed := networkPolicy("default", "renamed", "fab9")
		renamed.Spec.PolicyName = "t1-to-t2"
		Expect(validator.ValidateCreate(ctx, renamed)).Error().To(MatchError(ContainSubstring("already managed")))
		Expect(validator.ValidateCreate(ctx, networkPolicy("default", "t1-to-t2", "fab10"))).To(BeNil())
	})

	It("has the CRD reject sides and rules ONES would refuse", func() {
		withEndpoints := networkPolicy("default", "tenant-endpoints", "fab9")
		withEndpoints.Spec.Source.Endpoints = []string{"10.0.0.1"}
		noEndpoints := networkPolicy("default", "service-no-endpoints", "fab9")
		noEndpoints.Spec.Destination = service("t2", "db")
		badIP := networkPolicy("default", "bad-ip", "fab9")
		badIP.Spec.Destination = service("t2", "db", "10.0.0.256")
		icmpPort := networkPolicy("default", "icmp-port", "fab9")
		icmpPort.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{{Protocol: onesv1alpha1.NetworkPolicyProtocolICMP, Port: "80"}}
		badPort := networkPolicy("default", "bad-port", "fab9")
		badPort.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "70000"}}
		backwards := networkPolicy("default", "backwards", "fab9")
		backwards.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{
			{Protocol: onesv1alpha1.NetworkPolicyProtocolUDP, Port: "53", SourcePort: "2000-1000"}}
		repeated := networkPolicy("default", "repeated", "fab9")
		repeated.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{
			{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "80"},
			{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "80", Action: onesv1alpha1.NetworkPolicyActionAllow}}

		for _, c := range []struct {
			p   *onesv1alpha1.FabricNetworkPolicy
			msg string
		}{
			{withEndpoints, "a Tenant side takes no serviceName or endpoints"},
			{noEndpoints, "a Service side needs both"},
			{badIP, "spec.destination.endpoints[0]"},
			{icmpPort, "ICMP rules take no port"},
			{badPort, "spec.rules[0].port"},
			{backwards, "a port range must run from the lower port to the higher"},
			{repeated, "rules must not repeat"},
		} {
			Expect(k8sClient.Create(ctx, c.p)).To(MatchError(ContainSubstring(c.msg)), c.p.Name)
		}

		ok := networkPolicy("default", "service-to-service", "fab9")
		ok.Spec.Source = service("t1", "web", "10.10.1.11", "10.10.1.12")
		ok.Spec.Destination = service("t1", "db", "10.10.1.50")
		ok.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{
			{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "5432"},
			{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "8000-8080", SourcePort: "1024-65535"}}
		Expect(k8sClient.Create(ctx, ok)).To(Succeed())
	})
})
