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
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones_gfx/resources"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"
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

func (r *GPUAllocationReconciler) allocations() *allocationReconciler {
	return &allocationReconciler{Client: r.Client, APIReader: r.APIReader, ONES: r.ONES, kind: kindGPUAllocation,
		newObject: func() onesv1alpha1.Allocation { return &onesv1alpha1.GPUAllocation{} }}
}

func (r *GPUAllocationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return r.allocations().Reconcile(ctx, req)
}

// SetupWithManager sets up the controller with the Manager.
func (r *GPUAllocationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return r.allocations().setupWithManager(mgr, &onesv1alpha1.GPUAllocation{}, "gpuallocation")
}

// allocationReconciler attaches servers, and optionally individual GPUs, to a
// ONES tenant for the allocation kinds, GPUAllocation and ServerAllocation:
// both work the same way.
//
// Ownership: status.appliedServers records what this object attached. An
// entry is written *before* the ONES call that attaches it, so a call that
// times out after succeeding is still recognised as ours. A server that is
// already attached to the tenant but not recorded is left alone, and never
// detached. The VFs it assigns on those servers are recorded the same way.
type allocationReconciler struct {
	client.Client
	// APIReader reads every namespace. The cache behind Client holds only the
	// allowed ones.
	APIReader client.Reader
	ONES      onesclient.API
	// kind is the allocation kind this reconciler serves, and newObject
	// returns an empty object of it.
	kind      string
	newObject func() onesv1alpha1.Allocation
}

