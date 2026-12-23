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

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

// TenantReconciler reconciles a Tenant object against ONES.
type TenantReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	ONES   onesclient.API
}

// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=tenants,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=tenants/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=tenants/finalizers,verbs=update
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=gpuallocations,verbs=get;list;watch
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=serverallocations,verbs=get;list;watch
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=fabricnetworkpolicies,verbs=get;list;watch

func (r *TenantReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	tenant := &onesv1alpha1.Tenant{}
	if err := r.Get(ctx, req.NamespacedName, tenant); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	fabric, name := tenant.Spec.Fabric, tenant.ONESName()
	base := tenant.DeepCopy()

	if !tenant.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, tenant, base)
	}

	if controllerutil.AddFinalizer(tenant, finalizerName) {
		if err := r.Update(ctx, tenant); err != nil {
			return ctrl.Result{}, err
		}
		base = tenant.DeepCopy()
	}

	remote, err := r.ONES.GetTenant(ctx, fabric, name)
	if err != nil {
		return r.onesError(ctx, tenant, base, fmt.Sprintf("get tenant: %v", err))
	}

	if remote != nil && !r.ownsRemote(tenant) {
		setReady(&tenant.Status.Conditions, tenant.Generation, false, reasonAlreadyExists,
			fmt.Sprintf("tenant %q already exists on fabric %q; set annotation %s=true to manage it", name, fabric, adoptAnnotation))
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, tenant, base)
	}

	if remote == nil {
		if err := r.markCreateRequested(ctx, tenant); err != nil {
			return ctrl.Result{}, err
		}
		base = tenant.DeepCopy()

		creq := ones.CreateTenantRequest{
			FabricName:  fabric,
			TenantName:  name,
			Description: tenant.Spec.Description,
			Shared:      tenant.Spec.Shared,
		}
		if tenant.Spec.MaxGpusAllowed != nil {
			creq.MaxGpusAllowed = *tenant.Spec.MaxGpusAllowed
		}
		log.Info("creating ONES tenant", "fabric", fabric, "tenant", name)
		if err := r.ONES.CreateTenant(ctx, creq, "k8s-tenant-"+string(tenant.UID)); err != nil && !onesclient.IsConflict(err) {
			if onesclient.IsPermanent(err) {
				setReady(&tenant.Status.Conditions, tenant.Generation, false, reasonInvalidSpec, err.Error())
				return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, tenant, base)
			}
			return r.onesError(ctx, tenant, base, fmt.Sprintf("create tenant: %v", err))
		}
		if remote, err = r.ONES.GetTenant(ctx, fabric, name); err != nil {
			return r.onesError(ctx, tenant, base, fmt.Sprintf("get tenant: %v", err))
		}
		if remote == nil {
			setReady(&tenant.Status.Conditions, tenant.Generation, false, reasonCreating, "waiting for ONES to report the tenant")
			return ctrl.Result{RequeueAfter: pollInterval}, r.patchStatus(ctx, tenant, base)
		}
	}

	copyTenantStatus(&tenant.Status, remote)
	tenant.Status.ObservedGeneration = tenant.Generation

	result := ctrl.Result{RequeueAfter: resyncInterval}
	switch remote.ConfigStatus {
	case ones.ConfigStatusPass, ones.ConfigStatusBrownField, ones.ConfigStatusSkipped:
		setReady(&tenant.Status.Conditions, tenant.Generation, true, reasonReady, "tenant is configured on the fabric")
	case ones.ConfigStatusFail:
		setReady(&tenant.Status.Conditions, tenant.Generation, false, reasonConfigurationFailed, "ONES reports the tenant configuration failed")
		result.RequeueAfter = errorInterval
	case ones.ConfigStatusNotStarted:
		setReady(&tenant.Status.Conditions, tenant.Generation, false, reasonConfiguring, "ONES configures the tenant once servers are attached")
		result.RequeueAfter = pollInterval
	default:
		setReady(&tenant.Status.Conditions, tenant.Generation, false, reasonConfiguring, "ONES is applying the tenant configuration")
		result.RequeueAfter = pollInterval
	}
	return result, r.patchStatus(ctx, tenant, base)
}

