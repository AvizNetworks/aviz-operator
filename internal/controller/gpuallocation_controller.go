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
//
// Ownership: status.appliedServers records what this object attached. An
// entry is written *before* the ONES call that attaches it, so a call that
// times out after succeeding is still recognised as ours. A server that is
// already attached to the tenant but not recorded is left alone, and never
// detached. The VFs it assigns on those servers are recorded the same way.
type GPUAllocationReconciler struct {
	client.Client
	// APIReader reads every namespace. The cache behind Client holds only the
	// allowed ones.
	APIReader client.Reader
	// Namespaces are those the operator manages objects in.
	Namespaces []string
	Scheme     *runtime.Scheme
	ONES       onesclient.API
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

	if err := r.apply(ctx, alloc, remote, alloc.Spec.Servers); err != nil {
		// A refused server or GPU is tried again soon, even when the spec also
		// has a mistake; the message names both.
		_, refused := errors.AsType[refusedError](err)
		_, invalid := errors.AsType[specError](err)
		if !refused && (invalid || onesclient.IsPermanent(err)) {
			return r.fail(ctx, alloc, reasonInvalidSpec, err.Error())
		}
		return r.fail(ctx, alloc, reasonONESError, err.Error())
	}

	alloc.Status.ObservedGeneration = alloc.Generation
	setReady(&alloc.Status.Conditions, alloc.Generation, true, reasonReady, readyMessage(alloc))
	return ctrl.Result{RequeueAfter: resyncInterval}, r.Status().Update(ctx, alloc)
}

// apply converges ONES on servers, the wanted servers, saving status after
// each step. servers is passed rather than read from alloc.Spec: each status
// update reloads alloc from the API server, spec included.
func (r *GPUAllocationReconciler) apply(ctx context.Context, alloc *onesv1alpha1.GPUAllocation, remote *ones.Tenant,
	servers []onesv1alpha1.GPUServer) error {
	log := logf.FromContext(ctx)
	fabric, tname := alloc.Status.Fabric, alloc.Status.TenantName
	perGPU := alloc.Spec.Scope == onesv1alpha1.AllocationScopeParticularGPU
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

	// 4. Attach wanted servers. One that ONES refuses does not hold up the
	// others, but keeps the allocation from being Ready.
	servers, refused, err := r.attachServers(ctx, alloc, desired, servers, attached)
	if err != nil {
		return err
	}

	// 5. Map wanted GPUs (per-GPU scope only).
	if perGPU {
		refusedGPUs, err := r.mapGPUs(ctx, alloc, desired, servers)
		refused = errors.Join(refused, refusedGPUs)
		if err != nil {
			return errors.Join(refused, err)
		}
	}

	// 6. Assign wanted VFs.
	return errors.Join(refused, r.assignVFs(ctx, alloc, servers))
}