func (r *allocationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	alloc := r.newObject()
	if err := r.Get(ctx, req.NamespacedName, alloc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !alloc.GetDeletionTimestamp().IsZero() {
		return r.reconcileDelete(ctx, alloc)
	}

	if controllerutil.AddFinalizer(alloc, finalizerName) {
		if err := r.Update(ctx, alloc); err != nil {
			return ctrl.Result{}, err
		}
	}

	tenant := &onesv1alpha1.Tenant{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: alloc.GetNamespace(), Name: alloc.AllocationTenantRef()}, tenant); err != nil {
		if apierrors.IsNotFound(err) {
			return r.wait(ctx, alloc, reasonTenantNotFound, fmt.Sprintf("Tenant %q not found", alloc.AllocationTenantRef()))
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

	st := alloc.AllocationStatus()
	if st.Fabric != "" && (st.Fabric != fabric || st.TenantName != tname) {
		if len(st.AppliedServers) > 0 {
			return r.fail(ctx, alloc, reasonInvalidSpec, fmt.Sprintf(
				"servers were attached to %s/%s but the Tenant now points at %s/%s; delete and recreate this %s",
				st.Fabric, st.TenantName, fabric, tname, r.kind))
		}
	}
	if st.Fabric != fabric || st.TenantName != tname {
		st.Fabric, st.TenantName = fabric, tname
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

	if err := r.apply(ctx, alloc, remote, alloc.AllocationServers()); err != nil {
		if _, invalid := errors.AsType[specError](err); invalid || onesclient.IsPermanent(err) {
			return r.fail(ctx, alloc, reasonInvalidSpec, err.Error())
		}
		return r.fail(ctx, alloc, reasonONESError, err.Error())
	}

	alloc.AllocationStatus().ObservedGeneration = alloc.GetGeneration()
	setReady(&alloc.AllocationStatus().Conditions, alloc.GetGeneration(), true, reasonReady, readyMessage(alloc))
	return ctrl.Result{RequeueAfter: resyncInterval}, r.Status().Update(ctx, alloc)
}

// apply converges ONES on servers, the wanted servers, saving status after
// each step. servers is passed rather than read from alloc.Spec: each status
// update reloads alloc from the API server, spec included.
func (r *allocationReconciler) apply(ctx context.Context, alloc onesv1alpha1.Allocation, remote *ones.Tenant,
	servers []onesv1alpha1.GPUServer) error {
	log := logf.FromContext(ctx)
	fabric, tname := alloc.AllocationStatus().Fabric, alloc.AllocationStatus().TenantName
	perGPU := alloc.AllocationScope() == onesv1alpha1.AllocationScopeParticularGPU
	servers = slices.Clone(servers)

	desired := map[string]onesv1alpha1.GPUServer{}
	for _, s := range servers {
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
		if err := r.unmapUnwantedGPUs(ctx, alloc, desired); err != nil {
			return err
		}
	}

	// 2. Unassign VFs that are no longer wanted, including those on servers
	// about to be detached.
	if err := r.unassignVFs(ctx, alloc, desired, attached); err != nil {
		return err
	}

	// 3. Detach servers that are no longer wanted.
	for _, a := range slices.Clone(alloc.AllocationStatus().AppliedServers) {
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
		alloc.AllocationStatus().AppliedServers = slices.DeleteFunc(alloc.AllocationStatus().AppliedServers,
			func(x onesv1alpha1.AppliedServer) bool { return x.Name == a.Name })
		if err := r.Status().Update(ctx, alloc); err != nil {
			return err
		}
	}

	// 4. Attach wanted servers, in spec order.
	for _, s := range servers {
		idx := appliedIndex(alloc, s.Name)
		if attached[s.Name] {
			if idx < 0 {
				log.Info("server already attached to tenant by something else; leaving it unmanaged", "server", s.Name)
			}
			continue
		}
		if idx < 0 {
			alloc.AllocationStatus().AppliedServers = append(alloc.AllocationStatus().AppliedServers,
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

	// 5. Map wanted GPUs (per-GPU scope only).
	if perGPU {
		for _, s := range servers {
			idx := appliedIndex(alloc, s.Name)
			if idx < 0 {
				continue // attached by something else; not ours to map
			}
			a := &alloc.AllocationStatus().AppliedServers[idx]
			add := without(s.GPUs, a.GPUs)
			if len(add) == 0 {
				continue
			}
			a.GPUs = append(a.GPUs, add...)
			a.ScaleUnitIndex = desired[s.Name].ScaleUnitIndex
			if err := r.Status().Update(ctx, alloc); err != nil {
				return err
			}
			a = &alloc.AllocationStatus().AppliedServers[appliedIndex(alloc, s.Name)]
			log.Info("mapping GPUs", "server", s.Name, "gpus", add)
			if err := r.modifyGPUs(ctx, fabric, tname, a.ScaleUnitIndex, s.Name, add, ones.GpuActionAdd); err != nil && !onesclient.IsConflict(err) {
				return fmt.Errorf("map GPUs %v on %s: %w", add, s.Name, err)
			}
		}
	}

	// 6. Assign wanted VFs.
	return r.assignVFs(ctx, alloc, servers)
}

// unmapUnwantedGPUs unmaps the GPUs this allocation mapped that the spec no
// longer lists.
func (r *allocationReconciler) unmapUnwantedGPUs(ctx context.Context, alloc onesv1alpha1.Allocation,
	desired map[string]onesv1alpha1.GPUServer) error {
	fabric, tname := alloc.AllocationStatus().Fabric, alloc.AllocationStatus().TenantName
	for i := range alloc.AllocationStatus().AppliedServers {
		a := &alloc.AllocationStatus().AppliedServers[i]
		want := desired[a.Name].GPUs
		drop := without(a.GPUs, want)
		if len(drop) == 0 {
			continue
		}
		logf.FromContext(ctx).Info("unmapping GPUs", "server", a.Name, "gpus", drop)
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
	return nil
}

// unassignVFs unassigns the VFs this allocation assigned that the spec no
// longer lists, including every VF on a server it no longer lists. They go
// before their server: ONES cannot unassign a VF once the server has left the
// tenant. ONES's unassign call names no tenant, so a VF is unassigned only
// while ONES lists it as this tenant's; otherwise just its record goes.
func (r *allocationReconciler) unassignVFs(ctx context.Context, alloc onesv1alpha1.Allocation,
	desired map[string]onesv1alpha1.GPUServer, attached map[string]bool) error {
	fabric, tname := alloc.AllocationStatus().Fabric, alloc.AllocationStatus().TenantName
	for i := range alloc.AllocationStatus().AppliedServers {
		server := alloc.AllocationStatus().AppliedServers[i].Name
		var list *ones.VFInterfaceList
		for _, vf := range slices.Clone(alloc.AllocationStatus().AppliedServers[i].VFs) {
			if slices.Contains(desired[server].VFs, vf.Name) {
				continue
			}
			// ONES frees a server's VFs when the server leaves the tenant.
			if attached[server] {
				if list == nil {
					var err error
					list, err = r.ONES.ListVFs(ctx, fabric, server)
					if onesclient.IsNotFound(err) {
						// ONES no longer knows the server, so it holds none of its VFs.
						list, err = &ones.VFInterfaceList{}, nil
					}
					if err != nil {
						return fmt.Errorf("list VFs on %s: %w", server, err)
					}
				}
				if held, _, err := findVF(list, server, vf.Name); err == nil && held.TenantName == tname {
					logf.FromContext(ctx).Info("unassigning VF", "server", server, "vf", vf.Name)
					err := r.ONES.UnassignVF(ctx, fabric, server, vf.Name)
					if err != nil && !onesclient.IsVFAlreadyFree(err) && !onesclient.IsNotFound(err) {
						return fmt.Errorf("unassign VF %s on %s: %w", vf.Name, server, err)
					}
				}
			}
			if err := r.dropVF(ctx, alloc, server, vf.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// assignVFs assigns the VFs the spec lists on the servers this allocation
// attached. What ONES lists for each server decides what to do, so a VF freed
// outside the operator is assigned again. A VF that cannot be assigned as
// listed does not hold up the others.
func (r *allocationReconciler) assignVFs(ctx context.Context, alloc onesv1alpha1.Allocation,
	servers []onesv1alpha1.GPUServer) error {
	var invalid []string
	for _, s := range servers {
		if len(s.VFs) == 0 || appliedIndex(alloc, s.Name) < 0 {
			continue // no VFs, or a server attached by something else
		}
		list, err := r.ONES.ListVFs(ctx, alloc.AllocationStatus().Fabric, s.Name)
		if err != nil {
			return fmt.Errorf("list VFs on %s: %w", s.Name, err)
		}
		for _, name := range s.VFs {
			vf, dpu, err := findVF(list, s.Name, name)
			if err == nil {
				err = r.assignVF(ctx, alloc, s.Name, name, vf, dpu)
			}
			if se, ok := errors.AsType[specError](err); ok {
				invalid = append(invalid, se.Error())
			} else if err != nil {
				return err
			}
		}
	}
	if len(invalid) > 0 {
		return specError(strings.Join(invalid, "; "))
	}
	return nil
}

func (r *allocationReconciler) assignVF(ctx context.Context, alloc onesv1alpha1.Allocation,
	server, name string, vf ones.VFInterface, dpu string) error {
	log := logf.FromContext(ctx)
	tname := alloc.AllocationStatus().TenantName
	recorded := appliedVFIndex(alloc, server, name) >= 0
	switch {
	case vf.TenantName != "" && vf.TenantName != tname:
		// Not this tenant's: forget it, so that it is never unassigned.
		if err := r.dropVF(ctx, alloc, server, name); err != nil {
			return err
		}
		return specError(fmt.Sprintf("VF %s on %s is assigned to tenant %s", name, server, vf.TenantName))
	case vf.TenantName == tname && !recorded:
		log.Info("VF already in the tenant by other means; leaving it unmanaged", "server", server, "vf", name)
		return nil
	case vf.TenantName == tname:
		if !strings.EqualFold(vf.Status, "provisioned") {
			return fmt.Errorf("ONES reports VF %s on %s as %q", name, server, vf.Status)
		}
		return nil
	}
	// The VF is free. Record it before assigning it, so that it is still
	// unassigned later if the status update after the assignment fails.
	if !recorded {
		a := &alloc.AllocationStatus().AppliedServers[appliedIndex(alloc, server)]
		a.VFs = append(a.VFs, onesv1alpha1.AppliedVF{Name: name, DPU: dpu, Interface: vf.IfName})
		if err := r.Status().Update(ctx, alloc); err != nil {
			return err
		}
	}
	log.Info("assigning VF", "server", server, "vf", name)
	// If another tenant took the VF since the list was read, the next pass
	// sees it and drops the record.
	res, err := r.ONES.AssignVF(ctx, alloc.AllocationStatus().Fabric, server, name, tname)
	if err != nil {
		return fmt.Errorf("assign VF %s on %s: %w", name, server, err)
	}
	return r.saveVF(ctx, alloc, server, name, res)
}

// saveVF records what ONES reported for a VF it has just assigned. The VF is
// assigned whatever happens next, so an update that conflicts with another
// change to the object is retried on a fresh copy rather than lost.
func (r *allocationReconciler) saveVF(ctx context.Context, alloc onesv1alpha1.Allocation,
	server, name string, res *ones.VFAssignment) error {
	if res == nil {
		return nil
	}
	set := func(a onesv1alpha1.Allocation) {
		if j := appliedVFIndex(a, server, name); j >= 0 {
			v := &a.AllocationStatus().AppliedServers[appliedIndex(a, server)].VFs[j]
			v.VLAN, v.VNI, v.Gateway = int32(res.VlanID), int32(res.VniID), res.Gateway
			v.IPAddress, v.IPAssignStatus = res.IPAddress, res.IPAssignStatus
		}
	}
	set(alloc)
	if err := r.Status().Update(ctx, alloc); !apierrors.IsConflict(err) {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := r.newObject()
		if err := r.Get(ctx, client.ObjectKeyFromObject(alloc), latest); err != nil {
			return err
		}
		set(latest)
		if err := r.Status().Update(ctx, latest); err != nil {
			return err
		}
		// Keep the spec this pass is applying; take the saved status.
		alloc.SetResourceVersion(latest.GetResourceVersion())
		*alloc.AllocationStatus() = *latest.AllocationStatus()
		return nil
	})
}

// dropVF removes a VF from the allocation's records.
func (r *allocationReconciler) dropVF(ctx context.Context, alloc onesv1alpha1.Allocation, server, name string) error {
	if appliedVFIndex(alloc, server, name) < 0 {
		return nil
	}
	a := &alloc.AllocationStatus().AppliedServers[appliedIndex(alloc, server)]
	a.VFs = slices.DeleteFunc(a.VFs, func(x onesv1alpha1.AppliedVF) bool { return x.Name == name })
	return r.Status().Update(ctx, alloc)
}

// findVF finds the VF whose host interface is name in what ONES lists for
// server, and the DPU that presents it.
func findVF(list *ones.VFInterfaceList, server, name string) (ones.VFInterface, string, error) {
	for _, d := range list.Dpus {
		for _, v := range d.VfInterfaces {
			if v.ServerIf == name {
				return v, d.DpuName, nil
			}
		}
	}
	return ones.VFInterface{}, "", specError(fmt.Sprintf("ONES lists no VF with host interface %s on server %s", name, server))
}

// specError is a problem with the spec that retrying cannot fix, found by
// comparing it with what ONES lists.
type specError string

func (e specError) Error() string { return string(e) }

func appliedVFIndex(a onesv1alpha1.Allocation, server, name string) int {
	i := appliedIndex(a, server)
	if i < 0 {
		return -1
	}
	return slices.IndexFunc(a.AllocationStatus().AppliedServers[i].VFs, func(x onesv1alpha1.AppliedVF) bool { return x.Name == name })
}

// readyMessage sums up what the allocation holds, including VFs that ONES
// assigned without an address.
func readyMessage(a onesv1alpha1.Allocation) string {
	msg := fmt.Sprintf("%d server(s) attached by this allocation", len(a.AllocationStatus().AppliedServers))
	n := 0
	var noAddress []string
	for _, s := range a.AllocationStatus().AppliedServers {
		for _, v := range s.VFs {
			n++
			if strings.EqualFold(v.IPAssignStatus, "IP_ASSIGN_FAILED") {
				noAddress = append(noAddress, s.Name+"/"+v.Name)
			}
		}
	}
	if n > 0 {
		msg += fmt.Sprintf(", %d VF(s) assigned", n)
	}
	if len(noAddress) > 0 {
		msg += fmt.Sprintf("; ONES could not give VF(s) %v an address", noAddress)
	}
	return msg
}

func (r *allocationReconciler) reconcileDelete(ctx context.Context, alloc onesv1alpha1.Allocation) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(alloc, finalizerName) {
		return ctrl.Result{}, nil
	}
	if alloc.AllocationStatus().Fabric != "" && len(alloc.AllocationStatus().AppliedServers) > 0 {
		setReady(&alloc.AllocationStatus().Conditions, alloc.GetGeneration(), false, reasonDeleting, "detaching servers")
		remote, err := r.ONES.GetTenant(ctx, alloc.AllocationStatus().Fabric, alloc.AllocationStatus().TenantName)
		if err != nil {
			return r.fail(ctx, alloc, reasonONESError, fmt.Sprintf("get tenant: %v", err))
		}
		if remote != nil {
			// Reuse apply with no servers wanted: unmaps our GPUs, unassigns
			// our VFs, then detaches our servers.
			if err := r.apply(ctx, alloc, remote, nil); err != nil {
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
func (r *allocationReconciler) unmapGPUs(ctx context.Context, fabric, tenant, suIndex, server string, gpus []string) ([]string, error) {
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

func (r *allocationReconciler) modifyGPUs(ctx context.Context, fabric, tenant, suIndex, server string, gpus []string, action ones.GpuAction) error {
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
// another allocation, GPUAllocation or ServerAllocation, on the same fabric
// holds it, or "" when there is none. The webhook rejects such a pair, but not
// when it was unreachable or when the other allocation's Tenant did not exist
// yet. The allocation that attached the server first keeps it, otherwise the
// older one; the other waits. Allocations in namespaces the operator ignores
// count too: their servers stay attached in ONES.
func (r *allocationReconciler) conflict(ctx context.Context, alloc onesv1alpha1.Allocation, fabric, tname string) (string, error) {
	list, err := listAllocations(ctx, r.APIReader, "")
	if err != nil {
		return "", err
	}
	for _, o := range list {
		if o.GetUID() == alloc.GetUID() || !o.GetDeletionTimestamp().IsZero() {
			continue
		}
		oFabric, oTenant := o.AllocationStatus().Fabric, o.AllocationStatus().TenantName
		if oFabric == "" {
			var t onesv1alpha1.Tenant
			if err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: o.GetNamespace(), Name: o.AllocationTenantRef()}, &t); err != nil {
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
		for _, s := range alloc.AllocationServers() {
			if appliedIndex(alloc, s.Name) >= 0 || (appliedIndex(o, s.Name) < 0 && !older(o, alloc)) {
				continue
			}
			for _, other := range o.AllocationServers() {
				if other.Name != s.Name {
					continue
				}
				if why := s.ConflictWith(other, tname == oTenant); why != "" {
					return fmt.Sprintf("server %q is already in %s %s/%s %s",
						s.Name, o.AllocationKind(), o.GetNamespace(), o.GetName(), why), nil
				}
			}
		}
	}
	return "", nil
}

// older reports whether a was created before b, by name when at the same time.
func older(a, b onesv1alpha1.Allocation) bool {
	at, bt := a.GetCreationTimestamp(), b.GetCreationTimestamp()
	if !at.Equal(&bt) {
		return at.Before(&bt)
	}
	return a.GetNamespace()+"/"+a.GetName() < b.GetNamespace()+"/"+b.GetName()
}

func (r *allocationReconciler) wait(ctx context.Context, a onesv1alpha1.Allocation, reason, msg string) (ctrl.Result, error) {
	setReady(&a.AllocationStatus().Conditions, a.GetGeneration(), false, reason, msg)
	return ctrl.Result{RequeueAfter: pollInterval}, r.updateStatus(ctx, a)
}

func (r *allocationReconciler) fail(ctx context.Context, a onesv1alpha1.Allocation, reason, msg string) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("allocation not ready", "kind", r.kind, "reason", reason, "message", msg)
	setReady(&a.AllocationStatus().Conditions, a.GetGeneration(), false, reason, msg)
	after := errorInterval
	if reason == reasonInvalidSpec {
		after = resyncInterval
	}
	return ctrl.Result{RequeueAfter: after}, r.updateStatus(ctx, a)
}

func (r *allocationReconciler) updateStatus(ctx context.Context, a onesv1alpha1.Allocation) error {
	err := r.Status().Update(ctx, a)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func appliedIndex(a onesv1alpha1.Allocation, name string) int {
	return slices.IndexFunc(a.AllocationStatus().AppliedServers, func(x onesv1alpha1.AppliedServer) bool { return x.Name == name })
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

// setupWithManager sets up the controller for obj's kind with the Manager.
func (r *allocationReconciler) setupWithManager(mgr ctrl.Manager, obj onesv1alpha1.Allocation, name string) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), obj, tenantRefIndex,
		func(o client.Object) []string { return []string{o.(onesv1alpha1.Allocation).AllocationTenantRef()} }); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(obj).
		// Wake allocations when their Tenant changes, e.g. becomes Ready.
		Watches(&onesv1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.allocationsForTenant)).
		Named(name).
		Complete(r)
}

func (r *allocationReconciler) allocationsForTenant(ctx context.Context, o client.Object) []reconcile.Request {
	list, err := listAllocations(ctx, r.Client, r.kind, client.InNamespace(o.GetNamespace()),
		client.MatchingFields{tenantRefIndex: o.GetName()})
	if err != nil {
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list))
	for _, a := range list {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)})
	}
	return reqs
}

// Allocation kinds.
const (
	kindGPUAllocation    = "GPUAllocation"
	kindServerAllocation = "ServerAllocation"
)

// listAllocations lists the allocations of kind, or of both kinds when kind is
// "".
func listAllocations(ctx context.Context, c client.Reader, kind string, opts ...client.ListOption) ([]onesv1alpha1.Allocation, error) {
	var out []onesv1alpha1.Allocation
	if kind == "" || kind == kindGPUAllocation {
		var l onesv1alpha1.GPUAllocationList
		if err := c.List(ctx, &l, opts...); err != nil {
			return nil, err
		}
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	}
	if kind == "" || kind == kindServerAllocation {
		var l onesv1alpha1.ServerAllocationList
		if err := c.List(ctx, &l, opts...); err != nil {
			return nil, err
		}
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	}
	return out, nil
}
