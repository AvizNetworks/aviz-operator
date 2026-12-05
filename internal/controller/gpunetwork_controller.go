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
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// NADGVK is the Multus NetworkAttachmentDefinition kind. The operator uses it
// unstructured, so it needs no Multus client library.
var NADGVK = schema.GroupVersionKind{Group: "k8s.cni.cncf.io", Version: "v1", Kind: "NetworkAttachmentDefinition"}

const (
	reasonConflict   = "Conflict"
	managedByLabel   = "app.kubernetes.io/managed-by"
	managedByValue   = "aviz-operator"
	tenantLabel      = "ones.aviznetworks.com/tenant"
	gpuNetworkLabel  = "ones.aviznetworks.com/gpunetwork"
	gpuNetTenantIndx = ".spec.tenantRef/gpunetwork"
)

// GPUNetworkReconciler turns a GPUNetwork and its Tenant's ONES VLAN and
// subnet into a Multus NetworkAttachmentDefinition. It never calls ONES.
type GPUNetworkReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=gpunetworks,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=gpunetworks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=gpunetworks/finalizers,verbs=update
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=tenants,verbs=get;list;watch
// +kubebuilder:rbac:groups=k8s.cni.cncf.io,resources=network-attachment-definitions,verbs=get;list;watch;create;update;patch;delete

func (r *GPUNetworkReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	gn := &onesv1alpha1.GPUNetwork{}
	if err := r.Get(ctx, req.NamespacedName, gn); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !gn.DeletionTimestamp.IsZero() {
		// The NetworkAttachmentDefinition is owned by gn, so the garbage
		// collector removes it.
		return ctrl.Result{}, nil
	}
	base := gn.DeepCopy()
	gn.Status.ObservedGeneration = gn.Generation

	tenant := &onesv1alpha1.Tenant{}
	err := r.Get(ctx, client.ObjectKey{Namespace: gn.Namespace, Name: gn.Spec.TenantRef}, tenant)
	if apierrors.IsNotFound(err) {
		// No tenant means no fabric segment: stop new pods from attaching.
		if err := r.deleteOwnedNAD(ctx, gn); err != nil {
			return ctrl.Result{}, err
		}
		gn.Status.NetworkAttachmentDefinition = ""
		setReady(&gn.Status.Conditions, gn.Generation, false, reasonTenantNotFound,
			fmt.Sprintf("Tenant %q not found in namespace %q", gn.Spec.TenantRef, gn.Namespace))
		return ctrl.Result{RequeueAfter: pollInterval}, r.patchStatus(ctx, gn, base)
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	if !isTrue(tenant.Status.Conditions, conditionReady) {
		// Until ONES has configured the switches, the VLAN goes nowhere. Keep
		// any network already written: a tenant can be briefly not Ready
		// while ONES reapplies its configuration.
		cs := tenant.Status.ConfigStatus
		if cs == "" {
			cs = "unknown"
		}
		setReady(&gn.Status.Conditions, gn.Generation, false, reasonTenantNotReady,
			fmt.Sprintf("waiting for Tenant %q to be Ready on the fabric (configStatus %s)", tenant.Name, cs))
		return ctrl.Result{RequeueAfter: pollInterval}, r.patchStatus(ctx, gn, base)
	}

	rn, err := renderGPUNetwork(gn, &tenant.Status)
	if err != nil {
		setReady(&gn.Status.Conditions, gn.Generation, false, reasonInvalidSpec, err.Error())
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, gn, base)
	}

	nad := newNAD(gn.Namespace, gn.NADName())
	err = r.Get(ctx, client.ObjectKeyFromObject(nad), nad)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if err == nil && !metav1IsControlledBy(nad, gn) {
		setReady(&gn.Status.Conditions, gn.Generation, false, reasonConflict,
			fmt.Sprintf("NetworkAttachmentDefinition %q already exists and is not managed by this GPUNetwork", nad.GetName()))
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, gn, base)
	}

	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, nad, func() error {
		labels := nad.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[managedByLabel] = managedByValue
		labels[tenantLabel] = tenant.Name
		labels[gpuNetworkLabel] = gn.Name
		nad.SetLabels(labels)
		if err := unstructured.SetNestedField(nad.Object, rn.Config, "spec", "config"); err != nil {
			return err
		}
		return controllerutil.SetControllerReference(gn, nad, r.Scheme)
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	if op != controllerutil.OperationResultNone {
		log.Info("network attachment definition "+string(op), "name", nad.GetName(), "master", rn.Master, "range", rn.Range)
	}

	gn.Status.NetworkAttachmentDefinition = nad.GetName()
	gn.Status.Master = rn.Master
	gn.Status.VlanID = rn.VlanID
	gn.Status.Subnet = rn.Subnet
	gn.Status.Range = rn.Range
	setReady(&gn.Status.Conditions, gn.Generation, true, reasonReady,
		fmt.Sprintf("pods can attach with k8s.v1.cni.cncf.io/networks: %s (%s on %s, %s)", nad.GetName(), cniOrDefault(gn), rn.Master, rn.Range))
	return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, gn, base)
}

