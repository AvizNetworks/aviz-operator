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
	"strings"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

const (
	policyFabric  = "fab7"
	npA, npB, npC = "np-a", "np-b", "np-c"
)

func tenantPolicy(name, src, dst string) *onesv1alpha1.FabricNetworkPolicy {
	return &onesv1alpha1.FabricNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: onesv1alpha1.FabricNetworkPolicySpec{
			Fabric:      policyFabric,
			Source:      onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerTenant, TenantName: src},
			Destination: onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerTenant, TenantName: dst},
		},
	}
}

func policyConds(p *onesv1alpha1.FabricNetworkPolicy) func() []metav1.Condition {
	return func() []metav1.Condition { return p.Status.Conditions }
}

// readyCondition returns the policy's Ready condition as last read.
func readyCondition(p *onesv1alpha1.FabricNetworkPolicy) metav1.Condition {
	if c := meta.FindStatusCondition(p.Status.Conditions, conditionReady); c != nil {
		return *c
	}
	return metav1.Condition{}
}

// updatePolicy applies change to the latest copy of p, retrying on conflicts
// with the controller's own writes.
func updatePolicy(p *onesv1alpha1.FabricNetworkPolicy, change func(*onesv1alpha1.FabricNetworkPolicy)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
			return err
		}
		change(p)
		return k8sClient.Update(ctx, p)
	})
}

// deletePolicy deletes a policy and waits until it is gone.
func deletePolicy(p *onesv1alpha1.FabricNetworkPolicy) {
	Expect(k8sClient.Delete(ctx, p)).To(Succeed())
	Eventually(gone(p), timeout, interval).Should(BeTrue())
}

