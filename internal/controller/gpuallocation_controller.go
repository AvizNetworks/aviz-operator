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
	"slices"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones_gfx/resources"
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

// GPUAllocationReconciler attaches GPU servers, and optionally individual
// GPUs, to a ONES tenant.
//
// Ownership: status.appliedServers records what this object attached. An
// entry is written *before* the ONES call that attaches it, so a call that
// times out after succeeding is still recognised as ours. A server that is
// already attached to the tenant but not recorded is left alone, and never
// detached.
type GPUAllocationReconciler struct {
	client.Client
	// APIReader reads every namespace. The cache behind Client holds only the
	// allowed ones.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	ONES      onesclient.API
}

// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=gpuallocations,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=gpuallocations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=gpuallocations/finalizers,verbs=update
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=tenants,verbs=get;list;watch

func (r *GPUAllocationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	alloc := &onesv1alpha1.GPUAllocation{}
	if err := r.Get(ctx, req.NamespacedName, alloc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !alloc.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, alloc)
	}

	if controllerutil.AddFinalizer(alloc, finalizerName) {
		if err := r.Update(ctx, alloc); err != nil {
			return ctrl.Result{}, err
		}
	}

	tenant := &onesv1alpha1.Tenant{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: alloc.Namespace, Name: alloc.Spec.TenantRef}, tenant); err != nil {
		if apierrors.IsNotFound(err) {
			return r.wait(ctx, alloc, reasonTenantNotFound, fmt.Sprintf("Tenant %q not found", alloc.Spec.TenantRef))
		}
		return ctrl.Result{}, err
	}
	if !tenant.DeletionTimestamp.IsZero() {
		return r.wait(ctx, alloc, reasonTenantNotReady, "Tenant is being deleted")
	}
	// ONES configures a new tenant only once servers attach, so NotStarted
	// means it is waiting for this allocation rather than not ready.
	if !isTrue(tenant.Status.Conditions, conditionReady) &&
		tenant.Status.ConfigStatus != configStatusString(ones.ConfigStatusNotStarted) {
		return r.wait(ctx, alloc, reasonTenantNotReady, "waiting for Tenant to be Ready")
	}
	fabric, tname := tenant.Spec.Fabric, tenant.ONESName()

	if alloc.Status.Fabric != "" && (alloc.Status.Fabric != fabric || alloc.Status.TenantName != tname) {
		if len(alloc.Status.AppliedServers) > 0 {
			return r.fail(ctx, alloc, reasonInvalidSpec, fmt.Sprintf(
				"servers were attached to %s/%s but the Tenant now points at %s/%s; delete and recreate this GPUAllocation",
				alloc.Status.Fabric, alloc.Status.TenantName, fabric, tname))
		}
	}
	if alloc.Status.Fabric != fabric || alloc.Status.TenantName != tname {
		alloc.Status.Fabric, alloc.Status.TenantName = fabric, tname
		if err := r.Status().Update(ctx, alloc); err != nil {
			return ctrl.Result{}, err
		}
	}

	if msg, err := r.conflict(ctx, alloc, fabric, tname); err != nil {
		return ctrl.Result{}, err
	} else if msg != "" {
		return r.wait(ctx, alloc, reasonServerConflict, msg)
	}

	remote, err := r.ONES.GetTenant(ctx, fabric, tname)
	if err != nil {
		return r.fail(ctx, alloc, reasonONESError, fmt.Sprintf("get tenant: %v", err))
	}
	if remote == nil {
		return r.wait(ctx, alloc, reasonTenantNotReady, fmt.Sprintf("tenant %s/%s not found in ONES", fabric, tname))
	}

	if err := r.apply(ctx, alloc, remote); err != nil {
		if onesclient.IsPermanent(err) {
			return r.fail(ctx, alloc, reasonInvalidSpec, err.Error())
		}
		return r.fail(ctx, alloc, reasonONESError, err.Error())
	}

	alloc.Status.ObservedGeneration = alloc.Generation
	setReady(&alloc.Status.Conditions, alloc.Generation, true, reasonReady,
		fmt.Sprintf("%d server(s) attached by this allocation", len(alloc.Status.AppliedServers)))
	return ctrl.Result{RequeueAfter: resyncInterval}, r.Status().Update(ctx, alloc)
}

