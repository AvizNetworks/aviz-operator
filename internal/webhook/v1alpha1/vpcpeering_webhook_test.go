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

func peering(namespace, name, fabric, vpc, peer string) *onesv1alpha1.VPCPeering {
	return &onesv1alpha1.VPCPeering{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       onesv1alpha1.VPCPeeringSpec{Fabric: fabric, VPC: vpc, PeerVPC: peer},
	}
}

var _ = Describe("VPCPeering Webhook", func() {
	var validator VPCPeeringValidator

	BeforeEach(func() {
		validator = VPCPeeringValidator{Client: k8sClient, Namespaces: testNamespaces}
		ensureNamespace(otherNamespace)
	})

	It("rejects a peering another VPCPeering already manages, by name or by VPC pair", func() {
		Expect(k8sClient.Create(ctx, peering("default", "t1-storage", "fab4", "t1-fab4-north-south", "fab4-Storage-VPC"))).To(Succeed())

		Expect(validator.ValidateCreate(ctx, peering(otherNamespace, "t1-storage", "fab4", "t3-fab4-north-south", "fab4-Storage-VPC"))).Error().
			To(MatchError(ContainSubstring("already managed by VPCPeering default/t1-storage")))
		Expect(validator.ValidateCreate(ctx, peering("default", "again", "fab4", "fab4-Storage-VPC", "t1-fab4-north-south"))).Error().
			To(MatchError(ContainSubstring("already peered by VPCPeering default/t1-storage")))
		Expect(validator.ValidateCreate(ctx, peering("default", "t1-storage-b", "fab5", "t1-fab5-north-south", "fab5-Storage-VPC"))).To(BeNil())
	})

	It("warns about, but accepts, VPC names unlike a storage or tenant VPC", func() {
		for _, peer := range []string{"fab4-Storage", "storage", "t1-fab5-north-south", "thirteen-char-fab4-north-south"} {
			warnings, err := validator.ValidateCreate(ctx, peering("default", "odd-name", "fab4", "t9-fab4-north-south", peer))
			Expect(err).NotTo(HaveOccurred(), peer)
			Expect(warnings).To(ConsistOf(ContainSubstring("is not named like the fabric's storage VPC")), peer)
		}
		Expect(validator.ValidateCreate(ctx, peering("default", "tenant-pair", "fab4", "t8-fab4-north-south", "t9_b-fab4-north-south"))).To(BeEmpty())
	})

	It("rejects peering a VPC with itself", func() {
		Expect(k8sClient.Create(ctx, peering("default", "self", "fab4", "a", "a"))).
			To(MatchError(ContainSubstring("vpc and peerVpc must be different VPCs")))
	})
})
