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
	"context"

	"k8s.io/apimachinery/pkg/api/equality"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// SetupServerAllocationWebhookWithManager registers the webhook for ServerAllocation in the manager.
// It accepts objects in the given namespaces only.
func SetupServerAllocationWebhookWithManager(mgr ctrl.Manager, namespaces []string) error {
	return ctrl.NewWebhookManagedBy(mgr, &onesv1alpha1.ServerAllocation{}).
		// The API reader, not the cache: it is current, and works before the
		// cache has started.
		WithValidator(&ServerAllocationValidator{Client: mgr.GetAPIReader(), Namespaces: namespaces}).
		Complete()
}

// As for GPUAllocation: creates fail when the webhook cannot be reached;
// updates go through, so an unreachable webhook never blocks removing a
// finalizer. The controller checks for conflicts again before it attaches
// anything.
// +kubebuilder:webhook:path=/validate-ones-aviznetworks-com-v1alpha1-serverallocation,mutating=false,failurePolicy=fail,sideEffects=None,groups=ones.aviznetworks.com,resources=serverallocations,verbs=create,versions=v1alpha1,name=vserverallocation-v1alpha1.kb.io,admissionReviewVersions=v1
// +kubebuilder:webhook:path=/validate-ones-aviznetworks-com-v1alpha1-serverallocation,mutating=false,failurePolicy=ignore,sideEffects=None,groups=ones.aviznetworks.com,resources=serverallocations,verbs=update,versions=v1alpha1,name=vserverallocation-update-v1alpha1.kb.io,admissionReviewVersions=v1

// ServerAllocationValidator rejects a server that another allocation,
// GPUAllocation or ServerAllocation, on the same fabric already lists, with
// the same rules as GPUAllocationValidator. The CRD checks the type rules.
type ServerAllocationValidator struct {
	Client client.Reader
	// Namespaces are those the operator manages objects in.
	Namespaces []string
}

// ValidateCreate implements admission.Validator.
func (v *ServerAllocationValidator) ValidateCreate(ctx context.Context, a *onesv1alpha1.ServerAllocation) (admission.Warnings, error) {
	return validateAllocation(ctx, v.Client, v.Namespaces, a)
}

// ValidateUpdate checks the servers only when they change, so that metadata
// updates such as removing the finalizer are never blocked.
func (v *ServerAllocationValidator) ValidateUpdate(ctx context.Context, old, a *onesv1alpha1.ServerAllocation) (admission.Warnings, error) {
	if !a.DeletionTimestamp.IsZero() || equality.Semantic.DeepEqual(old.Spec.Servers, a.Spec.Servers) {
		return nil, nil
	}
	return validateAllocation(ctx, v.Client, v.Namespaces, a)
}

// ValidateDelete allows every deletion.
func (v *ServerAllocationValidator) ValidateDelete(context.Context, *onesv1alpha1.ServerAllocation) (admission.Warnings, error) {
	return nil, nil
}
