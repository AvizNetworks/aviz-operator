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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// The cache behind Client holds only the allowed namespaces, but a server an
// allocation in an ignored namespace attached stays attached in ONES, so the
// conflict check must still see it, for both allocation kinds.
func TestConflictCountsIgnoredNamespaces(t *testing.T) {
	s := runtime.NewScheme()
	if err := onesv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	const holdingTenant = "held"
	holds := func(o onesv1alpha1.Allocation) {
		st := o.AllocationStatus()
		st.Fabric, st.TenantName = "fab1", holdingTenant
		st.AppliedServers = []onesv1alpha1.AppliedServer{{Name: "h1"}}
	}
	ignoredGPU := &onesv1alpha1.GPUAllocation{ObjectMeta: metav1.ObjectMeta{Namespace: "ignored", Name: "old", UID: "u1"},
		Spec: onesv1alpha1.GPUAllocationSpec{TenantRef: holdingTenant, Servers: []onesv1alpha1.GPUServer{{Name: "h1"}}}}
	ignoredServer := &onesv1alpha1.ServerAllocation{ObjectMeta: metav1.ObjectMeta{Namespace: "ignored", Name: "old", UID: "u2"},
		Spec: onesv1alpha1.ServerAllocationSpec{TenantRef: holdingTenant, Type: onesv1alpha1.ServerTypeCPU, Servers: []onesv1alpha1.GPUServer{{Name: "h1"}}}}
	newServer := &onesv1alpha1.ServerAllocation{ObjectMeta: metav1.ObjectMeta{Namespace: "allowed", Name: "new", UID: "u3"},
		Spec: onesv1alpha1.ServerAllocationSpec{TenantRef: "t1", Type: onesv1alpha1.ServerTypeCPU, Servers: []onesv1alpha1.GPUServer{{Name: "h1"}}}}
	newGPU := &onesv1alpha1.GPUAllocation{ObjectMeta: metav1.ObjectMeta{Namespace: "allowed", Name: "new", UID: "u4"},
		Spec: onesv1alpha1.GPUAllocationSpec{TenantRef: "t1", Servers: []onesv1alpha1.GPUServer{{Name: "h1"}}}}

	for _, tc := range []struct {
		name         string
		holder, want onesv1alpha1.Allocation
	}{
		{"GPUAllocation in an ignored namespace, ServerAllocation wants the server", ignoredGPU, newServer},
		{"ServerAllocation in an ignored namespace, GPUAllocation wants the server", ignoredServer, newGPU},
		{"ServerAllocation in an ignored namespace, ServerAllocation wants the server", ignoredServer, newServer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holder := tc.holder.DeepCopyObject().(onesv1alpha1.Allocation)
			holds(holder)
			cached := fake.NewClientBuilder().WithScheme(s).WithObjects(tc.want).Build()
			all := fake.NewClientBuilder().WithScheme(s).WithObjects(tc.want, holder).Build()
			r := &allocationReconciler{Client: cached, APIReader: all}
			why, err := r.conflict(t.Context(), tc.want, "fab1", "t1")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(why, `server "h1" is already in `+holder.AllocationKind()+" ignored/old") {
				t.Fatalf("conflict = %q, want the server held in the ignored namespace", why)
			}
		})
	}
}
