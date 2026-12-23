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
	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

func detach(fabric, tenant, server string) ones.UpdateTenantServersRequest {
	return ones.UpdateTenantServersRequest{
		FabricName: fabric, TenantName: tenant, Action: ones.GpuActionDelete,
		Servers: []ones.GpuServerInfo{{ServerName: server}},
	}
}

const (
	peeringFabric  = "fab3"
	peeringStorage = "fab3-Storage"
)

var _ = Describe("VPCPeering controller", func() {
	It("creates the peering in ONES, reports Ready, and deletes it", func() {
		p := &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Name: "t1-storage", Namespace: testNamespace},
			Spec: onesv1alpha1.VPCPeeringSpec{
				Fabric: peeringFabric, VPC: "tenant1-fab3-north-south", PeerVPC: peeringStorage,
			},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, func() []metav1.Condition { return p.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.HasPeering("fab3", "t1-storage")).To(BeTrue())
		Expect(p.Status.Origin).To(Equal("API"))

		Expect(k8sClient.Delete(ctx, p)).To(Succeed())
		Eventually(gone(p), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasPeering("fab3", "t1-storage")).To(BeFalse())
	})

	It("recreates a peering deleted in ONES", func() {
		p := &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Name: "lost", Namespace: testNamespace},
			Spec:       onesv1alpha1.VPCPeeringSpec{Fabric: peeringFabric, VPC: "t8-fab3-north-south", PeerVPC: peeringStorage},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, func() []metav1.Condition { return p.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))

		Expect(fakeAPI.DeleteVpcPeering(ctx, peeringFabric, "lost", "t8-fab3-north-south", peeringStorage)).To(Succeed())
		Eventually(func() bool { return fakeAPI.HasPeering(peeringFabric, "lost") }, timeout, interval).Should(BeTrue())

		Expect(k8sClient.Delete(ctx, p)).To(Succeed())
		Eventually(gone(p), timeout, interval).Should(BeTrue())
	})

	It("deletes a peering that ONES refused to create", func() {
		// ONES answers 400, not 404, when asked to delete a peering with a VPC
		// it does not know, so the operator must not ask.
		p := &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Name: "typo", Namespace: testNamespace},
			Spec:       onesv1alpha1.VPCPeeringSpec{Fabric: peeringFabric, VPC: "tenant1-fab3-north-south", PeerVPC: "no-such-vpc"},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, func() []metav1.Condition { return p.Status.Conditions }), timeout, interval).Should(Equal(reasonInvalidSpec))
		Expect(k8sClient.Delete(ctx, p)).To(Succeed())
		Eventually(gone(p), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasPeering(peeringFabric, "typo")).To(BeFalse())
	})

	It("deletes an adopted peering with the VPC names ONES reports", func() {
		// An adopted peering can join other VPCs than the spec names; the
		// fake, like ONES, refuses a delete that names another pair.
		Expect(fakeAPI.CreateVpcPeering(ctx, peeringFabric, "renamed", "t2-fab3-north-south", "fab3-Storage-VPC", "")).To(Succeed())
		p := &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Name: "renamed", Namespace: testNamespace,
				Annotations: map[string]string{adoptAnnotation: annotationTrue}},
			Spec: onesv1alpha1.VPCPeeringSpec{Fabric: peeringFabric, VPC: "t2-fab3-north-south", PeerVPC: peeringStorage},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, func() []metav1.Condition { return p.Status.Conditions }), timeout, interval).Should(Equal(reasonInvalidSpec))
		Expect(k8sClient.Delete(ctx, p)).To(Succeed())
		Eventually(gone(p), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasPeering(peeringFabric, "renamed")).To(BeFalse())
	})

	It("flags a pre-existing peering that joins different VPCs, even when adopted", func() {
		Expect(fakeAPI.CreateVpcPeering(ctx, "fab3", "other", "a", "b", "")).To(Succeed())
		p := &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: testNamespace,
				Annotations: map[string]string{adoptAnnotation: annotationTrue}},
			Spec: onesv1alpha1.VPCPeeringSpec{Fabric: peeringFabric, VPC: "a", PeerVPC: "c",
				DeletionPolicy: onesv1alpha1.DeletionPolicyRetain},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, func() []metav1.Condition { return p.Status.Conditions }), timeout, interval).Should(Equal(reasonInvalidSpec))
		Expect(k8sClient.Delete(ctx, p)).To(Succeed())
		Eventually(gone(p), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasPeering("fab3", "other")).To(BeTrue())
	})

	It("leaves alone a peering that joins different VPCs when deleting, even with deletionPolicy Delete", func() {
		Expect(fakeAPI.CreateVpcPeering(ctx, peeringFabric, "foreign", "t5-fab3-north-south", "t6-fab3-north-south", "")).To(Succeed())
		p := &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Name: "foreign", Namespace: testNamespace,
				Annotations: map[string]string{adoptAnnotation: annotationTrue}},
			Spec: onesv1alpha1.VPCPeeringSpec{Fabric: peeringFabric, VPC: "t5-fab3-north-south", PeerVPC: "t7-fab3-north-south"},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		Eventually(readyReason(p, func() []metav1.Condition { return p.Status.Conditions }), timeout, interval).Should(Equal(reasonInvalidSpec))
		Expect(k8sClient.Delete(ctx, p)).To(Succeed())
		Eventually(gone(p), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasPeering(peeringFabric, "foreign")).To(BeTrue(), "the peering joins t6, not t7: it is not ours to delete")
	})
})
