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

func serverAllocation(name, tenantRef string, servers ...onesv1alpha1.GPUServer) *onesv1alpha1.ServerAllocation {
	return &onesv1alpha1.ServerAllocation{
		ObjectMeta: metav1.ObjectMeta{Namespace: defaultNamespace, Name: name},
		Spec: onesv1alpha1.ServerAllocationSpec{
			TenantRef: tenantRef, Type: onesv1alpha1.ServerTypeGPU, Servers: servers,
		},
	}
}

var _ = Describe("ServerAllocation Webhook", func() {
	var validator ServerAllocationValidator
	var gpuValidator GPUAllocationValidator

	BeforeEach(func() {
		validator = ServerAllocationValidator{Client: k8sClient, Namespaces: testNamespaces}
		gpuValidator = GPUAllocationValidator{Client: k8sClient, Namespaces: testNamespaces}
	})

	It("rejects a server that the other kind already lists", func() {
		Expect(k8sClient.Create(ctx, tenant("default", "sa-a", "fab9"))).To(Succeed())
		Expect(k8sClient.Create(ctx, allocation("sa-gpu", "sa-a", server("h1")))).To(Succeed())
		Expect(k8sClient.Create(ctx, serverAllocation("sa-srv", "sa-a", server("h2")))).To(Succeed())

		Expect(validator.ValidateCreate(ctx, serverAllocation("sa-more", "sa-a", server("h1")))).Error().
			To(MatchError(ContainSubstring(`server "h1" is already in GPUAllocation default/sa-gpu for the same tenant`)))
		Expect(gpuValidator.ValidateCreate(ctx, allocation("sa-more", "sa-a", server("h2")))).Error().
			To(MatchError(ContainSubstring(`server "h2" is already in ServerAllocation default/sa-srv for the same tenant`)))

		By("not mistaking an object of the other kind with the same name for itself")
		Expect(validator.ValidateCreate(ctx, serverAllocation("sa-gpu", "sa-a", server("h1")))).Error().
			To(MatchError(ContainSubstring("already in GPUAllocation default/sa-gpu")))

		By("allowing a server nobody lists")
		Expect(validator.ValidateCreate(ctx, serverAllocation("sa-more", "sa-a", server("h3")))).To(BeNil())
	})

	It("checks updates only when the servers change", func() {
		Expect(k8sClient.Create(ctx, tenant("default", "sa-b", "fab10"))).To(Succeed())
		Expect(k8sClient.Create(ctx, serverAllocation("sa-b-servers", "sa-b", server("h9")))).To(Succeed())
		dup := serverAllocation("sa-b-dup", "sa-b", server("h9"))
		Expect(validator.ValidateUpdate(ctx, dup, dup)).To(BeNil())
		Expect(validator.ValidateUpdate(ctx, serverAllocation("sa-b-dup", "sa-b"), dup)).Error().To(HaveOccurred())
	})
})
