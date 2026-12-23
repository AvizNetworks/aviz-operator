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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

const otherNamespace = "other"

// testNamespaces are the ones the webhooks under test accept objects in.
var testNamespaces = []string{"default", otherNamespace}

func tenant(namespace, name, fabric string) *onesv1alpha1.Tenant {
	return &onesv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       onesv1alpha1.TenantSpec{Fabric: fabric, MaxGpusAllowed: new(8)},
	}
}

// ensureNamespace creates the namespace if it does not exist yet.
func ensureNamespace(name string) {
	err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	if !apierrors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
	}
}

var _ = Describe("Tenant Webhook", func() {
	var validator TenantValidator

	BeforeEach(func() {
		validator = TenantValidator{Client: k8sClient, Namespaces: testNamespaces}
		ensureNamespace(otherNamespace)
	})

	It("rejects a second Tenant for the same ONES tenant, in any namespace", func() {
		Expect(k8sClient.Create(ctx, tenant("default", "blue", "fab1"))).To(Succeed())

		Expect(validator.ValidateCreate(ctx, tenant(otherNamespace, "blue", "fab1"))).Error().
			To(MatchError(ContainSubstring("already managed by Tenant default/blue")))

		renamed := tenant("default", "blue-2", "fab1")
		renamed.Spec.TenantName = "blue"
		Expect(validator.ValidateCreate(ctx, renamed)).Error().To(HaveOccurred())

		By("going through the API server")
		Eventually(func() error {
			return k8sClient.Create(ctx, tenant(otherNamespace, "blue", "fab1"), client.DryRunAll)
		}).Should(MatchError(ContainSubstring("already managed by Tenant default/blue")))
	})

	It("rejects a name ONES would refuse", func() {
		for _, name := range []string{"thirteen-char", "1blue", "blue.green"} {
			t := tenant("default", "ok", "fab1")
			t.Spec.TenantName = name
			Expect(validator.ValidateCreate(ctx, t)).Error().To(MatchError(ContainSubstring("at most 12 characters")), name)
		}
		Expect(validator.ValidateCreate(ctx, tenant("default", "twelve_chars", "fab9"))).To(BeNil())
	})

	It("requires a GPU quota", func() {
		t := tenant("default", "no-quota", "fab1")
		t.Spec.MaxGpusAllowed = nil
		Expect(validator.ValidateCreate(ctx, t)).Error().To(MatchError(ContainSubstring("maxGpusAllowed is required")))
	})

	It("checks neither name nor quota for a Tenant that adopts an existing ONES tenant", func() {
		t := tenant("default", "adopted", "fab1")
		t.Spec.TenantName, t.Spec.MaxGpusAllowed = "research-team-a", nil
		Expect(validator.ValidateCreate(ctx, t)).Error().To(HaveOccurred())

		t.Annotations = map[string]string{adoptAnnotation: "true"}
		Expect(validator.ValidateCreate(ctx, t)).To(BeNil())
	})

	It("allows the same tenant name on another fabric", func() {
		Expect(k8sClient.Create(ctx, tenant("default", "green", "fab1"))).To(Succeed())
		Expect(validator.ValidateCreate(ctx, tenant(otherNamespace, "green", "fab2"))).To(BeNil())
	})

	It("rejects objects of every kind outside the allowed namespaces", func() {
		const notAllowed = "not-allowed"
		ensureNamespace(notAllowed)
		g := allocation("outside", "any", server("h1"))
		g.Namespace = notAllowed
		for _, o := range []client.Object{
			tenant(notAllowed, "outside", "fab1"), g,
			peering(notAllowed, "outside", "fab1", "t1-fab1-north-south", "fab1-Storage-VPC"),
			networkPolicy(notAllowed, "outside", "fab1"),
		} {
			Eventually(func() error {
				return k8sClient.Create(ctx, o, client.DryRunAll)
			}).Should(MatchError(ContainSubstring(`does not manage objects in namespace "not-allowed"`)))
		}

		By("refusing new servers on an allocation from before, but not its cleanup")
		v := GPUAllocationValidator{Client: k8sClient, Namespaces: testNamespaces}
		changed := g.DeepCopy()
		changed.Spec.Servers = append(changed.Spec.Servers, server("h2"))
		Expect(v.ValidateUpdate(ctx, g, changed)).Error().To(MatchError(ContainSubstring("does not manage objects")))
		Expect(v.ValidateUpdate(ctx, g, g.DeepCopy())).To(BeNil())
		Expect(v.ValidateDelete(ctx, g)).To(BeNil())
	})

	It("keeps the ONES tenant of a Tenant being deleted in an ignored namespace taken", func() {
		old := tenant(otherNamespace, "gold", "fab1")
		old.Finalizers = []string{"test/hold"}
		Expect(k8sClient.Create(ctx, old)).To(Succeed())
		Expect(k8sClient.Delete(ctx, old)).To(Succeed())

		adopting := tenant("default", "gold", "fab1")
		adopting.Annotations = map[string]string{adoptAnnotation: "true"}
		By("in a namespace the operator ignores, its deletion would still delete the ONES tenant")
		narrow := TenantValidator{Client: k8sClient, Namespaces: []string{adopting.Namespace}}
		Expect(narrow.ValidateCreate(ctx, adopting)).Error().
			To(MatchError(ContainSubstring("Tenant other/gold, which is being deleted")))
		By("in a namespace it manages, the deletion finishes before the new Tenant acts")
		Expect(validator.ValidateCreate(ctx, adopting)).To(BeNil())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(old), old)).To(Succeed())
		old.Finalizers = nil
		Expect(k8sClient.Update(ctx, old)).To(Succeed())
	})

	It("never blocks updates or deletions", func() {
		t := tenant("default", "red", "fab1")
		Expect(validator.ValidateUpdate(ctx, t, t)).To(BeNil())
		Expect(validator.ValidateDelete(ctx, t)).To(BeNil())
	})
})
