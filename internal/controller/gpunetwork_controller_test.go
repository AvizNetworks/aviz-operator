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
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

const gnFabric = "fab-gn"

func newGPUNetwork(name, tenant string) *onesv1alpha1.GPUNetwork {
	return &onesv1alpha1.GPUNetwork{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec:       onesv1alpha1.GPUNetworkSpec{TenantRef: tenant, Master: testMaster},
	}
}

func gnReason(gn *onesv1alpha1.GPUNetwork) func() string {
	return readyReason(gn, func() []metav1.Condition { return gn.Status.Conditions })
}

// nadConfig returns the NetworkAttachmentDefinition's spec.config, or "" if
// it does not exist.
func nadConfig(name string) func() string {
	return func() string {
		nad := newNAD(testNamespace, name)
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(nad), nad); err != nil {
			return ""
		}
		c, _, _ := unstructured.NestedString(nad.Object, "spec", "config")
		return c
	}
}

var _ = Describe("GPUNetwork controller", func() {
	It("waits for its Tenant, writes the network from the tenant's ONES VLAN and subnet, and removes it with the tenant", func() {
		gn := newGPUNetwork("gn-wait", "gn-tenant-a")
		Expect(k8sClient.Create(ctx, gn)).To(Succeed())
		Eventually(gnReason(gn), timeout, interval).Should(Equal(reasonTenantNotFound))
		Expect(nadConfig("gn-wait")()).To(BeEmpty())

		tenant := newTenant("gn-tenant-a", gnFabric)
		Expect(k8sClient.Create(ctx, tenant)).To(Succeed())
		Eventually(gnReason(gn), timeout, interval).Should(Equal(reasonReady))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tenant), tenant)).To(Succeed())
		vlan, subnet := *tenant.Status.VlanID, tenant.Status.VlanSubnetCPU
		master := fmt.Sprintf("ens34.%d", vlan)
		Expect(gn.Status.NetworkAttachmentDefinition).To(Equal("gn-wait"))
		Expect(gn.Status.Master).To(Equal(master))
		Expect(gn.Status.Range).To(Equal(subnet))
		Expect(*gn.Status.VlanID).To(Equal(vlan))

		cfg := nadConfig("gn-wait")()
		Expect(cfg).To(ContainSubstring(`"master":"` + master + `"`))
		Expect(cfg).To(ContainSubstring(`"range":"` + subnet + `"`))
		Expect(cfg).To(ContainSubstring(`"type":"whereabouts"`))

		nad := newNAD(testNamespace, "gn-wait")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(nad), nad)).To(Succeed())
		Expect(metav1IsControlledBy(nad, gn)).To(BeTrue())
		Expect(nad.GetLabels()).To(HaveKeyWithValue(tenantLabel, "gn-tenant-a"))

		By("deleting the tenant removes the network so new pods cannot attach")
		Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())
		Eventually(gone(tenant), timeout, interval).Should(BeTrue())
		Eventually(gnReason(gn), timeout, interval).Should(Equal(reasonTenantNotFound))
		Eventually(nadConfig("gn-wait"), timeout, interval).Should(BeEmpty())
		Expect(k8sClient.Delete(ctx, gn)).To(Succeed())
	})

	It("restores a network that someone edited by hand", func() {
		tenant := newTenant("gn-tenant-b", gnFabric)
		Expect(k8sClient.Create(ctx, tenant)).To(Succeed())
		gn := newGPUNetwork("gn-drift", "gn-tenant-b")
		gn.Spec.NetworkName = "gold-backend"
		Expect(k8sClient.Create(ctx, gn)).To(Succeed())
		Eventually(gnReason(gn), timeout, interval).Should(Equal(reasonReady))
		want := nadConfig("gold-backend")()
		Expect(want).To(ContainSubstring(`"name":"gold-backend"`))

		nad := newNAD(testNamespace, "gold-backend")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(nad), nad)).To(Succeed())
		Expect(unstructured.SetNestedField(nad.Object, `{"type":"bridge"}`, "spec", "config")).To(Succeed())
		Expect(k8sClient.Update(ctx, nad)).To(Succeed())
		Eventually(nadConfig("gold-backend"), timeout, interval).Should(Equal(want))

		Expect(k8sClient.Delete(ctx, gn)).To(Succeed())
		Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())
	})

	It("refuses to take over a network it did not write", func() {
		tenant := newTenant("gn-tenant-c", gnFabric)
		Expect(k8sClient.Create(ctx, tenant)).To(Succeed())
		manual := newNAD(testNamespace, "hand-made")
		Expect(unstructured.SetNestedField(manual.Object, `{"type":"macvlan"}`, "spec", "config")).To(Succeed())
		Expect(k8sClient.Create(ctx, manual)).To(Succeed())

		gn := newGPUNetwork("gn-conflict", "gn-tenant-c")
		gn.Spec.NetworkName = "hand-made"
		Expect(k8sClient.Create(ctx, gn)).To(Succeed())
		Eventually(gnReason(gn), timeout, interval).Should(Equal(reasonConflict))
		Expect(nadConfig("hand-made")()).To(Equal(`{"type":"macvlan"}`))

		Expect(k8sClient.Delete(ctx, gn)).To(Succeed())
		Expect(k8sClient.Delete(ctx, manual)).To(Succeed())
		Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())
	})

	It("reports a range outside the tenant subnet as InvalidSpec", func() {
		tenant := newTenant("gn-tenant-d", gnFabric)
		Expect(k8sClient.Create(ctx, tenant)).To(Succeed())
		gn := newGPUNetwork("gn-bad-range", "gn-tenant-d")
		gn.Spec.IPAM.Range = "172.16.0.0/24"
		Expect(k8sClient.Create(ctx, gn)).To(Succeed())
		Eventually(gnReason(gn), timeout, interval).Should(Equal(reasonInvalidSpec))
		Expect(nadConfig("gn-bad-range")()).To(BeEmpty())

		Expect(k8sClient.Delete(ctx, gn)).To(Succeed())
		Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())
	})
})
