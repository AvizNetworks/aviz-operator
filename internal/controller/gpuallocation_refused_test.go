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
	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones_gfx"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

var _ = Describe("GPUAllocation that ONES refuses", func() {
	const fabric = "fab-refused"

	// start makes a Ready tenant and an allocation on it, both deleted after
	// the spec, which also checks that the allocation can always be deleted.
	start := func(tenant string, scope onesv1alpha1.AllocationScope, servers ...onesv1alpha1.GPUServer) *onesv1alpha1.GPUAllocation {
		t := newTenant(tenant, fabric)
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		a := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: tenant + "-alloc", Namespace: testNamespace},
			Spec:       onesv1alpha1.GPUAllocationSpec{TenantRef: tenant, Scope: scope, Servers: servers},
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, a))).To(Succeed())
			Eventually(gone(a), timeout, interval).Should(BeTrue())
			Expect(fakeAPI.Servers(fabric, tenant)).To(BeEmpty())
			Expect(k8sClient.Delete(ctx, t)).To(Succeed())
			Eventually(gone(t), timeout, interval).Should(BeTrue())
		})
		return a
	}
	ready := func(a *onesv1alpha1.GPUAllocation) func() string {
		return readyReason(a, func() []metav1.Condition { return a.Status.Conditions })
	}

	It("is not Ready while another tenant holds a server, and attaches the other servers", func() {
		fakeAPI.SetServerHolder(fabric, "r1", "blue")
		DeferCleanup(fakeAPI.SetServerHolder, fabric, "r1", "")
		a := start("ref-t1", "", onesv1alpha1.GPUServer{Name: "r1", VFs: []string{vfEth17}}, onesv1alpha1.GPUServer{Name: "r2"})

		Eventually(ready(a), timeout, interval).Should(Equal(reasonONESError))
		Expect(a.Status.Conditions[0].Status).To(Equal(metav1.ConditionFalse))
		Expect(a.Status.Conditions[0].Message).To(And(
			ContainSubstring("ONES refused to attach server r1"), ContainSubstring("already allocated to tenant 'blue'")))
		Consistently(ready(a), "2s", interval).Should(Equal(reasonONESError))
		Expect(fakeAPI.Servers(fabric, "ref-t1")).To(Equal([]string{"r2"}))
		Expect(fakeAPI.VFHolder(fabric, "r1", vfEth17)).To(BeEmpty())

		By("freeing the server: the operator attaches it by itself")
		fakeAPI.SetServerHolder(fabric, "r1", "")
		Eventually(ready(a), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.Servers(fabric, "ref-t1")).To(Equal([]string{"r1", "r2"}))
		Expect(fakeAPI.VFHolder(fabric, "r1", vfEth17)).To(Equal("ref-t1"))
	})

	It("deletes a per-GPU allocation whose server was never attached", func() {
		fakeAPI.SetServerHolder(fabric, "r3", "blue")
		DeferCleanup(fakeAPI.SetServerHolder, fabric, "r3", "")
		a := start("ref-t2", onesv1alpha1.AllocationScopeParticularGPU, onesv1alpha1.GPUServer{Name: "r3", GPUs: []string{"G0"}})
		Eventually(ready(a), timeout, interval).Should(Equal(reasonONESError))

		// As recorded by operator v0.1.0, which took the refusal for success.
		Eventually(func() error {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a); err != nil {
				return err
			}
			a.Status.AppliedServers = []onesv1alpha1.AppliedServer{{Name: "r3", ScaleUnitIndex: "0", GPUs: []string{"G0"}}}
			return k8sClient.Status().Update(ctx, a)
		}, timeout, interval).Should(Succeed())
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
	})

	DescribeTable("is not Ready while ONES does not map its GPUs, and maps them later",
		func(tenant, server string, mapErr error, message string) {
			fakeAPI.SetMapGPUsError(server, mapErr)
			DeferCleanup(func() { fakeAPI.SetMapGPUsError(server, nil) })
			a := start(tenant, onesv1alpha1.AllocationScopeParticularGPU,
				onesv1alpha1.GPUServer{Name: server, GPUs: []string{"G0", "G1"}})

			Eventually(ready(a), timeout, interval).Should(Equal(reasonONESError))
			Expect(a.Status.Conditions[0].Message).To(ContainSubstring(message))
			Consistently(ready(a), "2s", interval).Should(Equal(reasonONESError))

			fakeAPI.SetMapGPUsError(server, nil)
			Eventually(ready(a), timeout, interval).Should(Equal(reasonReady))
			Expect(fakeAPI.GPUs(fabric, tenant, server)).To(Equal([]string{"G0", "G1"}))
		},
		Entry("refused with 409", "ref-t3", "r4",
			&ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: "GPUs are held"}},
			"ONES refused to map GPUs [G0 G1] on r4"),
		Entry("failed with 500", "ref-t4", "r5",
			&ones_gfx.APIError{StatusCode: 500, Message: "An unexpected error occurred while recording GPU mapping."},
			"recording GPU mapping"),
	)

	gpuErr := func(status int, msg string) error {
		if status == 409 {
			return &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: msg}}
		}
		return &ones_gfx.APIError{StatusCode: status, Message: msg}
	}
	perGPU := onesv1alpha1.AllocationScopeParticularGPU

	It("maps the other servers' GPUs and assigns VFs while one GPU is refused", func() {
		fakeAPI.SetMapGPUsError("r6", gpuErr(409, "GPUs are held"))
		DeferCleanup(func() { fakeAPI.SetMapGPUsError("r6", nil) })
		a := start("ref-t5", perGPU, onesv1alpha1.GPUServer{Name: "r6", GPUs: []string{"G0"}},
			onesv1alpha1.GPUServer{Name: "r7", GPUs: []string{"G0"}, VFs: []string{vfEth17}})
		Eventually(ready(a), timeout, interval).Should(Equal(reasonONESError))
		Eventually(func() string { return fakeAPI.VFHolder(fabric, "r7", vfEth17) }, timeout, interval).Should(Equal("ref-t5"))
		Expect(fakeAPI.GPUs(fabric, "ref-t5", "r7")).To(Equal([]string{"G0"}))
	})

	It("reports a refusal as such when the spec also has a mistake, so that it is tried again soon", func() {
		fakeAPI.SetServerHolder(fabric, "r8", "blue")
		DeferCleanup(fakeAPI.SetServerHolder, fabric, "r8", "")
		a := start("ref-t6", "", onesv1alpha1.GPUServer{Name: "r8"}, onesv1alpha1.GPUServer{Name: "r9", VFs: []string{"eth99"}})
		Eventually(ready(a), timeout, interval).Should(Equal(reasonONESError))
		Expect(a.Status.Conditions[0].Message).To(And(
			ContainSubstring("ONES refused to attach server r8"), ContainSubstring("no VF with host interface eth99")))

		fakeAPI.SetServerHolder(fabric, "r8", "")
		Eventually(ready(a), timeout, interval).Should(Equal(reasonInvalidSpec))
		Expect(fakeAPI.Servers(fabric, "ref-t6")).To(Equal([]string{"r8", "r9"}))
	})

	It("maps the GPUs once a wrong scale unit index is corrected", func() {
		a := start("ref-t7", perGPU, onesv1alpha1.GPUServer{Name: "r10", ScaleUnitIndex: "1", GPUs: []string{"G0"}})
		Eventually(ready(a), timeout, interval).Should(Equal(reasonInvalidSpec))
		Eventually(func() error {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a); err != nil {
				return err
			}
			a.Spec.Servers[0].ScaleUnitIndex = "0"
			return k8sClient.Update(ctx, a)
		}, timeout, interval).Should(Succeed())
		Eventually(ready(a), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.GPUs(fabric, "ref-t7", "r10")).To(Equal([]string{"G0"}))
		Expect(a.Status.AppliedServers[0].ScaleUnitIndex).To(Equal("0"))
	})

	It("maps again a GPU that ONES lists as failed", func() {
		a := start("ref-t8", perGPU, onesv1alpha1.GPUServer{Name: "r11", GPUs: []string{"G0", "G1"}})
		Eventually(ready(a), timeout, interval).Should(Equal(reasonReady))
		fakeAPI.SetGPUFailed(fabric, "ref-t8", "r11", "G1")
		Eventually(fakeAPI.Calls, timeout, interval).Should(ContainElement("ModifyGpuAllocations " + fabric + "/ref-t8 ADD r11 [G1]"))
		Eventually(ready(a), timeout, interval).Should(Equal(reasonReady))
	})

	It("is not Ready while ONES cannot list the GPUs, and deletes even then", func() {
		a := start("ref-t9", perGPU, onesv1alpha1.GPUServer{Name: "r12", GPUs: []string{"G0", "G1"}})
		Eventually(ready(a), timeout, interval).Should(Equal(reasonReady))
		fakeAPI.SetListGPUsError(gpuErr(500, "list failed"))
		DeferCleanup(func() { fakeAPI.SetListGPUsError(nil) })
		Eventually(ready(a), timeout, interval).Should(Equal(reasonONESError))
		// An unmap that went through but whose status update was lost.
		fakeAPI.UnmapOutOfBand(fabric, "ref-t9", "r12", "G0")
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.GPUs(fabric, "ref-t9", "r12")).To(BeEmpty())
	})
})
