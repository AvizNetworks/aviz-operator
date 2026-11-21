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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

const (
	timeout  = 10 * time.Second
	interval = 100 * time.Millisecond
)

// readyReason returns the Ready condition's reason, or "" if unset.
func readyReason(obj client.Object, conds func() []metav1.Condition) func() string {
	return func() string {
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			return "get: " + err.Error()
		}
		if c := meta.FindStatusCondition(conds(), conditionReady); c != nil {
			return c.Reason
		}
		return ""
	}
}

func gone(obj client.Object) func() bool {
	return func() bool {
		return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj))
	}
}

func newTenant(name, fabric string) *onesv1alpha1.Tenant {
	return &onesv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec:       onesv1alpha1.TenantSpec{Fabric: fabric, Description: "test"},
	}
}

var _ = Describe("Tenant controller", func() {
	It("creates the tenant in ONES, reports Ready, and deletes it", func() {
		t := newTenant("tenant-a", "fab1")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())

		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.HasTenant("fab1", "tenant-a")).To(BeTrue())
		Expect(t.Status.ID).NotTo(BeZero())
		Expect(t.Status.ConfigStatus).To(Equal("Pass"))
		Expect(t.Status.VniID).NotTo(BeNil())
		Expect(t.Finalizers).To(ContainElement(finalizerName))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasTenant("fab1", "tenant-a")).To(BeFalse())
	})

	It("uses spec.tenantName as the ONES name", func() {
		t := newTenant("tenant-b", "fab1")
		t.Spec.TenantName = "TenantB"
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		Expect(fakeAPI.HasTenant("fab1", "TenantB")).To(BeTrue())
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("refuses to manage a pre-existing tenant unless adopted, and never deletes it", func() {
		fakeAPI.AddTenant("fab1", "legacy")
		t := newTenant("legacy", "fab1")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonAlreadyExists))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasTenant("fab1", "legacy")).To(BeTrue())
	})

	It("adopts a pre-existing tenant with the adopt annotation, and keeps it with Retain", func() {
		fakeAPI.AddTenant("fab1", "adopted")
		t := newTenant("adopted", "fab1")
		t.Annotations = map[string]string{adoptAnnotation: annotationTrue}
		t.Spec.DeletionPolicy = onesv1alpha1.DeletionPolicyRetain
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		Expect(t.Status.ID).To(Equal(int64(99)))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
		Expect(fakeAPI.HasTenant("fab1", "adopted")).To(BeTrue())
	})

	It("rejects spec changes", func() {
		t := newTenant("tenant-c", "fab1")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		// Retry on resourceVersion conflicts: the controller is updating it too.
		Eventually(func() string {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(t), t); err != nil {
				return err.Error()
			}
			t.Spec.Description = "changed"
			if err := k8sClient.Update(ctx, t); err != nil {
				return err.Error()
			}
			return "update succeeded"
		}, timeout, interval).Should(ContainSubstring("immutable"))
		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("rejects maxGpusAllowed of 0", func() {
		t := newTenant("tenant-d", "fab1")
		zero := 0
		t.Spec.MaxGpusAllowed = &zero
		Expect(k8sClient.Create(ctx, t)).NotTo(Succeed())
	})
})
