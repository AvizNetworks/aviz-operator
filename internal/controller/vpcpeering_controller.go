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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	onesv1alpha1 "github.com/aviznetworks/ones-operator/api/v1alpha1"
	"github.com/aviznetworks/ones-operator/internal/onesclient"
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
			log.Info("deleting ONES VPC peering", "fabric", fabric, "peering", name)
			if err := r.ONES.DeleteVpcPeering(ctx, fabric, name, p.Spec.VPC, p.Spec.PeerVPC); err != nil && !onesclient.IsNotFound(err) {
				return r.fail(ctx, p, base, reasonONESError, fmt.Sprintf("delete peering: %v", err))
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
		return r.fail(ctx, p, base, reasonONESError, fmt.Sprintf("get peering: %v", err))
	}

	if remote != nil && !r.ownsRemote(p) {
		setReady(&p.Status.Conditions, p.Generation, false, reasonAlreadyExists,
			fmt.Sprintf("VPC peering %q already exists on fabric %q; set annotation %s=true to manage it", name, fabric, adoptAnnotation))
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
	}

	if remote == nil {
		if p.Annotations[createRequestedAnnotation] != "true" {
			patch := client.MergeFrom(p.DeepCopy())
			if p.Annotations == nil {
				p.Annotations = map[string]string{}
			}
			p.Annotations[createRequestedAnnotation] = "true"
			if err := r.Patch(ctx, p, patch); err != nil {
				return ctrl.Result{}, err
			}
			base = p.DeepCopy()
		}
		log.Info("creating ONES VPC peering", "fabric", fabric, "peering", name)
		if err := r.ONES.CreateVpcPeering(ctx, fabric, name, p.Spec.VPC, p.Spec.PeerVPC, "k8s-vpcpeering-"+string(p.UID)); err != nil && !onesclient.IsConflict(err) {
			if onesclient.IsPermanent(err) {
				setReady(&p.Status.Conditions, p.Generation, false, reasonInvalidSpec, err.Error())
				return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
			}
			return r.fail(ctx, p, base, reasonONESError, fmt.Sprintf("create peering: %v", err))
		}
		if remote, err = r.ONES.GetVpcPeering(ctx, fabric, name); err != nil {
			return r.fail(ctx, p, base, reasonONESError, fmt.Sprintf("get peering: %v", err))
		}
		if remote == nil {
			setReady(&p.Status.Conditions, p.Generation, false, reasonCreating, "waiting for ONES to report the peering")
			return ctrl.Result{RequeueAfter: pollInterval}, r.patchStatus(ctx, p, base)
		}
	}

	if remote.Vpc != "" && remote.PeerVpc != "" && !samePair(remote.Vpc, remote.PeerVpc, p.Spec.VPC, p.Spec.PeerVPC) {
		setReady(&p.Status.Conditions, p.Generation, false, reasonInvalidSpec, fmt.Sprintf(
			"ONES peering %q joins %s and %s, not %s and %s", name, remote.Vpc, remote.PeerVpc, p.Spec.VPC, p.Spec.PeerVPC))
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
	return p.Annotations[createRequestedAnnotation] == "true" || p.Annotations[adoptAnnotation] == "true"
}

func samePair(a, b, x, y string) bool {
	return (a == x && b == y) || (a == y && b == x)
}

func (r *VPCPeeringReconciler) fail(ctx context.Context, p, base *onesv1alpha1.VPCPeering, reason, msg string) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("VPC peering not ready", "reason", reason, "message", msg)
	setReady(&p.Status.Conditions, p.Generation, false, reason, msg)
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