// apply converges ONES on the spec, saving status after each step.
func (r *GPUAllocationReconciler) apply(ctx context.Context, alloc *onesv1alpha1.GPUAllocation, remote *ones.Tenant) error {
	log := logf.FromContext(ctx)
	fabric, tname := alloc.Status.Fabric, alloc.Status.TenantName
	perGPU := alloc.Spec.Scope == onesv1alpha1.AllocationScopeParticularGPU

	desired := map[string]onesv1alpha1.GPUServer{}
	for _, s := range alloc.Spec.Servers {
		if s.ScaleUnitIndex == "" {
			s.ScaleUnitIndex = "0"
		}
		desired[s.Name] = s
	}
	attached := map[string]bool{}
	for _, s := range remote.AllottedServers() {
		attached[s] = true
	}

	// 1. Unmap GPUs that are no longer wanted (per-GPU scope only).
	if perGPU {
		for i := range alloc.Status.AppliedServers {
			a := &alloc.Status.AppliedServers[i]
			want := desired[a.Name].GPUs
			drop := without(a.GPUs, want)
			if len(drop) == 0 {
				continue
			}
			log.Info("unmapping GPUs", "server", a.Name, "gpus", drop)
			done, err := r.unmapGPUs(ctx, fabric, tname, a.ScaleUnitIndex, a.Name, drop)
			a.GPUs = without(a.GPUs, done)
			if len(done) > 0 {
				if err := r.Status().Update(ctx, alloc); err != nil {
					return err
				}
			}
			if err != nil {
				return fmt.Errorf("unmap GPUs %v on %s: %w", without(drop, done), a.Name, err)
			}
		}
	}

	// 2. Detach servers that are no longer wanted.
	for _, a := range slices.Clone(alloc.Status.AppliedServers) {
		if _, ok := desired[a.Name]; ok {
			continue
		}
		if attached[a.Name] {
			log.Info("detaching server", "server", a.Name)
			if err := r.ONES.UpdateTenantServers(ctx, ones.UpdateTenantServersRequest{
				FabricName: fabric, TenantName: tname, Action: ones.GpuActionDelete,
				Servers: []ones.GpuServerInfo{{ServerName: a.Name}},
			}); err != nil && !onesclient.IsNotFound(err) {
				return fmt.Errorf("detach server %s: %w", a.Name, err)
			}
		}
		alloc.Status.AppliedServers = slices.DeleteFunc(alloc.Status.AppliedServers,
			func(x onesv1alpha1.AppliedServer) bool { return x.Name == a.Name })
		if err := r.Status().Update(ctx, alloc); err != nil {
			return err
		}
	}

	// 3. Attach wanted servers, in spec order.
	for _, s := range alloc.Spec.Servers {
		idx := appliedIndex(alloc, s.Name)
		if attached[s.Name] {
			if idx < 0 {
				log.Info("server already attached to tenant by something else; leaving it unmanaged", "server", s.Name)
			}
			continue
		}
		if idx < 0 {
			alloc.Status.AppliedServers = append(alloc.Status.AppliedServers,
				onesv1alpha1.AppliedServer{Name: s.Name, ScaleUnitIndex: desired[s.Name].ScaleUnitIndex})
			if err := r.Status().Update(ctx, alloc); err != nil {
				return err
			}
		}
		log.Info("attaching server", "server", s.Name)
		if err := r.ONES.UpdateTenantServers(ctx, ones.UpdateTenantServersRequest{
			FabricName: fabric, TenantName: tname, Action: ones.GpuActionAdd,
			Servers: []ones.GpuServerInfo{{ServerName: s.Name, Shared: s.Shared}},
		}); err != nil && !onesclient.IsConflict(err) {
			return fmt.Errorf("attach server %s: %w", s.Name, err)
		}
		attached[s.Name] = true
	}

	// 4. Map wanted GPUs (per-GPU scope only).
	if perGPU {
		for _, s := range alloc.Spec.Servers {
			idx := appliedIndex(alloc, s.Name)
			if idx < 0 {
				continue // attached by something else; not ours to map
			}
			a := &alloc.Status.AppliedServers[idx]
			add := without(s.GPUs, a.GPUs)
			if len(add) == 0 {
				continue
			}
			a.GPUs = append(a.GPUs, add...)
			a.ScaleUnitIndex = desired[s.Name].ScaleUnitIndex
			if err := r.Status().Update(ctx, alloc); err != nil {
				return err
			}
			a = &alloc.Status.AppliedServers[appliedIndex(alloc, s.Name)]
			log.Info("mapping GPUs", "server", s.Name, "gpus", add)
			if err := r.modifyGPUs(ctx, fabric, tname, a.ScaleUnitIndex, s.Name, add, ones.GpuActionAdd); err != nil && !onesclient.IsConflict(err) {
				return fmt.Errorf("map GPUs %v on %s: %w", add, s.Name, err)
			}
		}
	}
	return nil
}