func (r *TenantReconciler) reconcileDelete(ctx context.Context, tenant, base *onesv1alpha1.Tenant) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(tenant, finalizerName) {
		return ctrl.Result{}, nil
	}

	// Servers must be detached before ONES will delete the tenant, so wait
	// for every GPUAllocation and ServerAllocation that points here to finish
	// its own cleanup.
	allocs, err := listAllocations(ctx, r.Client, "", client.InNamespace(tenant.Namespace),
		client.MatchingFields{tenantRefIndex: tenant.Name})
	if err != nil {
		return ctrl.Result{}, err
	}
	if n := len(allocs); n > 0 {
		setReady(&tenant.Status.Conditions, tenant.Generation, false, reasonDeleting,
			fmt.Sprintf("waiting for %d allocation(s) referencing this tenant to be deleted", n))
		return ctrl.Result{RequeueAfter: pollInterval}, r.patchStatus(ctx, tenant, base)
	}

	if tenant.Spec.DeletionPolicy != onesv1alpha1.DeletionPolicyRetain && r.ownsRemote(tenant) {
		// ONES refuses to delete a tenant that a network policy names.
		var policies onesv1alpha1.FabricNetworkPolicyList
		if err := r.List(ctx, &policies,
			client.MatchingFields{policyTenantIndex: tenant.Spec.Fabric + "/" + tenant.ONESName()}); err != nil {
			return ctrl.Result{}, err
		}
		if n := len(policies.Items); n > 0 {
			setReady(&tenant.Status.Conditions, tenant.Generation, false, reasonDeleting,
				fmt.Sprintf("waiting for %d FabricNetworkPolicy(s) naming this tenant to be deleted", n))
			return ctrl.Result{RequeueAfter: pollInterval}, r.patchStatus(ctx, tenant, base)
		}
		log.Info("deleting ONES tenant", "fabric", tenant.Spec.Fabric, "tenant", tenant.ONESName())
		if err := r.ONES.DeleteTenant(ctx, tenant.Spec.Fabric, tenant.ONESName()); err != nil && !onesclient.IsNotFound(err) {
			return r.onesError(ctx, tenant, base, fmt.Sprintf("delete tenant: %v", err))
		}
	}

	controllerutil.RemoveFinalizer(tenant, finalizerName)
	return ctrl.Result{}, r.Update(ctx, tenant)
}

// ownsRemote reports whether the operator created or adopted the ONES tenant,
// and so may delete it.
func (r *TenantReconciler) ownsRemote(t *onesv1alpha1.Tenant) bool {
	return t.Annotations[createRequestedAnnotation] == annotationTrue || t.Annotations[adoptAnnotation] == annotationTrue
}

func (r *TenantReconciler) markCreateRequested(ctx context.Context, t *onesv1alpha1.Tenant) error {
	if t.Annotations[createRequestedAnnotation] == annotationTrue {
		return nil
	}
	patch := client.MergeFrom(t.DeepCopy())
	if t.Annotations == nil {
		t.Annotations = map[string]string{}
	}
	t.Annotations[createRequestedAnnotation] = annotationTrue
	return r.Patch(ctx, t, patch)
}

func (r *TenantReconciler) onesError(ctx context.Context, t, base *onesv1alpha1.Tenant, msg string) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("tenant not ready", "reason", reasonONESError, "message", msg)
	setReady(&t.Status.Conditions, t.Generation, false, reasonONESError, msg)
	return ctrl.Result{RequeueAfter: errorInterval}, r.patchStatus(ctx, t, base)
}

func (r *TenantReconciler) patchStatus(ctx context.Context, t, base *onesv1alpha1.Tenant) error {
	err := r.Status().Patch(ctx, t, client.MergeFrom(base))
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func copyTenantStatus(s *onesv1alpha1.TenantStatus, t *ones.Tenant) {
	s.ID = t.ID
	s.ConfigStatus = configStatusString(t.ConfigStatus)
	s.VniID = t.VniID
	s.VlanID = t.VlanID
	s.VlanSubnetCPU = t.VlanSubnetCPU
	s.VlanSubnetStorage = t.VlanSubnetStorage
	s.GpusAllocated = t.GpusAllocated
	s.AllottedServers = t.AllottedServers()
}

func configStatusString(c ones.ConfigStatus) string {
	switch c {
	case ones.ConfigStatusFail:
		return "Fail"
	case ones.ConfigStatusPass:
		return "Pass"
	case ones.ConfigStatusNotStarted:
		return "NotStarted"
	case ones.ConfigStatusInProgress:
		return "InProgress"
	case ones.ConfigStatusBrownField:
		return "BrownField"
	case ones.ConfigStatusSkipped:
		return "Skipped"
	}
	return fmt.Sprintf("Unknown(%d)", int(c))
}

// SetupWithManager sets up the controller with the Manager.
func (r *TenantReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&onesv1alpha1.Tenant{}).
		// Re-run a deleting Tenant as soon as one of its allocations goes.
		Watches(&onesv1alpha1.GPUAllocation{}, handler.EnqueueRequestsFromMapFunc(tenantOfAllocation)).
		Watches(&onesv1alpha1.ServerAllocation{}, handler.EnqueueRequestsFromMapFunc(tenantOfAllocation)).
		Named("tenant").
		Complete(r)
}

// tenantOfAllocation maps an allocation to its Tenant.
func tenantOfAllocation(_ context.Context, o client.Object) []reconcile.Request {
	a := o.(onesv1alpha1.Allocation)
	return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: a.GetNamespace(), Name: a.AllocationTenantRef()}}}
}
