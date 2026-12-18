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
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// SetupGPUAllocationWebhookWithManager registers the webhook for GPUAllocation in the manager.
// It accepts objects in the given namespaces only.
func SetupGPUAllocationWebhookWithManager(mgr ctrl.Manager, namespaces []string) error {
	return ctrl.NewWebhookManagedBy(mgr, &onesv1alpha1.GPUAllocation{}).
		// The API reader, not the cache: it is current, and works before the
		// cache has started.
		WithValidator(&GPUAllocationValidator{Client: mgr.GetAPIReader(), Namespaces: namespaces}).
		Complete()
}

// Creates fail when the webhook cannot be reached; updates go through, so an
// unreachable webhook never blocks removing a finalizer. The controller checks
// for conflicts again before it attaches anything.
// +kubebuilder:webhook:path=/validate-ones-aviznetworks-com-v1alpha1-gpuallocation,mutating=false,failurePolicy=fail,sideEffects=None,groups=ones.aviznetworks.com,resources=gpuallocations,verbs=create,versions=v1alpha1,name=vgpuallocation-v1alpha1.kb.io,admissionReviewVersions=v1
// +kubebuilder:webhook:path=/validate-ones-aviznetworks-com-v1alpha1-gpuallocation,mutating=false,failurePolicy=ignore,sideEffects=None,groups=ones.aviznetworks.com,resources=gpuallocations,verbs=update,versions=v1alpha1,name=vgpuallocation-update-v1alpha1.kb.io,admissionReviewVersions=v1

// GPUAllocationValidator rejects a server that another GPUAllocation on the
// same fabric already lists, since the two would attach and detach it against
// each other. Two allocations may list the same server only for different
// tenants, both marking it shared, with no GPU in common.
type GPUAllocationValidator struct {
	Client client.Reader
	// Namespaces are those the operator manages objects in.
	Namespaces []string
}

// ValidateCreate implements admission.Validator.
func (v *GPUAllocationValidator) ValidateCreate(ctx context.Context, a *onesv1alpha1.GPUAllocation) (admission.Warnings, error) {
	return v.validate(ctx, a)
}

// ValidateUpdate checks the servers only when they change, so that metadata
// updates such as removing the finalizer are never blocked.
func (v *GPUAllocationValidator) ValidateUpdate(ctx context.Context, old, a *onesv1alpha1.GPUAllocation) (admission.Warnings, error) {
	if !a.DeletionTimestamp.IsZero() || equality.Semantic.DeepEqual(old.Spec.Servers, a.Spec.Servers) {
		return nil, nil
	}
	return v.validate(ctx, a)
}

// ValidateDelete allows every deletion.
func (v *GPUAllocationValidator) ValidateDelete(context.Context, *onesv1alpha1.GPUAllocation) (admission.Warnings, error) {
	return nil, nil
}

func (v *GPUAllocationValidator) validate(ctx context.Context, a *onesv1alpha1.GPUAllocation) (admission.Warnings, error) {
	if err := checkNamespace(a, v.Namespaces); err != nil {
		return nil, err
	}
	// One List rather than a Get per allocation, so that the check stays well
	// inside the webhook timeout with many allocations.
	var tenants onesv1alpha1.TenantList
	if err := v.Client.List(ctx, &tenants); err != nil {
		return nil, err
	}
	byKey := make(map[client.ObjectKey]*onesv1alpha1.Tenant, len(tenants.Items))
	for i := range tenants.Items {
		byKey[client.ObjectKeyFromObject(&tenants.Items[i])] = &tenants.Items[i]
	}
	// target returns the fabric and ONES tenant an allocation applies to: the
	// ones recorded in its status once it has attached anything, otherwise its
	// Tenant's. Both are empty when the Tenant does not exist.
	target := func(o *onesv1alpha1.GPUAllocation) (string, string) {
		if o.Status.Fabric != "" {
			return o.Status.Fabric, o.Status.TenantName
		}
		if t, ok := byKey[client.ObjectKey{Namespace: o.Namespace, Name: o.Spec.TenantRef}]; ok {
			return t.Spec.Fabric, t.ONESName()
		}
		return "", ""
	}

	fabric, tenant := target(a)
	if fabric == "" {
		return admission.Warnings{fmt.Sprintf(
			"Tenant %q not found in namespace %q; servers are attached once it exists", a.Spec.TenantRef, a.Namespace)}, nil
	}
	var list onesv1alpha1.GPUAllocationList
	if err := v.Client.List(ctx, &list); err != nil {
		return nil, err
	}
	for i := range list.Items {
		o := &list.Items[i]
		if sameObject(o, a) || !o.DeletionTimestamp.IsZero() {
			continue
		}
		oFabric, oTenant := target(o)
		if oFabric != fabric {
			continue
		}
		for _, s := range a.Spec.Servers {
			for _, other := range o.Spec.Servers {
				if s.Name != other.Name {
					continue
				}
				if why := s.ConflictWith(other, tenant == oTenant); why != "" {
					return nil, fmt.Errorf("server %q is already in GPUAllocation %s/%s %s", s.Name, o.Namespace, o.Name, why)
				}
			}
		}
	}
	return nil, nil
}
