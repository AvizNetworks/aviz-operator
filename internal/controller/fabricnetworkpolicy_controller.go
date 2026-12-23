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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

// policyTenantIndex indexes FabricNetworkPolicies by "<fabric>/<tenant>" for
// each ONES tenant they name.
const policyTenantIndex = ".spec.tenants"

// policyWorkers is how many policies are reconciled at once. Each ONES policy
// call takes one to three minutes, so policies are worked on side by side
// instead of queueing behind one another.
const policyWorkers = 4

// FabricNetworkPolicyReconciler reconciles a FabricNetworkPolicy object
// against ONES.
type FabricNetworkPolicyReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	ONES   onesclient.API
}

// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=fabricnetworkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=fabricnetworkpolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ones.aviznetworks.com,resources=fabricnetworkpolicies/finalizers,verbs=update

func (r *FabricNetworkPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	p := &onesv1alpha1.FabricNetworkPolicy{}
	if err := r.Get(ctx, req.NamespacedName, p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	fabric, name := p.Spec.Fabric, p.ONESName()
	base := p.DeepCopy()

	if !p.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, p, base)
	}

	if controllerutil.AddFinalizer(p, finalizerName) {
		if err := r.Update(ctx, p); err != nil {
			return ctrl.Result{}, err
		}
		base = p.DeepCopy()
	}

	want := policyRequest(p)
	hash := specHash(want)

	remote, err := r.ONES.GetNetworkPolicy(ctx, fabric, name)
	if err != nil {
		return r.onesError(ctx, p, base, fmt.Sprintf("get network policy: %v", err))
	}

	if remote != nil && !r.ownsRemote(p) {
		setReady(&p.Status.Conditions, p.Generation, false, reasonAlreadyExists,
			fmt.Sprintf("network policy %q already exists on fabric %q; set annotation %s=true to manage it", name, fabric, adoptAnnotation))
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
	}

	replace := needsReplace(p, hash, want, remote)

	// Check the tenants before deleting anything, so that a create ONES would
	// refuse does not cost the policy it has.
	if remote == nil || replace {
		if res, wait, err := r.waitForTenants(ctx, p, base, fabric); wait {
			return res, err
		}
	}

	if replace {
		log.Info("replacing ONES network policy to apply a spec change", "fabric", fabric, "policy", name)
		if err := r.ONES.DeleteNetworkPolicy(ctx, fabric, name); err != nil && !onesclient.IsNotFound(err) {
			return r.onesError(ctx, p, base, fmt.Sprintf("delete network policy: %v", err))
		}
		remote = nil
	}

	if remote == nil {
		if err := r.markCreateRequested(ctx, p); err != nil {
			return ctrl.Result{}, err
		}
		base = p.DeepCopy()
		// Record what is asked for before asking, so that a create that times
		// out after ONES made the policy is not taken for a stale one. Only
		// when it changes: every status write starts the next pass at once,
		// which would skip the wait between retries of a failing create.
		if p.Status.SpecHash != hash || p.Status.AppliedSides != sidesKey(want.Source, want.Destination) {
			p.Status.SpecHash = hash
			p.Status.AppliedSides = sidesKey(want.Source, want.Destination)
			setReady(&p.Status.Conditions, p.Generation, false, reasonCreating, "creating the ONES network policy")
			if err := r.patchStatus(ctx, p, base); err != nil {
				return ctrl.Result{}, err
			}
			base = p.DeepCopy()
		}

		log.Info("creating ONES network policy", "fabric", fabric, "policy", name)
		key := fmt.Sprintf("k8s-networkpolicy-%s-%d", p.UID, p.Generation)
		createErr := r.ONES.CreateNetworkPolicy(ctx, fabric, want, key)
		if createErr != nil && !onesclient.IsConflict(createErr) {
			if onesclient.IsPermanent(createErr) {
				setReady(&p.Status.Conditions, p.Generation, false, reasonInvalidSpec, createErr.Error())
				return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
			}
			return r.onesError(ctx, p, base, fmt.Sprintf("create network policy: %v", createErr))
		}
		if remote, err = r.ONES.GetNetworkPolicy(ctx, fabric, name); err != nil {
			return r.onesError(ctx, p, base, fmt.Sprintf("get network policy: %v", err))
		}
		if remote == nil {
			if createErr != nil {
				// ONES keeps one policy per pair of tenants.
				setReady(&p.Status.Conditions, p.Generation, false, reasonAlreadyExists, createErr.Error())
				return ctrl.Result{RequeueAfter: errorInterval}, r.patchStatus(ctx, p, base)
			}
			setReady(&p.Status.Conditions, p.Generation, false, reasonCreating, "waiting for ONES to report the network policy")
			return ctrl.Result{RequeueAfter: pollInterval}, r.patchStatus(ctx, p, base)
		}
	}

	if !sameSide(remote.Spec.Source, p.Spec.Source) || !sameSide(remote.Spec.Destination, p.Spec.Destination) {
		setReady(&p.Status.Conditions, p.Generation, false, reasonInvalidSpec, fmt.Sprintf(
			"ONES network policy %q joins %s and %s, not %s and %s", name,
			sideString(remote.Spec.Source), sideString(remote.Spec.Destination),
			sideString(policySide(p.Spec.Source)), sideString(policySide(p.Spec.Destination))))
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
	}

	p.Status.ObservedGeneration = p.Generation
	p.Status.SpecHash = hash
	p.Status.AppliedSides = sidesKey(want.Source, want.Destination)
	// Rules and endpoints changed in ONES are reported, not put back: only a
	// new policy could drop them, and the traffic it allows would be cut
	// meanwhile.
	if msg := policyDrift(name, want, remote); msg != "" {
		setReady(&p.Status.Conditions, p.Generation, false, reasonDrifted, msg)
		return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
	}
	setReady(&p.Status.Conditions, p.Generation, true, reasonReady, "network policy exists in ONES")
	return ctrl.Result{RequeueAfter: resyncInterval}, r.patchStatus(ctx, p, base)
}

