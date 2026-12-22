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
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// SetupVPCPeeringWebhookWithManager registers the webhook for VPCPeering in the manager.
// It accepts objects in the given namespaces only.
func SetupVPCPeeringWebhookWithManager(mgr ctrl.Manager, namespaces []string) error {
	return ctrl.NewWebhookManagedBy(mgr, &onesv1alpha1.VPCPeering{}).
		WithValidator(&VPCPeeringValidator{Client: mgr.GetAPIReader(), Namespaces: namespaces}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-ones-aviznetworks-com-v1alpha1-vpcpeering,mutating=false,failurePolicy=fail,sideEffects=None,groups=ones.aviznetworks.com,resources=vpcpeerings,verbs=create,versions=v1alpha1,name=vvpcpeering-v1alpha1.kb.io,admissionReviewVersions=v1

// VPCPeeringValidator rejects a VPCPeering whose ONES peering, by name or by
// VPC pair, another VPCPeering in the cluster already manages. It warns about
// a VPC not named like a storage or tenant VPC: ONES names are usually so, but
// the storage VPC is whatever the fabric reports, so such a name may be valid.
type VPCPeeringValidator struct {
	Client client.Reader
	// Namespaces are those the operator manages objects in.
	Namespaces []string
}

// ValidateCreate implements admission.Validator.
func (v *VPCPeeringValidator) ValidateCreate(ctx context.Context, p *onesv1alpha1.VPCPeering) (admission.Warnings, error) {
	if err := checkNamespace(p, v.Namespaces); err != nil {
		return nil, err
	}
	var warnings admission.Warnings
	for _, vpc := range []string{p.Spec.VPC, p.Spec.PeerVPC} {
		if !onesVPCName(p.Spec.Fabric, vpc) {
			warnings = append(warnings, fmt.Sprintf("VPC %q is not named like the fabric's storage VPC %q or a tenant VPC "+
				"\"<tenant>-%s-north-south\"; check that ONES has it", vpc, p.Spec.Fabric+"-Storage-VPC", p.Spec.Fabric))
		}
	}
	var list onesv1alpha1.VPCPeeringList
	if err := v.Client.List(ctx, &list); err != nil {
		return nil, err
	}
	for i := range list.Items {
		o := &list.Items[i]
		if sameObject(o, p) || !o.DeletionTimestamp.IsZero() || o.Spec.Fabric != p.Spec.Fabric {
			continue
		}
		if o.ONESName() == p.ONESName() {
			return nil, fmt.Errorf("VPC peering %q on fabric %q is already managed by VPCPeering %s/%s",
				p.ONESName(), p.Spec.Fabric, o.Namespace, o.Name)
		}
		if (o.Spec.VPC == p.Spec.VPC && o.Spec.PeerVPC == p.Spec.PeerVPC) ||
			(o.Spec.VPC == p.Spec.PeerVPC && o.Spec.PeerVPC == p.Spec.VPC) {
			return nil, fmt.Errorf("VPCs %q and %q on fabric %q are already peered by VPCPeering %s/%s",
				p.Spec.VPC, p.Spec.PeerVPC, p.Spec.Fabric, o.Namespace, o.Name)
		}
	}
	return warnings, nil
}

// onesVPCName reports whether vpc is named like the fabric's storage VPC or a
// tenant's VPC.
func onesVPCName(fabric, vpc string) bool {
	if vpc == fabric+"-Storage-VPC" {
		return true
	}
	tenant, ok := strings.CutSuffix(vpc, "-"+fabric+"-north-south")
	return ok && onesTenantName.MatchString(tenant)
}

// ValidateUpdate allows every update: the spec cannot change. The webhook is
// not called for updates (verbs=create), so that an unreachable webhook never
// blocks removing a finalizer.
func (v *VPCPeeringValidator) ValidateUpdate(context.Context, *onesv1alpha1.VPCPeering, *onesv1alpha1.VPCPeering) (admission.Warnings, error) {
	return nil, nil
}

// ValidateDelete allows every deletion.
func (v *VPCPeeringValidator) ValidateDelete(context.Context, *onesv1alpha1.VPCPeering) (admission.Warnings, error) {
	return nil, nil
}