func (r *GPUAllocationReconciler) reconcileDelete(ctx context.Context, alloc *onesv1alpha1.GPUAllocation) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(alloc, finalizerName) {
		return ctrl.Result{}, nil
	}
	if alloc.Status.Fabric != "" && len(alloc.Status.AppliedServers) > 0 {
		setReady(&alloc.Status.Conditions, alloc.Generation, false, reasonDeleting, "detaching servers")
		remote, err := r.ONES.GetTenant(ctx, alloc.Status.Fabric, alloc.Status.TenantName)
		if err != nil {
			return r.fail(ctx, alloc, reasonONESError, fmt.Sprintf("get tenant: %v", err))
		}
		if remote != nil {
			// Reuse apply with an empty spec: unmaps our GPUs, then detaches our servers.
			empty := alloc.DeepCopy()
			empty.Spec.Servers = nil
			if err := r.apply(ctx, empty, remote); err != nil {
				return r.fail(ctx, alloc, reasonONESError, err.Error())
			}
		}
	}
	// Re-read: apply updated status, so the object's resourceVersion moved.
	if err := r.Get(ctx, client.ObjectKeyFromObject(alloc), alloc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	controllerutil.RemoveFinalizer(alloc, finalizerName)
	return ctrl.Result{}, r.Update(ctx, alloc)
}

// unmapGPUs unmaps gpus on server and returns those no longer mapped to the
// tenant, with the error that stopped it. ONES refuses the whole request when
// any GPU in it is not mapped (as on a retry after an unmap whose status update
// failed), so on that answer it unmaps them one at a time; for a single GPU
// that answer means it is already unmapped.
func (r *GPUAllocationReconciler) unmapGPUs(ctx context.Context, fabric, tenant, suIndex, server string, gpus []string) ([]string, error) {
	gone := func(err error) bool {
		return err == nil || onesclient.IsNotFound(err) || (len(gpus) == 1 && onesclient.IsNotAllocated(err))
	}
	err := r.modifyGPUs(ctx, fabric, tenant, suIndex, server, gpus, ones.GpuActionDelete)
	if gone(err) {
		return gpus, nil
	}
	if !onesclient.IsNotAllocated(err) {
		return nil, err
	}
	var done []string
	for _, g := range gpus {
		err := r.modifyGPUs(ctx, fabric, tenant, suIndex, server, []string{g}, ones.GpuActionDelete)
		if err != nil && !onesclient.IsNotFound(err) && !onesclient.IsNotAllocated(err) {
			return done, err
		}
		done = append(done, g)
	}
	return done, nil
}

func (r *GPUAllocationReconciler) modifyGPUs(ctx context.Context, fabric, tenant, suIndex, server string, gpus []string, action ones.GpuAction) error {
	// A status saved without the scale unit index means the default, "0":
	// ONES refuses an empty one.
	if suIndex == "" {
		suIndex = "0"
	}
	return r.ONES.ModifyGpuAllocations(ctx, ones.ModifyAllocationsRequest{
		FabricName: fabric,
		TenantName: tenant,
		Suid:       ones.SuidMap{suIndex: {server: resources.DeviceGpus{Gpus: gpus}}},
		Action:     action,
		Scope:      ones.ConfigScopeParticularGPU,
	})
}

