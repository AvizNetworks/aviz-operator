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

package controller

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// An allocation in a namespace the operator ignores is never reconciled, so
// only the servers it attached are held, whether or not it is being deleted.
// In an allowed namespace the older allocation keeps a server, and one being
// deleted gives its servers up.
func TestConflictWithIgnoredNamespaces(t *testing.T) {
	s := runtime.NewScheme()
	if err := onesv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	earlier := metav1.NewTime(time.Now().Add(-time.Hour))
	holder := func(namespace string, attached, deleting bool) *onesv1alpha1.GPUAllocation {
		o := &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "old", UID: "old", CreationTimestamp: earlier},
			Spec:       onesv1alpha1.GPUAllocationSpec{TenantRef: "t0", Servers: []onesv1alpha1.GPUServer{{Name: "h1"}}},
		}
		o.Status.Fabric, o.Status.TenantName = "fab1", "t0"
		if attached {
			o.Status.AppliedServers = []onesv1alpha1.AppliedServer{{Name: "h1"}}
		}
		if deleting {
			o.Finalizers = []string{finalizerName}
			o.DeletionTimestamp = &earlier
		}
		return o
	}
	alloc := &onesv1alpha1.GPUAllocation{
		ObjectMeta: metav1.ObjectMeta{Namespace: "allowed", Name: "new", UID: "new", CreationTimestamp: metav1.Now()},
		Spec:       onesv1alpha1.GPUAllocationSpec{TenantRef: "t1", Servers: []onesv1alpha1.GPUServer{{Name: "h1"}}},
	}

	for _, tc := range []struct {
		name     string
		other    *onesv1alpha1.GPUAllocation
		conflict bool
	}{
		{"ignored, older, server not attached", holder("ignored", false, false), false},
		{"ignored, server attached", holder("ignored", true, false), true},
		{"ignored, being deleted, server attached", holder("ignored", true, true), true},
		{"allowed, older, server not attached", holder("allowed", false, false), true},
		{"allowed, being deleted, server attached", holder("allowed", true, true), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(s).WithObjects(alloc.DeepCopy(), tc.other).Build()
			r := &GPUAllocationReconciler{Client: c, APIReader: c, Namespaces: []string{"allowed"}}
			why, err := r.conflict(t.Context(), alloc, "fab1", "t1")
			if err != nil {
				t.Fatal(err)
			}
			if (why != "") != tc.conflict {
				t.Fatalf("conflict = %q, want a conflict: %v", why, tc.conflict)
			}
		})
	}
}
