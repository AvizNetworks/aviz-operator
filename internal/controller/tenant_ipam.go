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
	"time"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

// ipamReadTimeout bounds each IPAM read. The reads only fill status, so a slow
// FM must not hold up the tenant.
const ipamReadTimeout = 30 * time.Second

// recordIPAM fills status.ipam. The pools come with the tenant ONES reported.
// The fabric's mode and the pool's counters take a read each, made when the
// tenant is configured, at the resync interval, or while the mode is not
// known yet. A failed read keeps the last values and never affects Ready.
func (r *TenantReconciler) recordIPAM(ctx context.Context, tenant *onesv1alpha1.Tenant, remote *ones.Tenant) {
	ipam := onesv1alpha1.TenantIPAM{}
	if tenant.Status.IPAM != nil {
		ipam = *tenant.Status.IPAM
	}
	if pool := extraString(remote, "tenantIpPool"); pool != "" {
		ipam.Pool = pool
	}
	ipam.DHCPPool = remote.TenantDhcpCidrPool

	switch remote.ConfigStatus {
	case ones.ConfigStatusPass, ones.ConfigStatusBrownField, ones.ConfigStatusSkipped:
		r.readIPAM(ctx, tenant, &ipam)
	default:
		if ipam.Mode == "" {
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

	cctx, cancel := context.WithTimeout(ctx, ipamReadTimeout)
	defer cancel()
	cfg, err := r.ONES.GetIPAMConfig(cctx, fabric)
	switch {
	case onesclient.IsIPAMUnsupported(err):
		*ipam = onesv1alpha1.TenantIPAM{Pool: ipam.Pool, DHCPPool: ipam.DHCPPool}
		return
	case err != nil:
		log.Info("Could not read the fabric's IPAM configuration; keeping the last one", "fabric", fabric, "error", err.Error())
		return
	}
	ipam.Mode = ipamMode(cfg)
	if ipam.Mode == onesv1alpha1.IPAMModeOff {
		ipam.Allocated, ipam.Allocatable = nil, nil
		return
	}

	pctx, cancel := context.WithTimeout(ctx, ipamReadTimeout)
	defer cancel()
	pool, err := r.ONES.GetTenantIPPool(pctx, fabric, name)
	switch {
	case err == nil && pool == nil, onesclient.IsIPAMUnsupported(err):
		ipam.Allocated, ipam.Allocatable = nil, nil
	case err != nil:
		log.Info("Could not read the tenant's address pool; keeping the last counts", "fabric", fabric, "tenant", name, "error", err.Error())
	default:
		ipam.Allocated, ipam.Allocatable = &pool.AllocatedCount, &pool.AllocatableAddressCount
		if ipam.Pool == "" {
			ipam.Pool = pool.Cidr
		}
	}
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

// extraString returns a string field of the tenant record that the SDK does
// not model, such as tenantIpPool, or "".
func extraString(t *ones.Tenant, field string) string {
	s, _ := t.Extra[field].(string)
	return s
}
