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
	"fmt"
	"strings"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

// VPCPeeringReconciler reconciles a VPCPeering object against ONES.
type VPCPeeringReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	ONES   onesclient.API
}

// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=vpcpeerings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=vpcpeerings/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=vpcpeerings/finalizers,verbs=update

func (r *VPCPeeringReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	p := &onesv1alpha1.VPCPeering{}
	if err := r.Get(ctx, req.NamespacedName, p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	fabric, name := p.Spec.Fabric, p.ONESName()
	base := p.DeepCopy()

	if !p.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(p, finalizerName) {
			return ctrl.Result{}, nil
		}
		if p.Spec.DeletionPolicy != onesv1alpha1.DeletionPolicyRetain && r.ownsRemote(p) {
			// Delete only a peering that exists: ONES answers 400, not 404, for
			// one it refused to create, such as with an unknown VPC. An FM that
			// cannot read peerings gets the delete regardless.
			remote, err := r.ONES.GetVpcPeering(ctx, fabric, name)
			if err != nil && !onesclient.IsPeeringReadsUnsupported(err) {
				return r.onesError(ctx, p, base, fmt.Sprintf("get peering: %v", err))
			}
			if remote != nil || err != nil {
				if vpc, peer, ok := deletePair(p, remote); ok {
					log.Info("deleting ONES VPC peering", "fabric", fabric, "peering", name)
					if err := r.ONES.DeleteVpcPeering(ctx, fabric, name, vpc, peer); err != nil && !onesclient.IsNotFound(err) {
						return r.onesError(ctx, p, base, fmt.Sprintf("delete peering: %v", err))
					}
				} else {
					log.Info("leaving ONES VPC peering alone: it joins other VPCs than the spec, or a network policy made it",
						"fabric", fabric, "peering", name)
				}
			}
		}
		controllerutil.RemoveFinalizer(p, finalizerName)
		return ctrl.Result{}, r.Update(ctx, p)
	}

	if controllerutil.AddFinalizer(p, finalizerName) {
		if err := r.Update(ctx, p); err != nil {
			return ctrl.Result{}, err
		}
		base = p.DeepCopy()
	}

	remote, err := r.ONES.GetVpcPeering(ctx, fabric, name)
	if err != nil {
		return r.onesError(ctx, p, base, fmt.Sprintf("get peering: %v", err))
	}

	if msg := r.notOurs(p, remote); msg != "" {
		setReady(&p.Status.Conditions, p.Generation, false, reasonAlreadyExists, msg)
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
	}

	if remote == nil {
		if p.Annotations[createRequestedAnnotation] != annotationTrue {
			patch := client.MergeFrom(p.DeepCopy())
			if p.Annotations == nil {
				p.Annotations = map[string]string{}
			}
			p.Annotations[createRequestedAnnotation] = annotationTrue
			if err := r.Patch(ctx, p, patch); err != nil {
				return ctrl.Result{}, err
			}
			base = p.DeepCopy()
		}
		log.Info("creating ONES VPC peering", "fabric", fabric, "peering", name)
		if err := r.ONES.CreateVpcPeering(ctx, fabric, name, p.Spec.VPC, p.Spec.PeerVPC, createKey(p)); err != nil && !onesclient.IsConflict(err) {
			if onesclient.IsPermanent(err) {
				setReady(&p.Status.Conditions, p.Generation, false, reasonInvalidSpec, err.Error())
				return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
			}
			return r.onesError(ctx, p, base, fmt.Sprintf("create peering: %v", err))
		}
		if remote, err = r.ONES.GetVpcPeering(ctx, fabric, name); err != nil {
			return r.onesError(ctx, p, base, fmt.Sprintf("get peering: %v", err))
		}
		if remote == nil {
			setReady(&p.Status.Conditions, p.Generation, false, reasonCreating, "waiting for ONES to report the peering")
			return ctrl.Result{RequeueAfter: pollInterval}, r.patchStatus(ctx, p, base)
		}
	}

	if a, b, ok := remotePair(remote); ok && !samePair(a, b, p.Spec.VPC, p.Spec.PeerVPC) {
		setReady(&p.Status.Conditions, p.Generation, false, reasonInvalidSpec, fmt.Sprintf(
			"ONES peering %q joins %s and %s, not %s and %s", name, a, b, p.Spec.VPC, p.Spec.PeerVPC))
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
	}

	p.Status.Origin = string(remote.Origin)
	if !remote.CreatedAt.IsZero() {
		p.Status.CreatedAt = remote.CreatedAt.String()
	}
	p.Status.ObservedGeneration = p.Generation
	setReady(&p.Status.Conditions, p.Generation, true, reasonReady, "VPC peering exists in ONES")
	return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
}

