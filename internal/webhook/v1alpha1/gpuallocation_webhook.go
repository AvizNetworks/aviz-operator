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
	"slices"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// SetupGPUAllocationWebhookWithManager registers the webhook for GPUAllocation in the manager.
func SetupGPUAllocationWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &onesv1alpha1.GPUAllocation{}).
		// The API reader, not the cache: it is current, and works before the
		// cache has started.
		WithValidator(&GPUAllocationValidator{Client: mgr.GetAPIReader()}).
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
	fabric, tenant, err := v.target(ctx, a)
	if err != nil {
		return nil, err
	}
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
		oFabric, oTenant, err := v.target(ctx, o)
		if err != nil {
			return nil, err
		}
		if oFabric != fabric {
			continue
		}
		for _, s := range a.Spec.Servers {
			for _, other := range o.Spec.Servers {
				if s.Name != other.Name {
					continue
				}
				if why := serverConflict(s, other, tenant == oTenant); why != "" {
					return nil, fmt.Errorf("server %q is already in GPUAllocation %s/%s %s", s.Name, o.Namespace, o.Name, why)
				}
			}
		}
	}
	return nil, nil
}

// target returns the fabric and ONES tenant an allocation applies to: the
// ones recorded in its status once it has attached anything, otherwise its
// Tenant's. Both are empty when the Tenant does not exist.
func (v *GPUAllocationValidator) target(ctx context.Context, a *onesv1alpha1.GPUAllocation) (string, string, error) {
	if a.Status.Fabric != "" {
		return a.Status.Fabric, a.Status.TenantName, nil
	}
	var t onesv1alpha1.Tenant
	err := v.Client.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: a.Spec.TenantRef}, &t)
	if apierrors.IsNotFound(err) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return t.Spec.Fabric, t.ONESName(), nil
}

// serverConflict says why two allocations cannot both list a server, or ""
// when they can.
func serverConflict(s, o onesv1alpha1.GPUServer, sameTenant bool) string {
	switch {
	case sameTenant:
		return "for the same tenant"
	case s.Shared == nil || !*s.Shared || o.Shared == nil || !*o.Shared:
		return "for another tenant; set shared: true in both to share it"
	}
	var common []string
	for _, g := range s.GPUs {
		if slices.Contains(o.GPUs, g) {
			common = append(common, g)
		}
	}
	if len(common) > 0 {
		return fmt.Sprintf("with GPUs %v for another tenant", common)
	}
	return ""
}
