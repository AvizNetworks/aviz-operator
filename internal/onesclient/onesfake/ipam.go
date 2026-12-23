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

package onesfake

import (
	"context"
	"maps"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
)

// ipamState holds what the IPAM reads return. A fabric without a config has
// IPAM off, and a tenant without a pool has none, as on a fabric where IPAM was
// never turned on.
type ipamState struct {
	configs map[string]ones.IpamConfig      // fabric
	pools   map[string]ones.IpamPoolSummary // fabric/tenant
	err     error                           // returned by every IPAM read, if set
	// enableErr is what EnableDHCP returns for a fabric, if set.
	enableErr map[string]error
}

// SetIPAMConfig sets how the fabric assigns addresses.
func (f *Fake) SetIPAMConfig(fabric string, c ones.IpamConfig) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipam.configs == nil {
		f.ipam.configs = map[string]ones.IpamConfig{}
	}
	c.FabricName = fabric
	f.ipam.configs[fabric] = c
}

// SetTenantIPPool sets the counters of the tenant's address pool.
func (f *Fake) SetTenantIPPool(fabric, tenant string, p ones.IpamPoolSummary) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipam.pools == nil {
		f.ipam.pools = map[string]ones.IpamPoolSummary{}
	}
	f.ipam.pools[key(fabric, tenant)] = p
}

// SetIPAMError makes every IPAM read fail with err, or succeed again with nil.
func (f *Fake) SetIPAMError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ipam.err = err
}

// SetTenantExtra sets a field of the tenant record that the SDK does not
// model, such as tenantIpPool, as ONES reports it.
func (f *Fake) SetTenantExtra(fabric, tenant, field string, value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tenants[key(fabric, tenant)]
	if !ok {
		return
	}
	extra := make(map[string]any, len(t.Extra)+1)
	maps.Copy(extra, t.Extra)
	extra[field] = value
	t.Extra = extra
}

// SetTenantDHCPPool sets the range the tenant's DHCP server leases from.
func (f *Fake) SetTenantDHCPPool(fabric, tenant, cidr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tenants[key(fabric, tenant)]; ok {
		t.TenantDhcpCidrPool = cidr
	}
}

// SetEnableDHCPError makes EnableDHCP for the fabric fail with err, or succeed
// again with nil.
func (f *Fake) SetEnableDHCPError(fabric string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipam.enableErr == nil {
		f.ipam.enableErr = map[string]error{}
	}
	f.ipam.enableErr[fabric] = err
}

// EnableDHCP turns the fabric's IPAM on in DHCP mode, keeping its lease time.
func (f *Fake) EnableDHCP(_ context.Context, fabric string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("EnableDHCP %s", fabric)
	if err := f.ipam.enableErr[fabric]; err != nil {
		return err
	}
	if f.ipam.configs == nil {
		f.ipam.configs = map[string]ones.IpamConfig{}
	}
	c := f.ipam.configs[fabric]
	dhcp := ones.IpamDhcpConfig{Enabled: true}
	if c.Dhcp != nil {
		dhcp.LeaseTimeSeconds = c.Dhcp.LeaseTimeSeconds
	}
	f.ipam.configs[fabric] = ones.IpamConfig{FabricName: fabric, EnableIpam: true, Static: &ones.IpamStaticConfig{}, Dhcp: &dhcp}
	return nil
}

func (f *Fake) GetIPAMConfig(_ context.Context, fabric string) (*ones.IpamConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipam.err != nil {
		return nil, f.ipam.err
	}
	c, ok := f.ipam.configs[fabric]
	if !ok {
		c = ones.IpamConfig{FabricName: fabric, Static: &ones.IpamStaticConfig{}, Dhcp: &ones.IpamDhcpConfig{}}
	}
	return &c, nil
}

func (f *Fake) GetTenantIPPool(_ context.Context, fabric, tenant string) (*ones.IpamPoolSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipam.err != nil {
		return nil, f.ipam.err
	}
	p, ok := f.ipam.pools[key(fabric, tenant)]
	if !ok {
		return nil, nil
	}
	return &p, nil
}
