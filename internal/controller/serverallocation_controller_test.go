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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// Servers in the ServerAllocation tests.
const (
	serverCPU1 = "cpu1"
	serverH70  = "h70"
)

var _ = Describe("ServerAllocation controller", func() {
	readyTenant := func(name string) *onesv1alpha1.Tenant {
		t := newTenant(name, "fab3")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		return t
	}
	serverAlloc := func(name, tenant string, typ onesv1alpha1.ServerType, servers ...onesv1alpha1.GPUServer) *onesv1alpha1.ServerAllocation {
		return &onesv1alpha1.ServerAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec:       onesv1alpha1.ServerAllocationSpec{TenantRef: tenant, Type: typ, Servers: servers},
		}
	}

	It("attaches CPU servers, and the Tenant waits for it before it is deleted", func() {
		t := readyTenant("srv-t1")
		a := serverAlloc("srv1", "srv-t1", onesv1alpha1.ServerTypeCPU, onesv1alpha1.GPUServer{Name: serverCPU1}, onesv1alpha1.GPUServer{Name: "cpu2"})
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.Servers("fab3", "srv-t1")).To(Equal([]string{serverCPU1, "cpu2"}))
		Expect(a.Status.AppliedServers).To(HaveLen(2))
		Expect(a.Spec.Scope).To(Equal(onesv1alpha1.AllocationScopeWholeServer), "scope defaults to WholeServer")

		By("dropping cpu2 from the spec")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
		a.Spec.Servers = a.Spec.Servers[:1]
		Expect(k8sClient.Update(ctx, a)).To(Succeed())
		Eventually(func() []string { return fakeAPI.Servers("fab3", "srv-t1") }, timeout, interval).Should(Equal([]string{serverCPU1}))

		By("deleting the Tenant first: it must wait for the ServerAllocation")
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonDeleting))
		Expect(fakeAPI.HasTenant("fab3", "srv-t1")).To(BeTrue())

		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Servers("fab3", "srv-t1")).To(BeEmpty())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("maps individual GPUs with type GPU and scope ParticularGPU", func() {
		t := readyTenant("srv-t2")
		a := serverAlloc("srv2", "srv-t2", onesv1alpha1.ServerTypeGPU, onesv1alpha1.GPUServer{Name: "h60", GPUs: []string{"G0", "G1"}})
		a.Spec.Scope = onesv1alpha1.AllocationScopeParticularGPU
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.GPUs("fab3", "srv-t2", "h60")).To(Equal([]string{"G0", "G1"}))

		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.GPUs("fab3", "srv-t2", "h60")).To(BeEmpty())
		Expect(fakeAPI.Servers("fab3", "srv-t2")).To(BeEmpty())
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("does not take a server that a GPUAllocation holds", func() {
		t := readyTenant("srv-t3")
		g := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Name: "srv-held", Namespace: testNamespace},
			Spec:       onesv1alpha1.GPUAllocationSpec{TenantRef: "srv-t3", Servers: []onesv1alpha1.GPUServer{{Name: serverH70}}},
		}
		Expect(k8sClient.Create(ctx, g)).To(Succeed())
		Eventually(readyReason(g, func() []metav1.Condition { return g.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))

		// Same name as the GPUAllocation: a different object all the same.
		a := serverAlloc("srv-held", "srv-t3", onesv1alpha1.ServerTypeGPU, onesv1alpha1.GPUServer{Name: serverH70}, onesv1alpha1.GPUServer{Name: "h71"})
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		Eventually(readyReason(a, func() []metav1.Condition { return a.Status.Conditions }), timeout, interval).Should(Equal(reasonServerConflict))
		Expect(a.Status.Conditions[0].Message).To(ContainSubstring("already in GPUAllocation " + testNamespace + "/srv-held"))
		Consistently(func() []string { return fakeAPI.Servers("fab3", "srv-t3") }, "2s", interval).Should(Equal([]string{serverH70}))

		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.Servers("fab3", "srv-t3")).To(Equal([]string{serverH70}), "deleting the waiting one detaches nothing")
		Expect(k8sClient.Delete(ctx, g)).To(Succeed())
		Eventually(gone(g), timeout, interval).Should(BeTrue())
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("rejects specs that do not fit the type", func() {
		bad := map[string]*onesv1alpha1.ServerAllocation{
			"no type":           serverAlloc("srv-bad1", "x", "", onesv1alpha1.GPUServer{Name: "h1"}),
			"CPU with gpus":     serverAlloc("srv-bad2", "x", onesv1alpha1.ServerTypeCPU, onesv1alpha1.GPUServer{Name: "h1", GPUs: []string{"G0"}}),
			"CPU shared":        serverAlloc("srv-bad3", "x", onesv1alpha1.ServerTypeCPU, onesv1alpha1.GPUServer{Name: "h1", Shared: new(true)}),
			"unknown type":      serverAlloc("srv-bad4", "x", "TPU", onesv1alpha1.GPUServer{Name: "h1"}),
			"GPU without gpus":  serverAlloc("srv-bad5", "x", onesv1alpha1.ServerTypeGPU, onesv1alpha1.GPUServer{Name: "h1"}),
			"CPU ParticularGPU": serverAlloc("srv-bad6", "x", onesv1alpha1.ServerTypeCPU, onesv1alpha1.GPUServer{Name: "h1"}),
		}
		bad["GPU without gpus"].Spec.Scope = onesv1alpha1.AllocationScopeParticularGPU
		bad["CPU ParticularGPU"].Spec.Scope = onesv1alpha1.AllocationScopeParticularGPU
		for why, a := range bad {
			Expect(k8sClient.Create(ctx, a)).NotTo(Succeed(), why)
		}

		By("refusing to change the type")
		a := serverAlloc("srv-type", "x", onesv1alpha1.ServerTypeCPU, onesv1alpha1.GPUServer{Name: "h1", Shared: new(false)})
		Expect(k8sClient.Create(ctx, a)).To(Succeed(), "shared: false is fine on a CPU server")
		a.Spec.Type = onesv1alpha1.ServerTypeGPU
		Expect(k8sClient.Update(ctx, a)).To(MatchError(ContainSubstring("type is immutable")))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
		Expect(k8sClient.Delete(ctx, a)).To(Succeed())
		Eventually(gone(a), timeout, interval).Should(BeTrue())
	})
})