var _ = Describe("FabricNetworkPolicy controller", func() {
	BeforeEach(func() {
		for _, t := range []string{npA, npB, npC} {
			if !fakeAPI.HasTenant(policyFabric, t) {
				fakeAPI.AddTenant(policyFabric, t)
			}
		}
	})

	It("creates the policy with its rules in ONES, reports Ready, and deletes it", func() {
		p := tenantPolicy("a-to-b-db", npA, npB)
		p.Spec.Destination = onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerService,
			TenantName: npB, ServiceName: "db", Endpoints: []string{"10.20.1.21"}}
		p.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{
			{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "5432"},
			{Protocol: onesv1alpha1.NetworkPolicyProtocolICMP, Action: onesv1alpha1.NetworkPolicyActionDeny},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))
		Expect(p.Status.ObservedGeneration).To(Equal(p.Generation))
		Expect(p.Spec.Rules[0].Action).To(Equal(onesv1alpha1.NetworkPolicyActionAllow), "the CRD defaults the action")

		got, ok := fakeAPI.NetworkPolicy(policyFabric, "a-to-b-db")
		Expect(ok).To(BeTrue())
		Expect(got.Source).To(Equal(ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: npA}))
		Expect(got.Destination).To(Equal(ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeService, TenantName: npB,
			ServiceName: "db", Endpoints: []string{"10.20.1.21"}}))
		Expect(got.Rules).To(Equal([]onesclient.NetworkPolicyRule{
			{Protocol: "tcp", Port: "5432", Action: "allow"},
			{Protocol: "icmp", Action: "deny"},
		}))

		deletePolicy(p)
		_, ok = fakeAPI.NetworkPolicy(policyFabric, "a-to-b-db")
		Expect(ok).To(BeFalse())
	})

	It("keeps the ONES policy when deleted with deletionPolicy Retain", func() {
		p := tenantPolicy("c-to-b-kept", npC, npB)
		p.Spec.DeletionPolicy = onesv1alpha1.DeletionPolicyRetain
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		deletePolicy(p)
		_, ok := fakeAPI.NetworkPolicy(policyFabric, "c-to-b-kept")
		Expect(ok).To(BeTrue(), "Retain leaves the ONES policy")
		Expect(fakeAPI.DeleteNetworkPolicy(ctx, policyFabric, "c-to-b-kept")).To(Succeed())
	})

	It("finishes deleting when the ONES policy is already gone", func() {
		fakeAPI.AddTenant(policyFabric, "np-gone")
		p := tenantPolicy("a-to-gone", npA, "np-gone")
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		// Removed in ONES behind the operator's back. With its tenant gone too,
		// the operator cannot create the policy again before the delete.
		Expect(fakeAPI.DeleteNetworkPolicy(ctx, policyFabric, "a-to-gone")).To(Succeed())
		Expect(fakeAPI.DeleteTenant(ctx, policyFabric, "np-gone")).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonTenantNotFound))

		deletePolicy(p)
		deletes := 0
		for _, c := range fakeAPI.Calls() {
			if c == "DeleteNetworkPolicy "+policyFabric+"/a-to-gone" {
				deletes++
			}
		}
		Expect(deletes).To(Equal(1), "only the delete made behind its back; the operator had nothing to delete")
	})

	It("waits for its tenants to exist in ONES", func() {
		p := tenantPolicy("a-to-late", npA, "np-late")
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonTenantNotFound))

		fakeAPI.AddTenant(policyFabric, "np-late")
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))
		deletePolicy(p)
	})

	It("waits for ONES to configure its tenants", func() {
		fakeAPI.SetConfigStatus(ones.ConfigStatusNotStarted)
		fakeAPI.AddTenant(policyFabric, "np-new")
		fakeAPI.SetConfigStatus(ones.ConfigStatusPass)
		p := tenantPolicy("a-to-new", npA, "np-new")
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonTenantNotReady))
		_, ok := fakeAPI.NetworkPolicy(policyFabric, "a-to-new")
		Expect(ok).To(BeFalse(), "nothing is sent to ONES meanwhile")

		fakeAPI.AddTenant(policyFabric, "np-new") // now configured
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))
		deletePolicy(p)
	})

	It("keeps the ONES policy through a rule change until ONES has configured its tenants", func() {
		fakeAPI.AddTenant(policyFabric, "np-d")
		p := tenantPolicy("a-to-d", npA, "np-d")
		p.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "80"}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		fakeAPI.SetConfigStatus(ones.ConfigStatusInProgress)
		fakeAPI.AddTenant(policyFabric, "np-d")
		fakeAPI.SetConfigStatus(ones.ConfigStatusPass)
		Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.Rules[0].Port = "443" })).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonTenantNotReady))
		got, ok := fakeAPI.NetworkPolicy(policyFabric, "a-to-d")
		Expect(ok).To(BeTrue(), "the policy stays while the change waits")
		Expect(got.Rules).To(Equal([]onesclient.NetworkPolicyRule{{Protocol: ones.NetworkPolicyProtocolTCP, Port: "80", Action: ones.NetworkPolicyActionAllow}}))

		fakeAPI.AddTenant(policyFabric, "np-d") // now configured
		Eventually(func() []onesclient.NetworkPolicyRule {
			got, _ := fakeAPI.NetworkPolicy(policyFabric, "a-to-d")
			return got.Rules
		}, timeout, interval).Should(Equal([]onesclient.NetworkPolicyRule{{Protocol: ones.NetworkPolicyProtocolTCP, Port: "443", Action: ones.NetworkPolicyActionAllow}}))
		deletePolicy(p)
	})

	It("deletes its ONES policy when deleted while a change to its tenants waits", func() {
		p := tenantPolicy("a-to-b-moved", npA, npB)
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		fakeAPI.SetConfigStatus(ones.ConfigStatusInProgress)
		fakeAPI.AddTenant(policyFabric, "np-e")
		fakeAPI.SetConfigStatus(ones.ConfigStatusPass)
		Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.Destination.TenantName = "np-e" })).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonTenantNotReady))
		_, ok := fakeAPI.NetworkPolicy(policyFabric, "a-to-b-moved")
		Expect(ok).To(BeTrue(), "the policy stays while the change waits")

		deletePolicy(p)
		_, ok = fakeAPI.NetworkPolicy(policyFabric, "a-to-b-moved")
		Expect(ok).To(BeFalse())
	})

	It("applies a rule change by creating the policy again, and a deletionPolicy change without", func() {
		p := tenantPolicy("a-to-c", npA, npC)
		p.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "80"}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.Rules[0].Port = "443" })).To(Succeed())
		Eventually(func() []onesclient.NetworkPolicyRule {
			got, _ := fakeAPI.NetworkPolicy(policyFabric, "a-to-c")
			return got.Rules
		}, timeout, interval).Should(Equal([]onesclient.NetworkPolicyRule{{Protocol: ones.NetworkPolicyProtocolTCP, Port: "443", Action: ones.NetworkPolicyActionAllow}}))
		Eventually(func() bool {
			_ = k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)
			return p.Status.ObservedGeneration == p.Generation && isTrue(p.Status.Conditions, conditionReady)
		}, timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Calls()).To(ContainElements(
			"DeleteNetworkPolicy "+policyFabric+"/a-to-c", "CreateNetworkPolicy "+policyFabric+"/a-to-c"))

		policyCalls := func() int {
			n := 0
			for _, c := range fakeAPI.Calls() {
				if strings.HasSuffix(c, "NetworkPolicy "+policyFabric+"/a-to-c") {
					n++
				}
			}
			return n
		}
		before := policyCalls()
		for _, dp := range []onesv1alpha1.DeletionPolicy{onesv1alpha1.DeletionPolicyRetain, onesv1alpha1.DeletionPolicyDelete} {
			Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.DeletionPolicy = dp })).To(Succeed())
			Eventually(func() bool {
				_ = k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)
				return p.Status.ObservedGeneration == p.Generation && isTrue(p.Status.Conditions, conditionReady)
			}, timeout, interval).Should(BeTrue())
		}
		Expect(policyCalls()).To(Equal(before))

		deletePolicy(p)
	})

	It("reports rules changed in ONES, and accepts a spec changed to match them", func() {
		fakeAPI.AddTenant(policyFabric, "np-drift")
		p := tenantPolicy("a-to-drift", npA, "np-drift")
		p.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "443"}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		fakeAPI.SetNetworkPolicyRules(policyFabric, "a-to-drift", []onesclient.NetworkPolicyRule{
			{Protocol: ones.NetworkPolicyProtocolTCP, Port: "22", Action: ones.NetworkPolicyActionAllow}})
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonDrifted))
		Expect(readyCondition(p).Message).To(Equal(`the rules of ONES network policy "a-to-drift" differ from the spec; ` +
			"only in ONES: tcp port 22 allow; only in the spec: tcp port 443 allow"))

		calls := len(fakeAPI.Calls())
		Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.Rules[0].Port = "22" })).To(Succeed())
		Eventually(func() bool {
			_ = k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)
			return p.Status.ObservedGeneration == p.Generation && readyCondition(p).Reason == reasonReady
		}, timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Calls()[calls:]).NotTo(ContainElement(HaveSuffix("NetworkPolicy "+policyFabric+"/a-to-drift")),
			"the spec now matches ONES, so the policy is not made again")

		deletePolicy(p)
	})

	It("reports endpoints changed in ONES, and accepts a spec changed to match them", func() {
		fakeAPI.AddTenant(policyFabric, "np-ep")
		p := tenantPolicy("a-to-ep-db", npA, "np-ep")
		p.Spec.Destination = onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerService,
			TenantName: "np-ep", ServiceName: "db", Endpoints: []string{"10.0.0.5"}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		req, _ := fakeAPI.NetworkPolicy(policyFabric, "a-to-ep-db")
		req.Destination.Endpoints = []string{"10.0.0.9/32"}
		fakeAPI.PutNetworkPolicy(policyFabric, req)
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonDrifted))
		Expect(readyCondition(p).Message).To(Equal(`the endpoints of ONES network policy "a-to-ep-db" differ from the spec; ` +
			"destination only in ONES: 10.0.0.9; destination only in the spec: 10.0.0.5"))
		got, _ := fakeAPI.NetworkPolicy(policyFabric, "a-to-ep-db")
		Expect(got.Destination.Endpoints).To(Equal([]string{"10.0.0.9/32"}), "drift is reported, not put back")

		calls := len(fakeAPI.Calls())
		Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.Destination.Endpoints = []string{"10.0.0.9"} })).To(Succeed())
		Eventually(func() bool {
			_ = k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)
			return p.Status.ObservedGeneration == p.Generation && readyCondition(p).Reason == reasonReady
		}, timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Calls()[calls:]).NotTo(ContainElement(HaveSuffix("NetworkPolicy "+policyFabric+"/a-to-ep-db")),
			"the spec now matches ONES (10.0.0.9/32 is 10.0.0.9), so the policy is not made again")

		deletePolicy(p)
	})

	It("reports an adopted policy whose endpoints differ from the spec", func() {
		fakeAPI.AddTenant(policyFabric, "np-ep2")
		fakeAPI.PutNetworkPolicy(policyFabric, onesclient.NetworkPolicyRequest{Name: "adopt-ep",
			Source: ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: npA},
			Destination: ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeService, TenantName: "np-ep2",
				ServiceName: "db", Endpoints: []string{"10.0.0.9"}}})
		p := tenantPolicy("adopt-ep", npA, "np-ep2")
		p.Annotations = map[string]string{adoptAnnotation: annotationTrue}
		p.Spec.Destination = onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerService,
			TenantName: "np-ep2", ServiceName: "db", Endpoints: []string{"10.0.0.5"}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonDrifted))
		Expect(readyCondition(p).Message).To(HaveSuffix("destination only in ONES: 10.0.0.9; destination only in the spec: 10.0.0.5"))

		deletePolicy(p)
		_, ok := fakeAPI.NetworkPolicy(policyFabric, "adopt-ep")
		Expect(ok).To(BeFalse(), "the adopted policy joins the spec's sides, so it is this object's to delete")
	})

	It("never replaces or deletes a policy of its name that another team made in ONES between other tenants", func() {
		fakeAPI.AddTenant(policyFabric, "np-own")
		p := tenantPolicy("taken", npA, "np-own")
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		// In ONES, the policy is deleted and another team makes one of the
		// same name between other tenants.
		fakeAPI.PutNetworkPolicy(policyFabric, onesclient.NetworkPolicyRequest{Name: "taken",
			Source:      ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: "np-x"},
			Destination: ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: "np-y"}})
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonInvalidSpec))
		Expect(readyCondition(p).Message).To(ContainSubstring("joins tenant np-x and tenant np-y"))

		calls := len(fakeAPI.Calls())
		Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) {
			p.Spec.Rules = []onesv1alpha1.NetworkPolicyRule{{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "443"}}
		})).To(Succeed())
		Eventually(func() bool {
			_ = k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)
			c := readyCondition(p)
			return c.ObservedGeneration == p.Generation && c.Reason == reasonInvalidSpec
		}, timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Calls()[calls:]).NotTo(ContainElement(HaveSuffix("NetworkPolicy "+policyFabric+"/taken")),
			"a spec change does not replace another team's policy")

		deletePolicy(p)
		got, ok := fakeAPI.NetworkPolicy(policyFabric, "taken")
		Expect(ok).To(BeTrue(), "deleting the object leaves another team's policy")
		Expect(got.Source.TenantName).To(Equal("np-x"))
		Expect(fakeAPI.DeleteNetworkPolicy(ctx, policyFabric, "taken")).To(Succeed())
	})

	It("rejects changing the fabric or the ONES name", func() {
		p := tenantPolicy("immutable", npA, npB)
		Expect(k8sClient.Create(ctx, p)).To(Succeed())

		Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.Fabric = "fab8" })).
			To(MatchError(ContainSubstring("fabric is immutable")))
		Expect(updatePolicy(p, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.PolicyName = "renamed" })).
			To(MatchError(ContainSubstring("policyName is immutable")))

		deletePolicy(p)
	})

	It("leaves alone a policy it did not create, unless adopted", func() {
		Expect(fakeAPI.CreateNetworkPolicy(ctx, policyFabric, onesclient.NetworkPolicyRequest{Name: "manual",
			Source:      ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: npB},
			Destination: ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: npC}}, "")).To(Succeed())

		p := tenantPolicy("manual", npB, npC)
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonAlreadyExists))
		deletePolicy(p)
		_, ok := fakeAPI.NetworkPolicy(policyFabric, "manual")
		Expect(ok).To(BeTrue(), "the operator did not make it, so must not delete it")

		adopted := tenantPolicy("manual", npB, npC)
		adopted.Annotations = map[string]string{adoptAnnotation: annotationTrue}
		Expect(k8sClient.Create(ctx, adopted)).To(Succeed())
		Eventually(readyReason(adopted, policyConds(adopted)), timeout, interval).Should(Equal(reasonReady))
		deletePolicy(adopted)
		_, ok = fakeAPI.NetworkPolicy(policyFabric, "manual")
		Expect(ok).To(BeFalse())
	})

	It("flags an adopted policy that joins other tenants, and leaves it in ONES when deleted", func() {
		Expect(fakeAPI.CreateNetworkPolicy(ctx, policyFabric, onesclient.NetworkPolicyRequest{Name: "other",
			Source:      ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: npC},
			Destination: ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: npA}}, "")).To(Succeed())
		p := tenantPolicy("other", npC, npB)
		p.Annotations = map[string]string{adoptAnnotation: annotationTrue}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonInvalidSpec))
		Expect(readyCondition(p).Message).To(ContainSubstring("joins tenant np-c and tenant np-a"))

		deletePolicy(p)
		_, ok := fakeAPI.NetworkPolicy(policyFabric, "other")
		Expect(ok).To(BeTrue(), "deletionPolicy Delete removes only a policy that joins the object's own sides")
		Expect(fakeAPI.DeleteNetworkPolicy(ctx, policyFabric, "other")).To(Succeed())
	})

	It("reports ONES refusing a second policy for the same tenants", func() {
		first := tenantPolicy("b-to-a", npB, npA)
		Expect(k8sClient.Create(ctx, first)).To(Succeed())
		Eventually(readyReason(first, policyConds(first)), timeout, interval).Should(Equal(reasonReady))

		second := tenantPolicy("b-to-a-again", npB, npA)
		Expect(k8sClient.Create(ctx, second)).To(Succeed())
		Eventually(readyReason(second, policyConds(second)), timeout, interval).Should(Equal(reasonAlreadyExists))
		Expect(readyCondition(second).Message).To(ContainSubstring("already exists between"))

		deletePolicy(second)
		deletePolicy(first)
	})

	It("holds a Tenant's deletion until the policies naming it are gone", func() {
		t := newTenant("np-owner", policyFabric)
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))

		p := tenantPolicy("owner-to-a", "np-owner", npA)
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, policyConds(p)), timeout, interval).Should(Equal(reasonReady))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonDeleting))
		Expect(fakeAPI.HasTenant(policyFabric, "np-owner")).To(BeTrue())

		deletePolicy(p)
		Eventually(gone(t), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasTenant(policyFabric, "np-owner")).To(BeFalse())
	})
})

var _ = Describe("VPCPeering controller and network policies", func() {
	It("never manages or deletes a peering a network policy made, even when adopted", func() {
		Expect(fakeAPI.CreateVpcPeering(ctx, peeringFabric, "np-made", "t8-fab3-north-south", "t9-fab3-north-south", "")).To(Succeed())
		fakeAPI.SetPeeringOrigin(peeringFabric, "np-made", ones.VPCPeeringOriginNetworkPolicy)
		p := &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Name: "np-made", Namespace: testNamespace,
				Annotations: map[string]string{adoptAnnotation: annotationTrue}},
			Spec: onesv1alpha1.VPCPeeringSpec{Fabric: peeringFabric, VPC: "t8-fab3-north-south", PeerVPC: "t9-fab3-north-south"},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, func() []metav1.Condition { return p.Status.Conditions }), timeout, interval).Should(Equal(reasonAlreadyExists))
		Expect(k8sClient.Delete(ctx, p)).To(Succeed())
		Eventually(gone(p), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasPeering(peeringFabric, "np-made")).To(BeTrue())
	})
})