func cniOrDefault(gn *onesv1alpha1.GPUNetwork) string {
	if gn.Spec.CNI == "" {
		return string(onesv1alpha1.GPUNetworkCNIMacvlan)
	}
	return string(gn.Spec.CNI)
}

func newNAD(namespace, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(NADGVK)
	u.SetNamespace(namespace)
	u.SetName(name)
	return u
}

func metav1IsControlledBy(obj, owner client.Object) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Controller != nil && *ref.Controller && ref.UID == owner.GetUID() {
			return true
		}
	}
	return false
}

// deleteOwnedNAD deletes the network gn last wrote, if gn still controls it.
func (r *GPUNetworkReconciler) deleteOwnedNAD(ctx context.Context, gn *onesv1alpha1.GPUNetwork) error {
	nad := newNAD(gn.Namespace, gn.NADName())
	if err := r.Get(ctx, client.ObjectKeyFromObject(nad), nad); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1IsControlledBy(nad, gn) {
		return nil
	}
	logf.FromContext(ctx).Info("deleting network attachment definition: tenant is gone", "name", nad.GetName())
	return client.IgnoreNotFound(r.Delete(ctx, nad))
}

func (r *GPUNetworkReconciler) patchStatus(ctx context.Context, gn, base *onesv1alpha1.GPUNetwork) error {
	err := r.Status().Patch(ctx, gn, client.MergeFrom(base))
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// NADKindInstalled reports whether the cluster serves the Multus
// NetworkAttachmentDefinition kind. Without it the GPUNetwork controller
// cannot start its watch, so main skips it.
func NADKindInstalled(m meta.RESTMapper) bool {
	_, err := m.RESTMapping(NADGVK.GroupKind(), NADGVK.Version)
	return err == nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *GPUNetworkReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &onesv1alpha1.GPUNetwork{}, gpuNetTenantIndx,
		func(o client.Object) []string { return []string{o.(*onesv1alpha1.GPUNetwork).Spec.TenantRef} }); err != nil {
		return err
	}
	nad := &unstructured.Unstructured{}
	nad.SetGroupVersionKind(NADGVK)
	return ctrl.NewControllerManagedBy(mgr).
		For(&onesv1alpha1.GPUNetwork{}).
		// Rewrite the network if someone edits or deletes it.
		Owns(nad).
		// Re-render when the Tenant's ONES status changes: Ready, VLAN, subnet.
		Watches(&onesv1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, o client.Object) []reconcile.Request {
				var list onesv1alpha1.GPUNetworkList
				if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace()),
					client.MatchingFields{gpuNetTenantIndx: o.GetName()}); err != nil {
					return nil
				}
				reqs := make([]reconcile.Request, 0, len(list.Items))
				for _, g := range list.Items {
					reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&g)})
				}
				return reqs
			})).
		Named("gpunetwork").
		Complete(r)
}