// ownsRemote reports whether the operator created or adopted the peering.
func (r *VPCPeeringReconciler) ownsRemote(p *onesv1alpha1.VPCPeering) bool {
	return p.Annotations[createRequestedAnnotation] == annotationTrue || p.Annotations[adoptAnnotation] == annotationTrue
}

// notOurs returns why the operator must leave an existing ONES peering alone,
// or "" when it may manage it. A peering ONES made for a network policy
// belongs to the policy, even when adopted: deleting it would cut the access
// the policy grants.
func (r *VPCPeeringReconciler) notOurs(p *onesv1alpha1.VPCPeering, remote *ones.VPCPeering) string {
	switch {
	case madeByPolicy(remote):
		return fmt.Sprintf("VPC peering %q on fabric %q was made by a ONES network policy; manage it with a FabricNetworkPolicy",
			p.ONESName(), p.Spec.Fabric)
	case remote != nil && !r.ownsRemote(p):
		return fmt.Sprintf("VPC peering %q already exists on fabric %q; set annotation %s=true to manage it",
			p.ONESName(), p.Spec.Fabric, adoptAnnotation)
	}
	return ""
}

// createKey returns the idempotency key for creating the peering. ONES answers
// a key that made a peering with that create's result and makes nothing, even
// once the peering is deleted, so recreating one that existed takes a new key.
func createKey(p *onesv1alpha1.VPCPeering) string {
	key := "k8s-vpcpeering-" + string(p.UID)
	if p.Status.CreatedAt != "" {
		key += "-" + p.Status.CreatedAt
	}
	return key
}

// remotePair returns the two VPCs a peering read from ONES joins. A read by
// name reports them as Vpcs; a per-tenant read as Vpc and PeerVpc.
func remotePair(p *ones.VPCPeering) (string, string, bool) {
	switch {
	case p == nil:
		return "", "", false
	case len(p.Vpcs) == 2:
		return p.Vpcs[0], p.Vpcs[1], true
	case p.Vpc != "" && p.PeerVpc != "":
		return p.Vpc, p.PeerVpc, true
	}
	return "", "", false
}

// deletePair returns the VPCs to name when deleting the peering, with the
// tenant's VPC first as ONES requires (ONES reports a pair sorted, which can
// put the storage VPC first). It names the storage VPC as ONES reports it,
// which can be spelled differently from the spec. ok is false when ONES's
// peering joins other VPCs than the spec: the operator did not make it, so it
// leaves it alone, as it does one that a network policy made.
func deletePair(p *onesv1alpha1.VPCPeering, remote *ones.VPCPeering) (vpc, peer string, ok bool) {
	if madeByPolicy(remote) {
		return "", "", false
	}
	vpc, peer = p.Spec.VPC, p.Spec.PeerVPC
	if a, b, found := remotePair(remote); found && !samePair(a, b, vpc, peer) {
		if !sameVPCs(a, b, vpc, peer) {
			return "", "", false
		}
		vpc, peer = a, b
	}
	if !strings.HasSuffix(vpc, "-north-south") && strings.HasSuffix(peer, "-north-south") {
		return peer, vpc, true
	}
	return vpc, peer, true
}

// madeByPolicy reports whether ONES made the peering for a network policy,
// which owns it.
func madeByPolicy(p *ones.VPCPeering) bool {
	return p != nil && p.Origin == ones.VPCPeeringOriginNetworkPolicy
}

func samePair(a, b, x, y string) bool {
	return (a == x && b == y) || (a == y && b == x)
}

// sameVPCs is samePair allowing for the storage VPC's two spellings,
// <fabric>-Storage and <fabric>-Storage-VPC.
func sameVPCs(a, b, x, y string) bool {
	norm := func(v string) string {
		if s := strings.TrimSuffix(v, "-VPC"); strings.HasSuffix(s, "-Storage") {
			return s
		}
		return v
	}
	return samePair(norm(a), norm(b), norm(x), norm(y))
}

func (r *VPCPeeringReconciler) onesError(ctx context.Context, p, base *onesv1alpha1.VPCPeering, msg string) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("VPC peering not ready", "reason", reasonONESError, "message", msg)
	setReady(&p.Status.Conditions, p.Generation, false, reasonONESError, msg)
	return ctrl.Result{RequeueAfter: errorInterval}, r.patchStatus(ctx, p, base)
}

func (r *VPCPeeringReconciler) patchStatus(ctx context.Context, p, base *onesv1alpha1.VPCPeering) error {
	err := r.Status().Patch(ctx, p, client.MergeFrom(base))
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// SetupWithManager sets up the controller with the Manager.
func (r *VPCPeeringReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&onesv1alpha1.VPCPeering{}).
		Named("vpcpeering").
		Complete(r)
}