// attachServers attaches the servers that are not in the tenant yet, in spec
// order. It returns the servers that are in the tenant, and in refused why ONES
// did not take the others. A refused server stays in status.appliedServers: an
// earlier attach that timed out may still be running in ONES.
func (r *GPUAllocationReconciler) attachServers(ctx context.Context, alloc *onesv1alpha1.GPUAllocation,
	desired map[string]onesv1alpha1.GPUServer, servers []onesv1alpha1.GPUServer,
	attached map[string]bool) (in []onesv1alpha1.GPUServer, refused, err error) {
	log := logf.FromContext(ctx)
	fabric, tname := alloc.Status.Fabric, alloc.Status.TenantName
	for _, s := range servers {
		idx := appliedIndex(alloc, s.Name)
		if attached[s.Name] {
			if idx < 0 {
				log.Info("server already attached to tenant by something else; leaving it unmanaged", "server", s.Name)
			}
			in = append(in, s)
			continue
		}
		if idx < 0 {
			alloc.Status.AppliedServers = append(alloc.Status.AppliedServers,
				onesv1alpha1.AppliedServer{Name: s.Name, ScaleUnitIndex: desired[s.Name].ScaleUnitIndex})
			if err := r.Status().Update(ctx, alloc); err != nil {
				return nil, nil, err
			}
		}
		log.Info("attaching server", "server", s.Name)
		err := r.ONES.UpdateTenantServers(ctx, ones.UpdateTenantServersRequest{
			FabricName: fabric, TenantName: tname, Action: ones.GpuActionAdd,
			Servers: []ones.GpuServerInfo{{ServerName: s.Name, Shared: s.Shared}},
		})
		if onesclient.IsConflict(err) {
			// ONES answers 409 both when the server is in the tenant already
			// and when it cannot have it, such as when another tenant holds its
			// GPUs. Only the tenant itself tells which.
			remote, getErr := r.ONES.GetTenant(ctx, fabric, tname)
			if getErr != nil {
				return nil, nil, errors.Join(refused, fmt.Errorf("get tenant after attaching server %s: %w", s.Name, getErr))
			}
			if remote == nil || !slices.Contains(remote.AllottedServers(), s.Name) {
				refused = errors.Join(refused, refusedError{fmt.Errorf("ONES refused to attach server %s: %w", s.Name, err)})
				continue
			}
		} else if err != nil {
			return nil, nil, errors.Join(refused, fmt.Errorf("attach server %s: %w", s.Name, err))
		}
		in = append(in, s)
	}
	return in, refused, nil
}

// mapGPUs maps the wanted GPUs of the servers this allocation attached, and
// returns in refused why ONES did not map some. What ONES lists as the tenant's
// decides what is missing, not what status records: a GPU is recorded before
// the call that maps it, and the call may fail.
func (r *GPUAllocationReconciler) mapGPUs(ctx context.Context, alloc *onesv1alpha1.GPUAllocation,
	desired map[string]onesv1alpha1.GPUServer, servers []onesv1alpha1.GPUServer) (refused, err error) {
	if len(servers) == 0 {
		return nil, nil
	}
	fabric, tname := alloc.Status.Fabric, alloc.Status.TenantName
	listed, err := r.ONES.GetTenantGPUs(ctx, fabric, tname)
	if err != nil {
		return nil, fmt.Errorf("list the tenant's GPUs: %w", err)
	}
	for _, s := range servers {
		if appliedIndex(alloc, s.Name) < 0 {
			continue // attached by something else; not ours to map
		}
		suIndex, err := r.recordGPUs(ctx, alloc, desired[s.Name], listed[s.Name])
		if err != nil {
			return refused, err
		}
		add := notMapped(s.GPUs, listed[s.Name])
		if len(add) == 0 {
			continue
		}
		logf.FromContext(ctx).Info("mapping GPUs", "server", s.Name, "gpus", add)
		err = r.modifyGPUs(ctx, fabric, tname, suIndex, s.Name, add, ones.GpuActionAdd)
		if onesclient.IsConflict(err) {
			// As for servers, 409 does not say whether the tenant has them.
			now, getErr := r.ONES.GetTenantGPUs(ctx, fabric, tname)
			if getErr != nil {
				return refused, fmt.Errorf("list the tenant's GPUs: %w", getErr)
			}
			if missing := notMapped(add, now[s.Name]); len(missing) > 0 {
				refused = errors.Join(refused, refusedError{fmt.Errorf("ONES refused to map GPUs %v on %s: %w", missing, s.Name, err)})
			}
		} else if err != nil {
			return refused, fmt.Errorf("map GPUs %v on %s: %w", add, s.Name, err)
		}
	}
	return refused, nil
}

// recordGPUs records the wanted GPUs of a server before they are mapped, and
// returns the scale unit index to map them with. The spec's index replaces the
// recorded one, unless ONES lists GPUs mapped with that one.
func (r *GPUAllocationReconciler) recordGPUs(ctx context.Context, alloc *onesv1alpha1.GPUAllocation,
	s onesv1alpha1.GPUServer, listed map[string]bool) (string, error) {
	a := &alloc.Status.AppliedServers[appliedIndex(alloc, s.Name)]
	unrecorded := without(s.GPUs, a.GPUs)
	held := slices.ContainsFunc(a.GPUs, func(g string) bool { _, ok := listed[g]; return ok })
	if len(unrecorded) == 0 && (held || a.ScaleUnitIndex == s.ScaleUnitIndex) {
		return a.ScaleUnitIndex, nil
	}
	a.GPUs = append(a.GPUs, unrecorded...)
	a.ScaleUnitIndex = s.ScaleUnitIndex
	return s.ScaleUnitIndex, r.Status().Update(ctx, alloc)
}

