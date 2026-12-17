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
	"fmt"
	"regexp"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// SetupFabricNetworkPolicyWebhookWithManager registers the webhook for FabricNetworkPolicy in the manager.
// It accepts objects in the given namespaces only.
func SetupFabricNetworkPolicyWebhookWithManager(mgr ctrl.Manager, namespaces []string) error {
	return ctrl.NewWebhookManagedBy(mgr, &onesv1alpha1.FabricNetworkPolicy{}).
		WithValidator(&FabricNetworkPolicyValidator{Client: mgr.GetAPIReader(), Namespaces: namespaces}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-ones-aviznetworks-com-v1alpha1-fabricnetworkpolicy,mutating=false,failurePolicy=fail,sideEffects=None,groups=ones.aviznetworks.com,resources=fabricnetworkpolicies,verbs=create,versions=v1alpha1,name=vfabricnetworkpolicy-v1alpha1.kb.io,admissionReviewVersions=v1

// onesPolicyName is the policy name ONES accepts, as spec.policyName allows.
var onesPolicyName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,23}$`)

// FabricNetworkPolicyValidator rejects a FabricNetworkPolicy whose ONES name
// ONES would refuse, or whose ONES policy another FabricNetworkPolicy in the
// cluster already manages: both would act on the same ONES policy, and
// deleting either would delete it. The CRD schema checks the rest, on updates
// too.
type FabricNetworkPolicyValidator struct {
	Client client.Reader
	// Namespaces are those the operator manages objects in.
	Namespaces []string
}

// ValidateCreate implements admission.Validator.
func (v *FabricNetworkPolicyValidator) ValidateCreate(ctx context.Context, p *onesv1alpha1.FabricNetworkPolicy) (admission.Warnings, error) {
	if err := checkNamespace(p, v.Namespaces); err != nil {
		return nil, err
	}
	if !onesPolicyName.MatchString(p.ONESName()) {
		return nil, fmt.Errorf("ONES network policy name %q must have at most 24 characters, start with a letter or digit, "+
			"and contain only letters, digits, hyphens and underscores; set spec.policyName to use another name", p.ONESName())
	}
	var list onesv1alpha1.FabricNetworkPolicyList
	if err := v.Client.List(ctx, &list); err != nil {
		return nil, err
	}
	for i := range list.Items {
		o := &list.Items[i]
		if sameObject(o, p) || !o.DeletionTimestamp.IsZero() || o.Spec.Fabric != p.Spec.Fabric {
			continue
		}
		if o.ONESName() == p.ONESName() {
			return nil, fmt.Errorf("ONES network policy %q on fabric %q is already managed by FabricNetworkPolicy %s/%s",
				p.ONESName(), p.Spec.Fabric, o.Namespace, o.Name)
		}
	}
	return nil, nil
}

// ValidateUpdate allows every update; the CRD schema checks the spec. The
// webhook is not called for updates (verbs=create), so that an unreachable
// webhook never blocks removing a finalizer.
func (v *FabricNetworkPolicyValidator) ValidateUpdate(context.Context, *onesv1alpha1.FabricNetworkPolicy, *onesv1alpha1.FabricNetworkPolicy) (admission.Warnings, error) {
	return nil, nil
}

// ValidateDelete allows every deletion.
func (v *FabricNetworkPolicyValidator) ValidateDelete(context.Context, *onesv1alpha1.FabricNetworkPolicy) (admission.Warnings, error) {
	return nil, nil
}
