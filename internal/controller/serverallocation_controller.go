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
	"context"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

// ServerAllocationReconciler attaches servers, CPU or GPU, to a ONES tenant.
// It runs the same code as GPUAllocationReconciler: the type in the spec is
// checked by the CRD and changes nothing in what is sent to ONES.
type ServerAllocationReconciler struct {
	client.Client
	// APIReader reads every namespace. The cache behind Client holds only the
	// allowed ones.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	ONES      onesclient.API
}

// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=serverallocations,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=serverallocations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=serverallocations/finalizers,verbs=update
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=tenants,verbs=get;list;watch

func (r *ServerAllocationReconciler) allocations() *allocationReconciler {
	return &allocationReconciler{Client: r.Client, APIReader: r.APIReader, ONES: r.ONES, kind: kindServerAllocation,
		newObject: func() onesv1alpha1.Allocation { return &onesv1alpha1.ServerAllocation{} }}
}

func (r *ServerAllocationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return r.allocations().Reconcile(ctx, req)
}

// SetupWithManager sets up the controller with the Manager.
func (r *ServerAllocationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return r.allocations().setupWithManager(mgr, &onesv1alpha1.ServerAllocation{}, "serverallocation")
}