func (r *FabricNetworkPolicyReconciler) reconcileDelete(ctx context.Context, p, base *onesv1alpha1.FabricNetworkPolicy) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(p, finalizerName) {
		return ctrl.Result{}, nil
	}
	if p.Spec.DeletionPolicy != onesv1alpha1.DeletionPolicyRetain && r.ownsRemote(p) {
		// Delete only a policy that exists: ONES may refuse to delete one it
		// refused to create, and an FM without policies has nothing to delete.
		fabric, name := p.Spec.Fabric, p.ONESName()
		remote, err := r.ONES.GetNetworkPolicy(ctx, fabric, name)
		if err != nil && !onesclient.IsNetworkPoliciesUnsupported(err) {
			return r.onesError(ctx, p, base, fmt.Sprintf("get network policy: %v", err))
		}
		// A policy of this name that joins other sides is someone else's and
		// stays; see ownPolicy.
		if remote != nil && ownPolicy(p, remote) {
			logf.FromContext(ctx).Info("deleting ONES network policy", "fabric", fabric, "policy", name)
			if err := r.ONES.DeleteNetworkPolicy(ctx, fabric, name); err != nil && !onesclient.IsNotFound(err) {
				return r.onesError(ctx, p, base, fmt.Sprintf("delete network policy: %v", err))
			}
		}
	}
	controllerutil.RemoveFinalizer(p, finalizerName)
	return ctrl.Result{}, r.Update(ctx, p)
}

// needsReplace reports whether a spec change is applied by deleting the ONES
// policy and creating it again, as ONES can add to a policy but not replace
// it. Other spec changes, such as deletionPolicy, leave the policy alone, as
// does a change that makes the spec match ONES, such as accepting rules
// changed in ONES. Only this object's own policy is replaced: a policy of this
// name that joins other sides is someone else's and is reported instead.
func needsReplace(p *onesv1alpha1.FabricNetworkPolicy, hash string, want onesclient.NetworkPolicyRequest,
	remote *ones.NetworkPolicy) bool {
	return remote != nil && p.Status.SpecHash != "" && p.Status.SpecHash != hash && !inONES(want, remote) &&
		ownPolicy(p, remote)
}

