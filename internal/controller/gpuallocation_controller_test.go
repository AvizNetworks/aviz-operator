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
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// vfEth17 is a VF of every server in the fake ONES, by its host interface.
const vfEth17 = "eth17"

var _ = Describe("GPUAllocation controller", func() {
	readyTenant := func(name string) *onesv1alpha1.Tenant {
		t := newTenant(name, "fab2")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		return t
	}

	It("attaches and detaches whole servers, leaving out-of-band servers alone", func() {
		t := readyTenant("gpu-t1")
		fakeAPI.AttachOutOfBand("fab2", "gpu-t1", serverManual)

		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc1", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "gpu-t1",
				Servers:   []onesv1alpha1.GPUServer{{Name: serverH00}, {Name: "h01"}, {Name: serverManual}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		conds := func() []metav1.Condition { return a.Status.Conditions }
		Eventually(readyReason(a, conds), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.Servers("fab2", "gpu-t1")).To(Equal([]string{serverH00, "h01", serverManual}))
		Expect(a.Status.AppliedServers).To(HaveLen(2), "manual-h99 was not attached by us")

		By("dropping h01 and manual-h99 from the spec")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
		a.Spec.Servers = []onesv1alpha1.GPUServer{{Name: serverH00}}
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Eventually(func() []string { return fakeAPI.Servers("fab2", "gpu-t1") }, timeout, interval).
			Should(Equal([]string{serverH00, serverManual}))

		By("deleting the Tenant first: it must wait for the allocation")
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonDeleting))
		Expect(fakeAPI.HasTenant("fab2", "gpu-t1")).To(BeTrue())

		By("deleting the allocation detaches only our server")
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Servers("fab2", "gpu-t1")).To(Equal([]string{serverManual}))

		// ONES refuses to delete a tenant with servers; clear the manual one so the Tenant can go.
		Expect(fakeAPI.UpdateTenantServers(ctx, detach("fab2", "gpu-t1", serverManual))).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasTenant("fab2", "gpu-t1")).To(BeFalse())
	})

	It("attaches servers to a new tenant that ONES has not configured yet", func() {
		// ONES leaves a new tenant NotStarted until servers attach.
		fakeAPI.SetConfigStatus(ones.ConfigStatusNotStarted)
		DeferCleanup(fakeAPI.SetConfigStatus, ones.ConfigStatusPass)

		t := newTenant("gpu-t4", "fab2")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(func() string {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(t), t)).To(Succeed())
			return t.Status.ConfigStatus
		}, timeout, interval).Should(Equal("NotStarted"))

		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc4", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "gpu-t4",
				Servers:   []onesv1alpha1.GPUServer{{Name: serverH00}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.Servers("fab2", "gpu-t4")).To(Equal([]string{serverH00}))
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))

		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("maps and unmaps individual GPUs with scope ParticularGPU", func() {
		t := readyTenant("gpu-t2")
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc2", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "gpu-t2",
				Scope:     onesv1alpha1.AllocationScopeParticularGPU,
				Servers:   []onesv1alpha1.GPUServer{{Name: "h10", GPUs: []string{"G0", "G1", "G2"}}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.GPUs("fab2", "gpu-t2", "h10")).To(Equal([]string{"G0", "G1", "G2"}))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
		a.Spec.Servers[0].GPUs = []string{"G1", "G3"}
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Eventually(func() []string { return fakeAPI.GPUs("fab2", "gpu-t2", "h10") }, timeout, interval).
			Should(Equal([]string{"G1", "G3"}))

		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.GPUs("fab2", "gpu-t2", "h10")).To(BeEmpty())
		Expect(fakeAPI.Servers("fab2", "gpu-t2")).To(BeEmpty())

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("finishes deleting when ONES has already unmapped the GPUs", func() {
		t := readyTenant("gpu-t5")
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc5", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "gpu-t5",
				Scope:     onesv1alpha1.AllocationScopeParticularGPU,
				Servers:   []onesv1alpha1.GPUServer{{Name: "h11", GPUs: []string{"G0", "G1"}}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))

		// An earlier unmap succeeded in ONES but its status update was lost.
		fakeAPI.UnmapOutOfBand("fab2", "gpu-t5", "h11", "G0", "G1")
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Servers("fab2", "gpu-t5")).To(BeEmpty())

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("unmaps the GPUs still mapped when ONES refuses a batch that names an unmapped one", func() {
		t := readyTenant("gpu-t7")
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc7", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "gpu-t7",
				Scope:     onesv1alpha1.AllocationScopeParticularGPU,
				Servers:   []onesv1alpha1.GPUServer{{Name: "h12", GPUs: []string{"G0", "G1"}}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))

		// G0 was unmapped outside the operator; ONES now refuses any unmap naming it.
		fakeAPI.UnmapOutOfBand("fab2", "gpu-t7", "h12", "G0")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
		a.Spec.Servers[0].GPUs = []string{"G2"}
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Eventually(func() []string { return fakeAPI.GPUs("fab2", "gpu-t7", "h12") }, timeout, interval).Should(Equal([]string{"G2"}))

		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("finishes deleting when the status lost the scale unit index", func() {
		t := readyTenant("gpu-t6")
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc6", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "gpu-t6",
				Scope:     onesv1alpha1.AllocationScopeParticularGPU,
				Servers:   []onesv1alpha1.GPUServer{{Name: "h12", GPUs: []string{"G0"}}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
		a.Status.AppliedServers[0].ScaleUnitIndex = ""
		Expect(k8sClient.Status().Update(ctx, a)).To(Succeed())
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Servers("fab2", "gpu-t6")).To(BeEmpty())

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("leaves a server to the allocation that holds it and makes a conflicting one wait", func() {
		t := readyTenant("gpu-t6")
		alloc := func(name string, servers ...string) *onesv1alpha1.GPUAllocation {
			a := &onesv1alpha1.GPUAllocation{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
				Spec:       onesv1alpha1.GPUAllocationSpec{TenantRef: "gpu-t6"},
			}
			for _, s := range servers {
				a.Spec.Servers = append(a.Spec.Servers, onesv1alpha1.GPUServer{Name: s})
			}
			return a
		}
		first := alloc("alloc-c1", "h20")
		Expect(k8sClient.Create(ctx, first)).To(Succeed())
		Eventually(readyReason(first, func() []metav1.Condition { return first.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))

		// The webhook would reject this one; the controller must not act on it either.
		second := alloc("alloc-c2", "h20", "h21")
		Expect(k8sClient.Create(ctx, second)).To(Succeed())
		Eventually(readyReason(second, func() []metav1.Condition { return second.Status.Conditions }), timeout, interval).Should(Equal(reasonServerConflict))
		Expect(second.Status.Conditions[0].Message).To(ContainSubstring("already in GPUAllocation " + testNamespace + "/alloc-c1"))
		Consistently(func() []string { return fakeAPI.Servers("fab2", "gpu-t6") }, "2s", interval).Should(Equal([]string{"h20"}))

		Expect(k8sClient.Delete(ctx, second)).To(Succeed())
		Eventually(gone(second), timeout, interval).Should(BeTrue())
		Expect(k8sClient.Delete(ctx, first)).To(Succeed())
		Eventually(gone(first), timeout, interval).Should(BeTrue())
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("waits for a missing Tenant", func() {
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc3", Namespace: testNamespace},
			Spec:       onesv1alpha1.GPUAllocationSpec{TenantRef: "nope", Servers: []onesv1alpha1.GPUServer{{Name: "h20"}}},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonTenantNotFound))
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
	})

	It("requires gpus on every server with scope ParticularGPU", func() {
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc4", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "x", Scope: onesv1alpha1.AllocationScopeParticularGPU,
				Servers: []onesv1alpha1.GPUServer{{Name: "h30"}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).NotTo(Succeed())
	})

	It("assigns VFs after attaching their server and unassigns them before detaching it", func() {
		t := readyTenant("vf-t1")
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc-vf1", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "vf-t1",
				Servers:   []onesv1alpha1.GPUServer{{Name: "h40", VFs: []string{vfEth17, "eth18"}}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		conds := func() []metav1.Condition { return a.Status.Conditions }
		Eventually(readyReason(a, conds), timeout, interval).Should(Equal(reasonReady))
		Expect(a.Status.Conditions[0].Message).To(ContainSubstring("2 VF(s) assigned"))
		Expect(fakeAPI.VFHolder("fab2", "h40", vfEth17)).To(Equal("vf-t1"))
		Expect(fakeAPI.VFHolder("fab2", "h40", "eth18")).To(Equal("vf-t1"))
		vfs := a.Status.AppliedServers[0].VFs
		Expect(vfs).To(HaveLen(2))
		Expect(vfs[1]).To(MatchFields(IgnoreExtras, Fields{
			"Name": Equal("eth18"), "DPU": Equal("h40-dpu-00"), "Interface": Equal("swp4"),
			"Gateway": Not(BeEmpty()), "VLAN": BeNumerically(">", 0),
		}))

		By("dropping one VF from the spec")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
		a.Spec.Servers[0].VFs = []string{vfEth17}
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Eventually(func() string { return fakeAPI.VFHolder("fab2", "h40", "eth18") }, timeout, interval).Should(BeEmpty())
		Expect(fakeAPI.VFHolder("fab2", "h40", vfEth17)).To(Equal("vf-t1"))

		By("deleting the allocation: the VF goes before its server")
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.VFHolder("fab2", "h40", vfEth17)).To(BeEmpty())
		calls := fakeAPI.Calls()
		unassign := slices.Index(calls, "UnassignVF fab2/h40 swp3")
		detachCall := slices.Index(calls, "UpdateTenantServers fab2/vf-t1 DELETE h40")
		Expect(unassign).To(BeNumerically(">=", 0))
		Expect(detachCall).To(BeNumerically(">", unassign))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("never unassigns a VF that another tenant holds by now", func() {
		t := readyTenant("vf-t3")
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc-vf3", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "vf-t3",
				Servers:   []onesv1alpha1.GPUServer{{Name: "h43", VFs: []string{vfEth17}}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		conds := func() []metav1.Condition { return a.Status.Conditions }
		Eventually(readyReason(a, conds), timeout, interval).Should(Equal(reasonReady))

		By("moving the VF to another tenant outside the operator, then dropping it from the spec")
		fakeAPI.SetVFHolder("fab2", "h43", vfEth17, "intruder")
		DeferCleanup(fakeAPI.SetVFHolder, "fab2", "h43", vfEth17, "")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
		a.Spec.Servers[0].VFs = nil
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Eventually(func() []onesv1alpha1.AppliedVF {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
			return a.Status.AppliedServers[0].VFs
		}, timeout, interval).Should(BeEmpty())
		Expect(fakeAPI.VFHolder("fab2", "h43", vfEth17)).To(Equal("intruder"))
		Expect(fakeAPI.Calls()).NotTo(ContainElement("UnassignVF fab2/h43 swp3"))

		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("does not attach again a server that left the tenant before the allocation is deleted", func() {
		t := readyTenant("gpu-t9")
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "alloc-gone", Namespace: testNamespace},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: "gpu-t9",
				Servers:   []onesv1alpha1.GPUServer{{Name: "h45"}},
			},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		// Each status update above queues another reconcile. Let them finish:
		// one that saw the server gone would rightly attach it again, as the
		// allocation is not being deleted yet.
		Consistently(func() []string { return fakeAPI.Servers("fab2", "gpu-t9") }, "2s", interval).Should(Equal([]string{"h45"}))

		By("detaching the server outside the operator, as a detach that timed out but went through")
		Expect(fakeAPI.UpdateTenantServers(ctx, detach("fab2", "gpu-t9", "h45"))).To(Succeed())
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Servers("fab2", "gpu-t9")).To(BeEmpty())
		attaches := 0
		for _, c := range fakeAPI.Calls() {
			if c == "UpdateTenantServers fab2/gpu-t9 ADD h45" {
				attaches++
			}
		}
		Expect(attaches).To(Equal(1), "attached only when the allocation was created")

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})
})