// notMapped returns the GPUs that ONES does not list as mapped and configured.
func notMapped(gpus []string, listed map[string]bool) []string {
	return slices.DeleteFunc(slices.Clone(gpus), func(g string) bool { return listed[g] })
}

// refusedError is ONES's refusal of a server or a GPU. It can end without a
// change to the spec, such as when another tenant frees the server.
type refusedError struct{ error }

func (e refusedError) Unwrap() error { return e.error }

// unmapUnwantedGPUs unmaps the GPUs this allocation mapped that the spec no
// longer lists.
func (r *GPUAllocationReconciler) unmapUnwantedGPUs(ctx context.Context, alloc *onesv1alpha1.GPUAllocation,
	desired map[string]onesv1alpha1.GPUServer) error {
	fabric, tname := alloc.Status.Fabric, alloc.Status.TenantName
	for i := range alloc.Status.AppliedServers {
		a := &alloc.Status.AppliedServers[i]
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
func (r *GPUAllocationReconciler) unassignVFs(ctx context.Context, alloc *onesv1alpha1.GPUAllocation,
	desired map[string]onesv1alpha1.GPUServer, attached map[string]bool) error {
	fabric, tname := alloc.Status.Fabric, alloc.Status.TenantName
	for i := range alloc.Status.AppliedServers {
		server := alloc.Status.AppliedServers[i].Name
		var list *ones.VFInterfaceList
		for _, vf := range slices.Clone(alloc.Status.AppliedServers[i].VFs) {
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
func (r *GPUAllocationReconciler) assignVFs(ctx context.Context, alloc *onesv1alpha1.GPUAllocation,
	servers []onesv1alpha1.GPUServer) error {
	var invalid []string
	for _, s := range servers {
		if len(s.VFs) == 0 || appliedIndex(alloc, s.Name) < 0 {
			continue // no VFs, or a server attached by something else
		}
		list, err := r.ONES.ListVFs(ctx, alloc.Status.Fabric, s.Name)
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

func (r *GPUAllocationReconciler) assignVF(ctx context.Context, alloc *onesv1alpha1.GPUAllocation,
	server, name string, vf ones.VFInterface, dpu string) error {
	log := logf.FromContext(ctx)
	tname := alloc.Status.TenantName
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
		a := &alloc.Status.AppliedServers[appliedIndex(alloc, server)]
		a.VFs = append(a.VFs, onesv1alpha1.AppliedVF{Name: name, DPU: dpu, Interface: vf.IfName})
		if err := r.Status().Update(ctx, alloc); err != nil {
			return err
		}
	}
	log.Info("assigning VF", "server", server, "vf", name)
	// If another tenant took the VF since the list was read, the next pass
	// sees it and drops the record.
	res, err := r.ONES.AssignVF(ctx, alloc.Status.Fabric, server, name, tname)
	if err != nil {
		return fmt.Errorf("assign VF %s on %s: %w", name, server, err)
	}
	return r.saveVF(ctx, alloc, server, name, res)
}

// saveVF records what ONES reported for a VF it has just assigned. The VF is
// assigned whatever happens next, so an update that conflicts with another
// change to the object is retried on a fresh copy rather than lost.
func (r *GPUAllocationReconciler) saveVF(ctx context.Context, alloc *onesv1alpha1.GPUAllocation,
	server, name string, res *ones.VFAssignment) error {
	if res == nil {
		return nil
	}
	set := func(a *onesv1alpha1.GPUAllocation) {
		if j := appliedVFIndex(a, server, name); j >= 0 {
			v := &a.Status.AppliedServers[appliedIndex(a, server)].VFs[j]
			v.VLAN, v.VNI, v.Gateway = int32(res.VlanID), int32(res.VniID), res.Gateway
			v.IPAddress, v.IPAssignStatus = res.IPAddress, res.IPAssignStatus
		}
	}
	set(alloc)
	if err := r.Status().Update(ctx, alloc); !apierrors.IsConflict(err) {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &onesv1alpha1.GPUAllocation{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(alloc), latest); err != nil {
			return err
		}
		set(latest)
		if err := r.Status().Update(ctx, latest); err != nil {
			return err
		}
		// Keep the spec this pass is applying; take the saved status.
		alloc.ResourceVersion, alloc.Status = latest.ResourceVersion, latest.Status
		return nil
	})
}

// dropVF removes a VF from the allocation's records.
func (r *GPUAllocationReconciler) dropVF(ctx context.Context, alloc *onesv1alpha1.GPUAllocation, server, name string) error {
	if appliedVFIndex(alloc, server, name) < 0 {
		return nil
	}
	a := &alloc.Status.AppliedServers[appliedIndex(alloc, server)]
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

func appliedVFIndex(a *onesv1alpha1.GPUAllocation, server, name string) int {
	i := appliedIndex(a, server)
	if i < 0 {
		return -1
	}
	return slices.IndexFunc(a.Status.AppliedServers[i].VFs, func(x onesv1alpha1.AppliedVF) bool { return x.Name == name })
}

// readyMessage sums up what the allocation holds, including VFs that ONES
// assigned without an address.
func readyMessage(a *onesv1alpha1.GPUAllocation) string {
	msg := fmt.Sprintf("%d server(s) attached by this allocation", len(a.Status.AppliedServers))
	n := 0
	var noAddress []string
	for _, s := range a.Status.AppliedServers {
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
// any GPU in it is not mapped, or when the server is not in the tenant, so when
// it fails, the GPUs that ONES does not list as the tenant's are done and the
// others are unmapped one at a time. For a single GPU, "not allocated" means it
// is already unmapped, whatever the list says.
func (r *GPUAllocationReconciler) unmapGPUs(ctx context.Context, fabric, tenant, suIndex, server string, gpus []string) ([]string, error) {
	gone := func(err error) bool {
		return err == nil || onesclient.IsNotFound(err) || onesclient.IsNotAllocated(err)
	}
	err := r.modifyGPUs(ctx, fabric, tenant, suIndex, server, gpus, ones.GpuActionDelete)
	if err == nil || onesclient.IsNotFound(err) || (len(gpus) == 1 && gone(err)) {
		return gpus, nil
	}
	left := gpus
	var done []string
	if listed, getErr := r.ONES.GetTenantGPUs(ctx, fabric, tenant); getErr == nil {
		left = slices.DeleteFunc(slices.Clone(gpus), func(g string) bool { _, ok := listed[server][g]; return !ok })
		done = without(gpus, left)
	}
	if len(left) == len(gpus) && !onesclient.IsNotAllocated(err) {
		return nil, err
	}
	for _, g := range left {
		if err := r.modifyGPUs(ctx, fabric, tenant, suIndex, server, []string{g}, ones.GpuActionDelete); !gone(err) {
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
// Allocations in namespaces the operator ignores count too, but only for the
// servers they attached: they are never reconciled, so they neither attach the
// rest nor, when deleted, detach theirs.
func (r *GPUAllocationReconciler) conflict(ctx context.Context, alloc *onesv1alpha1.GPUAllocation, fabric, tname string) (string, error) {
	var list onesv1alpha1.GPUAllocationList
	if err := r.APIReader.List(ctx, &list); err != nil {
		return "", err
	}
	for i := range list.Items {
		o := &list.Items[i]
		ignored := !slices.Contains(r.Namespaces, o.Namespace)
		if o.UID == alloc.UID || (!o.DeletionTimestamp.IsZero() && !ignored) {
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
			if appliedIndex(alloc, s.Name) >= 0 || (appliedIndex(o, s.Name) < 0 && (ignored || !older(o, alloc))) {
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
