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
	"cmp"
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

// ipamReadTimeout bounds all the IPAM calls of one check together. The calls
// only fill status, or switch a fabric to DHCP, so a slow FM must not hold up
// the tenant.
var ipamReadTimeout = 30 * time.Second

// dhcpFabricsEnv is the ones-credentials key that lists the fabrics, by their
// ONES names, whose IPAM the operator switches to DHCP.
const dhcpFabricsEnv = "ONES_IPAM_DHCP_FABRICS"

// dhcpSwitched holds the fabrics this operator process has switched to DHCP,
// or is switching: each listed fabric is switched once after a start, so that
// IPAM turned off in ONES afterwards stays off until the next start.
var dhcpSwitched sync.Map

// recordIPAM fills status.ipam. The pools come with the tenant ONES reported.
// The fabric's mode and the pool's counters take a read each, made when the
// tenant is configured, at the resync interval, while the mode is not known
// yet, or while a switch to DHCP is still to be made. A failed read keeps the
// last values and never affects Ready.
func (r *TenantReconciler) recordIPAM(ctx context.Context, tenant *onesv1alpha1.Tenant, remote *ones.Tenant) {
	ipam := onesv1alpha1.TenantIPAM{}
	if tenant.Status.IPAM != nil {
		ipam = *tenant.Status.IPAM
	}
	ipam.Pool = extraString(remote, "tenantIpPool")
	ipam.DHCPPool = remote.TenantDhcpCidrPool

	switch remote.ConfigStatus {
	case ones.ConfigStatusPass, ones.ConfigStatusBrownField, ones.ConfigStatusSkipped:
		r.readIPAM(ctx, tenant, &ipam)
	default:
		_, switched := dhcpSwitched.Load(tenant.Spec.Fabric)
		if ipam.Mode == "" || (ipam.Mode == onesv1alpha1.IPAMModeOff && dhcpListed(tenant.Spec.Fabric) && !switched) {
			r.readIPAM(ctx, tenant, &ipam)
		}
	}

	if ipam == (onesv1alpha1.TenantIPAM{}) {
		tenant.Status.IPAM = nil
		return
	}
	tenant.Status.IPAM = &ipam
}

// readIPAM reads the fabric's mode and, while IPAM is on, the pool's counters.
func (r *TenantReconciler) readIPAM(ctx context.Context, tenant *onesv1alpha1.Tenant, ipam *onesv1alpha1.TenantIPAM) {
	log := logf.FromContext(ctx)
	fabric, name := tenant.Spec.Fabric, tenant.ONESName()

	ctx, cancel := context.WithTimeout(ctx, ipamReadTimeout)
	defer cancel()
	cfg, err := r.ONES.GetIPAMConfig(ctx, fabric)
	switch {
	case onesclient.IsIPAMUnsupported(err):
		*ipam = onesv1alpha1.TenantIPAM{Pool: ipam.Pool, DHCPPool: ipam.DHCPPool}
		return
	case err != nil:
		log.Info("Could not read the fabric's IPAM configuration; keeping the last one", "fabric", fabric, "error", err.Error())
		ipam.Pool = cmp.Or(ipam.Pool, lastPool(tenant))
		return
	}
	if ipamMode(cfg) == onesv1alpha1.IPAMModeOff && switchToDHCP(ctx, r.ONES, fabric) {
		if c, err := r.ONES.GetIPAMConfig(ctx, fabric); err == nil {
			cfg = c
		}
	}
	ipam.Mode = ipamMode(cfg)
	if ipam.Mode == onesv1alpha1.IPAMModeOff {
		ipam.Allocated, ipam.Allocatable = nil, nil
		return
	}

	pool, err := r.ONES.GetTenantIPPool(ctx, fabric, name)
	switch {
	case err == nil && pool == nil, onesclient.IsIPAMUnsupported(err):
		ipam.Allocated, ipam.Allocatable = nil, nil
	case err != nil:
		log.Info("Could not read the tenant's address pool; keeping the last counts", "fabric", fabric, "tenant", name, "error", err.Error())
		ipam.Pool = cmp.Or(ipam.Pool, lastPool(tenant))
	default:
		ipam.Allocated, ipam.Allocatable = &pool.AllocatedCount, &pool.AllocatableAddressCount
		if ipam.Pool == "" {
			ipam.Pool = pool.Cidr
		}
	}
}

// switchToDHCP turns IPAM on in DHCP mode for a fabric listed in
// ONES_IPAM_DHCP_FABRICS whose IPAM is off, once per operator start, and
// reports whether it did. A refusal is not tried again; any other failure,
// such as a timeout, is at the next read.
func switchToDHCP(ctx context.Context, api onesclient.API, fabric string) bool {
	if !dhcpListed(fabric) {
		return false
	}
	if _, started := dhcpSwitched.LoadOrStore(fabric, true); started {
		return false
	}
	log := logf.FromContext(ctx).WithValues("fabric", fabric)

	err := api.EnableDHCP(ctx, fabric)
	switch {
	case err == nil:
		log.Info("Switched the fabric's IPAM to DHCP, as " + dhcpFabricsEnv + " lists it")
		return true
	case onesclient.IsRefused(err), onesclient.IsIPAMUnsupported(err):
		log.Error(err, "ONES refused to switch the fabric's IPAM to DHCP; not trying again until the operator restarts")
	default:
		dhcpSwitched.Delete(fabric)
		log.Info("Could not switch the fabric's IPAM to DHCP; trying again at the next check", "error", err.Error())
	}
	return false
}

// dhcpListed reports whether ONES_IPAM_DHCP_FABRICS lists the fabric.
func dhcpListed(fabric string) bool {
	listed := strings.FieldsFunc(os.Getenv(dhcpFabricsEnv), func(c rune) bool { return c == ',' || unicode.IsSpace(c) })
	return slices.Contains(listed, fabric)
}

// ipamMode turns FM's IPAM configuration into a mode. With IPAM on, FM enables
// exactly one of static and DHCP.
func ipamMode(c *ones.IpamConfig) onesv1alpha1.IPAMMode {
	switch {
	case !c.EnableIpam:
		return onesv1alpha1.IPAMModeOff
	case c.Dhcp != nil && c.Dhcp.Enabled:
		return onesv1alpha1.IPAMModeDHCP
	case c.Static != nil && c.Static.Enabled:
		return onesv1alpha1.IPAMModeStatic
	}
	return onesv1alpha1.IPAMModeOff
}

// lastPool returns the pool the tenant's status shows, which a failed read
// keeps when the tenant record has none.
func lastPool(t *onesv1alpha1.Tenant) string {
	if t.Status.IPAM == nil {
		return ""
	}
	return t.Status.IPAM.Pool
}

// extraString returns a string field of the tenant record that the SDK does
// not model, such as tenantIpPool, or "".
func extraString(t *ones.Tenant, field string) string {
	s, _ := t.Extra[field].(string)
	return s
}