// conflict describes a server this allocation lists but may not take because
// another GPUAllocation on the same fabric holds it, or "" when there is none.
// The webhook rejects such a pair, but not when it was unreachable or when the
// other allocation's Tenant did not exist yet. The allocation that attached
// the server first keeps it, otherwise the older one; the other waits.
// Allocations in namespaces the operator ignores count too: their servers stay
// attached in ONES.
func (r *GPUAllocationReconciler) conflict(ctx context.Context, alloc *onesv1alpha1.GPUAllocation, fabric, tname string) (string, error) {
	var list onesv1alpha1.GPUAllocationList
	if err := r.APIReader.List(ctx, &list); err != nil {
		return "", err
	}
	for i := range list.Items {
		o := &list.Items[i]
		if o.UID == alloc.UID || !o.DeletionTimestamp.IsZero() {
			continue
		}
		oFabric, oTenant := o.Status.Fabric, o.Status.TenantName
		if oFabric == "" {
			var t onesv1alpha1.Tenant
			if err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: o.Namespace, Name: o.Spec.TenantRef}, &t); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				return "", err
			}
			oFabric, oTenant = t.Spec.Fabric, t.ONESName()
		}
		if oFabric != fabric {
			continue
		}
		for _, s := range alloc.Spec.Servers {
			if appliedIndex(alloc, s.Name) >= 0 || (appliedIndex(o, s.Name) < 0 && !older(o, alloc)) {
				continue
			}
			for _, other := range o.Spec.Servers {
				if other.Name != s.Name {
					continue
				}
				if why := s.ConflictWith(other, tname == oTenant); why != "" {
					return fmt.Sprintf("server %q is already in GPUAllocation %s/%s %s", s.Name, o.Namespace, o.Name, why), nil
				}
			}
		}
	}
	return "", nil
}

// older reports whether a was created before b, by name when at the same time.
func older(a, b *onesv1alpha1.GPUAllocation) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
}

func (r *GPUAllocationReconciler) wait(ctx context.Context, a *onesv1alpha1.GPUAllocation, reason, msg string) (ctrl.Result, error) {
	setReady(&a.Status.Conditions, a.Generation, false, reason, msg)
	return ctrl.Result{RequeueAfter: pollInterval}, r.updateStatus(ctx, a)
}

func (r *GPUAllocationReconciler) fail(ctx context.Context, a *onesv1alpha1.GPUAllocation, reason, msg string) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("GPU allocation not ready", "reason", reason, "message", msg)
	setReady(&a.Status.Conditions, a.Generation, false, reason, msg)
	after := errorInterval
	if reason == reasonInvalidSpec {
		after = resyncInterval
	}
	return ctrl.Result{RequeueAfter: after}, r.updateStatus(ctx, a)
}

func (r *GPUAllocationReconciler) updateStatus(ctx context.Context, a *onesv1alpha1.GPUAllocation) error {
	err := r.Status().Update(ctx, a)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func appliedIndex(a *onesv1alpha1.GPUAllocation, name string) int {
	return slices.IndexFunc(a.Status.AppliedServers, func(x onesv1alpha1.AppliedServer) bool { return x.Name == name })
}

// without returns the items of a that are not in b, in a's order.
func without(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// SetupWithManager sets up the controller with the Manager.
func (r *GPUAllocationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &onesv1alpha1.GPUAllocation{}, tenantRefIndex,
		func(o client.Object) []string { return []string{o.(*onesv1alpha1.GPUAllocation).Spec.TenantRef} }); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&onesv1alpha1.GPUAllocation{}).
		// Wake allocations when their Tenant changes, e.g. becomes Ready.
		Watches(&onesv1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.allocationsForTenant)).
		Named("gpuallocation").
		Complete(r)
}

func (r *GPUAllocationReconciler) allocationsForTenant(ctx context.Context, o client.Object) []reconcile.Request {
	var list onesv1alpha1.GPUAllocationList
	if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace()),
		client.MatchingFields{tenantRefIndex: o.GetName()}); err != nil {
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for _, a := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&a)})
	}
	return reqs
}