// policyDrift says how the rules and service endpoints of the ONES policy
// differ from the spec, or returns "" when they do not.
func policyDrift(name string, want onesclient.NetworkPolicyRequest, remote *ones.NetworkPolicy) string {
	var drift []string
	if onlyONES, onlySpec := ruleDiff(want.Rules, remote); len(onlyONES)+len(onlySpec) > 0 {
		drift = append(drift, driftMessage(name, onlyONES, onlySpec))
	}
	if msg := endpointDrift(name, want, remote); msg != "" {
		drift = append(drift, msg)
	}
	return strings.Join(drift, "; ")
}

// ownPolicy reports whether the ONES policy is this object's: it joins the
// spec's sides, or the sides of the policy the operator last created or
// accepted, as while a change to its sides waits. A policy of the same name
// that joins other sides is someone else's, such as one made in ONES after
// this object's was deleted there, or an adopted one that joins other
// tenants.
func ownPolicy(p *onesv1alpha1.FabricNetworkPolicy, remote *ones.NetworkPolicy) bool {
	if sameSide(remote.Spec.Source, p.Spec.Source) && sameSide(remote.Spec.Destination, p.Spec.Destination) {
		return true
	}
	return p.Status.AppliedSides != "" && sidesKey(remote.Spec.Source, remote.Spec.Destination) == p.Status.AppliedSides
}

// ownsRemote reports whether the operator created or adopted the policy, and
// so may delete it.
func (r *FabricNetworkPolicyReconciler) ownsRemote(p *onesv1alpha1.FabricNetworkPolicy) bool {
	return p.Annotations[createRequestedAnnotation] == annotationTrue || p.Annotations[adoptAnnotation] == annotationTrue
}

func (r *FabricNetworkPolicyReconciler) markCreateRequested(ctx context.Context, p *onesv1alpha1.FabricNetworkPolicy) error {
	if p.Annotations[createRequestedAnnotation] == annotationTrue {
		return nil
	}
	patch := client.MergeFrom(p.DeepCopy())
	if p.Annotations == nil {
		p.Annotations = map[string]string{}
	}
	p.Annotations[createRequestedAnnotation] = annotationTrue
	return r.Patch(ctx, p, patch)
}

func (r *FabricNetworkPolicyReconciler) onesError(ctx context.Context, p, base *onesv1alpha1.FabricNetworkPolicy, msg string) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("network policy not ready", "reason", reasonONESError, "message", msg)
	setReady(&p.Status.Conditions, p.Generation, false, reasonONESError, msg)
	return ctrl.Result{RequeueAfter: errorInterval}, r.patchStatus(ctx, p, base)
}

