/*
Copyright 2026.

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

func allocation(name, tenantRef string, servers ...onesv1alpha1.GPUServer) *onesv1alpha1.GPUAllocation {
	return &onesv1alpha1.GPUAllocation{
		ObjectMeta: metav1.ObjectMeta{Namespace: defaultNamespace, Name: name},
		Spec:       onesv1alpha1.GPUAllocationSpec{TenantRef: tenantRef, Servers: servers},
	}
}

func server(name string) onesv1alpha1.GPUServer { return onesv1alpha1.GPUServer{Name: name} }

func sharedServer(name string, gpus ...string) onesv1alpha1.GPUServer {
	return onesv1alpha1.GPUServer{Name: name, Shared: new(true), GPUs: gpus}
}

var _ = Describe("GPUAllocation Webhook", func() {
	var validator GPUAllocationValidator

	BeforeEach(func() {
		validator = GPUAllocationValidator{Client: k8sClient, Namespaces: testNamespaces}
	})

	It("rejects a server another allocation on the fabric already lists", func() {
		for _, t := range []*onesv1alpha1.Tenant{
			tenant("default", "ga-a", "fab6"), tenant("default", "ga-b", "fab6"), tenant("default", "ga-c", "fab7"),
		} {
			Expect(k8sClient.Create(ctx, t)).To(Succeed())
		}
		Expect(k8sClient.Create(ctx, allocation("ga-a-servers", "ga-a", server("h1"), sharedServer("h2", "G0")))).To(Succeed())

		Expect(validator.ValidateCreate(ctx, allocation("ga-a-more", "ga-a", server("h1")))).Error().
			To(MatchError(ContainSubstring(`server "h1" is already in GPUAllocation default/ga-a-servers for the same tenant`)))
		Expect(validator.ValidateCreate(ctx, allocation("ga-b-servers", "ga-b", server("h1")))).Error().
			To(MatchError(ContainSubstring("set shared: true in both")))
		Expect(validator.ValidateCreate(ctx, allocation("ga-b-servers", "ga-b", sharedServer("h2", "G0")))).Error().
			To(MatchError(ContainSubstring("with GPUs [G0]")))

		By("allowing a shared server with other GPUs, and any server on another fabric")
		Expect(validator.ValidateCreate(ctx, allocation("ga-b-servers", "ga-b", sharedServer("h2", "G1")))).To(BeNil())
		Expect(validator.ValidateCreate(ctx, allocation("ga-c-servers", "ga-c", server("h1")))).To(BeNil())
	})

	It("only warns when the Tenant does not exist yet", func() {
		warnings, err := validator.ValidateCreate(ctx, allocation("early", "not-yet", server("h1")))
		Expect(err).NotTo(HaveOccurred())
		Expect(warnings).To(ConsistOf(ContainSubstring(`Tenant "not-yet" not found`)))
	})

	It("checks updates only when the servers change", func() {
		Expect(k8sClient.Create(ctx, tenant("default", "ga-d", "fab8"))).To(Succeed())
		Expect(k8sClient.Create(ctx, allocation("ga-d-servers", "ga-d", server("h9")))).To(Succeed())
		dup := allocation("ga-d-dup", "ga-d", server("h9"))
		Expect(validator.ValidateUpdate(ctx, dup, dup)).To(BeNil())
		Expect(validator.ValidateUpdate(ctx, allocation("ga-d-dup", "ga-d"), dup)).Error().To(HaveOccurred())
	})
})
