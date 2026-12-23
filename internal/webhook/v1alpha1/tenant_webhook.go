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
	"regexp"
	"slices"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// SetupTenantWebhookWithManager registers the webhook for Tenant in the manager.
// It accepts objects in the given namespaces only.
func SetupTenantWebhookWithManager(mgr ctrl.Manager, namespaces []string) error {
	return ctrl.NewWebhookManagedBy(mgr, &onesv1alpha1.Tenant{}).
		WithValidator(&TenantValidator{Client: mgr.GetAPIReader(), Namespaces: namespaces}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-ones-aviznetworks-com-v1alpha1-tenant,mutating=false,failurePolicy=fail,sideEffects=None,groups=ones.aviznetworks.com,resources=tenants,verbs=create,versions=v1alpha1,name=vtenant-v1alpha1.kb.io,admissionReviewVersions=v1

// tenantNamePattern is the tenant name ONES Fabric Manager accepts.
const tenantNamePattern = `[A-Za-z][A-Za-z0-9_-]{0,11}`

var onesTenantName = regexp.MustCompile("^" + tenantNamePattern + "$")

// adoptAnnotation, set to "true", makes the operator manage an existing ONES
// object instead of creating one (the controller's annotation of that name).
const adoptAnnotation = "ones.aviznetworks.com/adopt"

// TenantValidator rejects a Tenant whose name or missing GPU quota ONES would
// refuse when creating it (an adopted tenant already exists, so neither is
// checked), and one for a ONES tenant that another Tenant in the cluster
// already manages: both would act on the same ONES tenant, and deleting either
// would delete it.
type TenantValidator struct {
	Client client.Reader
	// Namespaces are those the operator manages objects in.
	Namespaces []string
}

// ValidateCreate implements admission.Validator.
func (v *TenantValidator) ValidateCreate(ctx context.Context, t *onesv1alpha1.Tenant) (admission.Warnings, error) {
	if err := checkNamespace(t, v.Namespaces); err != nil {
		return nil, err
	}
	if t.Annotations[adoptAnnotation] != "true" {
		if !onesTenantName.MatchString(t.ONESName()) {
			return nil, fmt.Errorf("ONES tenant name %q must start with a letter, have at most 12 characters, "+
				"and contain only letters, digits, hyphens and underscores; set spec.tenantName to use another name", t.ONESName())
		}
		if t.Spec.MaxGpusAllowed == nil {
			return nil, fmt.Errorf("spec.maxGpusAllowed is required by ONES: set a GPU quota, or -1 for no cap")
		}
	}
	var list onesv1alpha1.TenantList
	if err := v.Client.List(ctx, &list); err != nil {
		return nil, err
	}
	for i := range list.Items {
		o := &list.Items[i]
		if sameObject(o, t) || o.Spec.Fabric != t.Spec.Fabric || o.ONESName() != t.ONESName() {
			continue
		}
		switch {
		case o.DeletionTimestamp.IsZero():
			return nil, fmt.Errorf("ONES tenant %q on fabric %q is already managed by Tenant %s/%s",
				t.ONESName(), t.Spec.Fabric, o.Namespace, o.Name)
		case !slices.Contains(v.Namespaces, o.Namespace):
			// Its deletion waits until its namespace is allowed, and then
			// deletes the ONES tenant, even if a new Tenant manages it by then.
			return nil, fmt.Errorf("ONES tenant %q on fabric %q is still managed by Tenant %s/%s, which is being deleted "+
				"in a namespace the operator does not manage; finishing that deletion deletes the ONES tenant. "+
				"To keep the ONES tenant, remove that Tenant's finalizer first",
				t.ONESName(), t.Spec.Fabric, o.Namespace, o.Name)
		}
	}
	return nil, nil
}

// ValidateUpdate allows every update: the spec cannot change. The webhook is
// not called for updates (verbs=create), so that an unreachable webhook never
// blocks removing a finalizer.
func (v *TenantValidator) ValidateUpdate(context.Context, *onesv1alpha1.Tenant, *onesv1alpha1.Tenant) (admission.Warnings, error) {
	return nil, nil
}

// ValidateDelete allows every deletion.
func (v *TenantValidator) ValidateDelete(context.Context, *onesv1alpha1.Tenant) (admission.Warnings, error) {
	return nil, nil
}

// checkNamespace rejects an object outside the namespaces the operator manages
// objects in, where it would only be ignored, or keep others from using the
// same ONES object.
func checkNamespace(o client.Object, allowed []string) error {
	if slices.Contains(allowed, o.GetNamespace()) {
		return nil
	}
	return fmt.Errorf("the operator does not manage objects in namespace %q: use a namespace it manages, "+
		"or ask a cluster administrator to add this one to ONES_ALLOWED_NAMESPACES", o.GetNamespace())
}

// sameObject reports whether a and b are the same Kubernetes object. On
// create b has no UID yet, so namespace and name are compared.
func sameObject(a, b client.Object) bool {
	return a.GetNamespace() == b.GetNamespace() && a.GetName() == b.GetName()
}