func (r *FabricNetworkPolicyReconciler) patchStatus(ctx context.Context, p, base *onesv1alpha1.FabricNetworkPolicy) error {
	err := r.Status().Patch(ctx, p, client.MergeFrom(base))
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// waitForTenants reports wait when a tenant the policy names is missing in
// ONES or not configured yet, with the result to return. ONES cannot join a
// tenant until it has configured it on the fabric, which it does once the
// tenant first has servers; it fails the create meanwhile.
func (r *FabricNetworkPolicyReconciler) waitForTenants(ctx context.Context, p, base *onesv1alpha1.FabricNetworkPolicy, fabric string) (ctrl.Result, bool, error) {
	for _, t := range policyTenants(p) {
		tenant, err := r.ONES.GetTenant(ctx, fabric, t)
		if err != nil {
			res, err := r.onesError(ctx, p, base, fmt.Sprintf("get tenant: %v", err))
			return res, true, err
		}
		if tenant == nil {
			setReady(&p.Status.Conditions, p.Generation, false, reasonTenantNotFound,
				fmt.Sprintf("ONES has no tenant %q on fabric %q", t, fabric))
			return ctrl.Result{RequeueAfter: pollInterval}, true, r.patchStatus(ctx, p, base)
		}
		if !tenantConfigured(tenant.ConfigStatus) {
			setReady(&p.Status.Conditions, p.Generation, false, reasonTenantNotReady,
				fmt.Sprintf("ONES has not finished configuring tenant %q on fabric %q", t, fabric))
			return ctrl.Result{RequeueAfter: pollInterval}, true, r.patchStatus(ctx, p, base)
		}
	}
	return ctrl.Result{}, false, nil
}

// tenantConfigured reports whether ONES has configured a tenant, the states
// in which the Tenant controller reports it Ready.
func tenantConfigured(s ones.ConfigStatus) bool {
	switch s {
	case ones.ConfigStatusPass, ones.ConfigStatusBrownField, ones.ConfigStatusSkipped:
		return true
	}
	return false
}

// policyTenants returns the ONES tenants the policy names.
func policyTenants(p *onesv1alpha1.FabricNetworkPolicy) []string {
	return []string{p.Spec.Source.TenantName, p.Spec.Destination.TenantName}
}

// policyRequest turns the spec into the policy ONES is asked to create. ONES
// takes the types, protocols and actions in lower case.
func policyRequest(p *onesv1alpha1.FabricNetworkPolicy) onesclient.NetworkPolicyRequest {
	req := onesclient.NetworkPolicyRequest{
		Name:        p.ONESName(),
		Source:      policySide(p.Spec.Source),
		Destination: policySide(p.Spec.Destination),
	}
	for _, rule := range p.Spec.Rules {
		req.Rules = append(req.Rules, onesclient.NetworkPolicyRule{
			Protocol:   strings.ToLower(string(rule.Protocol)),
			Port:       string(rule.Port),
			SourcePort: string(rule.SourcePort),
			Action:     strings.ToLower(string(rule.Action)),
		})
	}
	return req
}

// policySide turns a side of the spec into ONES's form. Endpoints are a set,
// so they are sorted: reordering them changes nothing.
func policySide(s onesv1alpha1.NetworkPolicyPeer) ones.NetworkPolicySide {
	endpoints := slices.Clone(s.Endpoints)
	slices.Sort(endpoints)
	return ones.NetworkPolicySide{
		Type:        strings.ToLower(string(s.Type)),
		TenantName:  s.TenantName,
		ServiceName: s.ServiceName,
		Endpoints:   endpoints,
	}
}

// specHash fingerprints the policy ONES is asked to create.
func specHash(req onesclient.NetworkPolicyRequest) string {
	b, _ := json.Marshal(req) // cannot fail: the request holds only strings
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// sameSide reports whether a side ONES reports is the spec's tenant or
// service. Endpoints and rules are not compared.
func sameSide(remote ones.NetworkPolicySide, s onesv1alpha1.NetworkPolicyPeer) bool {
	return strings.EqualFold(remote.Type, string(s.Type)) && remote.TenantName == s.TenantName &&
		remote.ServiceName == s.ServiceName
}

// inONES reports whether the ONES policy already is the one asked for: the
// same sides, endpoints and rules.
func inONES(want onesclient.NetworkPolicyRequest, remote *ones.NetworkPolicy) bool {
	onlyONES, onlySpec := ruleDiff(want.Rules, remote)
	return len(onlyONES)+len(onlySpec) == 0 &&
		sideKey(remote.Spec.Source) == sideKey(want.Source) && sideKey(remote.Spec.Destination) == sideKey(want.Destination)
}

// sideKey writes a side as text, its endpoints sorted.
func sideKey(s ones.NetworkPolicySide) string {
	return strings.ToLower(s.Type) + "/" + s.TenantName + "/" + s.ServiceName + "/" + strings.Join(endpointSet(s.Endpoints), ",")
}

// sidesKey writes the tenants or services a policy joins, without endpoints,
// as sameSide compares them.
func sidesKey(source, destination ones.NetworkPolicySide) string {
	side := func(s ones.NetworkPolicySide) string {
		return strings.ToLower(s.Type) + "/" + s.TenantName + "/" + s.ServiceName
	}
	return side(source) + " -> " + side(destination)
}

// endpointSet returns endpoints sorted and without repeats, a single address
// written without /32, so "10.0.0.5" and "10.0.0.5/32" are the same.
func endpointSet(endpoints []string) []string {
	out := make([]string, 0, len(endpoints))
	for _, e := range endpoints {
		e = strings.TrimSpace(e)
		if p, err := netip.ParsePrefix(e); err == nil && p.IsSingleIP() {
			e = p.Addr().String()
		}
		out = append(out, e)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// endpointDrift says how the endpoints of the ONES policy's service sides
// differ from the spec, or returns "" when they do not.
func endpointDrift(name string, want onesclient.NetworkPolicyRequest, remote *ones.NetworkPolicy) string {
	var parts []string
	for _, s := range []struct {
		which      string
		want, have ones.NetworkPolicySide
	}{{"source", want.Source, remote.Spec.Source}, {"destination", want.Destination, remote.Spec.Destination}} {
		if !strings.EqualFold(s.want.Type, ones.NetworkPolicyTypeService) {
			continue
		}
		have, asked := endpointSet(s.have.Endpoints), endpointSet(s.want.Endpoints)
		var onlyONES, onlySpec []string
		for _, e := range have {
			if !slices.Contains(asked, e) {
				onlyONES = append(onlyONES, e)
			}
		}
		for _, e := range asked {
			if !slices.Contains(have, e) {
				onlySpec = append(onlySpec, e)
			}
		}
		if len(onlyONES) > 0 {
			parts = append(parts, s.which+" only in ONES: "+strings.Join(onlyONES, ", "))
		}
		if len(onlySpec) > 0 {
			parts = append(parts, s.which+" only in the spec: "+strings.Join(onlySpec, ", "))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("the endpoints of ONES network policy %q differ from the spec; %s", name, strings.Join(parts, "; "))
}

// ruleDiff returns, as text, the rules the ONES policy has that the request
// lacks, and those the request has that the ONES policy lacks.
func ruleDiff(want []onesclient.NetworkPolicyRule, remote *ones.NetworkPolicy) (onlyONES, onlySpec []string) {
	var have []string
	asked := make([]string, 0, len(want))
	if remote.Spec.Traffic != nil {
		for _, r := range remote.Spec.Traffic.Rules {
			have = append(have, ruleString(r.Protocol, string(r.Port), string(r.SourcePort), r.Action))
		}
	}
	for _, r := range want {
		asked = append(asked, ruleString(r.Protocol, r.Port, r.SourcePort, r.Action))
	}
	for _, s := range have {
		if !slices.Contains(asked, s) {
			onlyONES = append(onlyONES, s)
		}
	}
	for _, s := range asked {
		if !slices.Contains(have, s) {
			onlySpec = append(onlySpec, s)
		}
	}
	return onlyONES, onlySpec
}

// ruleString writes a rule as text, such as "udp port 8000-8100 sourcePort
// 53 deny". A rule without an action allows, as in ONES.
func ruleString(protocol, port, sourcePort, action string) string {
	s := strings.ToLower(protocol)
	if port != "" {
		s += " port " + port
	}
	if sourcePort != "" {
		s += " sourcePort " + sourcePort
	}
	if action == "" {
		action = ones.NetworkPolicyActionAllow
	}
	return s + " " + strings.ToLower(action)
}

// driftMessage says how the rules of the ONES policy differ from the spec.
func driftMessage(name string, onlyONES, onlySpec []string) string {
	msg := fmt.Sprintf("the rules of ONES network policy %q differ from the spec", name)
	if len(onlyONES) > 0 {
		msg += "; only in ONES: " + strings.Join(onlyONES, ", ")
	}
	if len(onlySpec) > 0 {
		msg += "; only in the spec: " + strings.Join(onlySpec, ", ")
	}
	return msg
}

func sideString(s ones.NetworkPolicySide) string {
	if s.ServiceName != "" {
		return fmt.Sprintf("%s %s/%s", strings.ToLower(s.Type), s.TenantName, s.ServiceName)
	}
	return fmt.Sprintf("%s %s", strings.ToLower(s.Type), s.TenantName)
}

// SetupWithManager sets up the controller with the Manager.
func (r *FabricNetworkPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &onesv1alpha1.FabricNetworkPolicy{}, policyTenantIndex,
		func(o client.Object) []string {
			p := o.(*onesv1alpha1.FabricNetworkPolicy)
			keys := make([]string, 0, 2)
			for _, t := range policyTenants(p) {
				keys = append(keys, p.Spec.Fabric+"/"+t)
			}
			return keys
		}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&onesv1alpha1.FabricNetworkPolicy{}).
		Named("fabricnetworkpolicy").
		WithOptions(controller.Options{MaxConcurrentReconciles: policyWorkers}).
		Complete(r)
}
