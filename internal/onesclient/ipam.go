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

package onesclient

import (
	"context"
	"errors"
	"fmt"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
)

// The IPAM reads go to FM's own port, as the SDK routes them. The operator
// never changes IPAM: it is a fabric-wide setting, made in ONES.

// GetIPAMConfig returns how the fabric assigns server addresses.
func (o *Client) GetIPAMConfig(ctx context.Context, fabric string) (*ones.IpamConfig, error) {
	var c *ones.IpamConfig
	err := o.call(func(cl *ones.Client) (err error) {
		c, err = ones.GetIpamConfig(ctx, cl, fabric)
		return err
	})
	if routeMissing(err) {
		return nil, errIPAMUnsupported
	}
	if err == nil && c == nil {
		return nil, fmt.Errorf("ONES answered the IPAM configuration of %s with no content", fabric)
	}
	return c, err
}

// GetTenantIPPool returns the counters of the tenant's address pool, or nil,
// nil when the tenant has none (IPAM_NOT_CONFIGURED). It asks for one
// allocation only: the counters come with every page.
func (o *Client) GetTenantIPPool(ctx context.Context, fabric, tenant string) (*ones.IpamPoolSummary, error) {
	var l *ones.TenantIPList
	err := o.call(func(cl *ones.Client) (err error) {
		l, err = ones.GetTenantIps(ctx, cl, fabric, tenant, 0, 1, "")
		return err
	})
	switch {
	case routeMissing(err):
		return nil, errIPAMUnsupported
	case errorCode(err) == "IPAM_NOT_CONFIGURED":
		return nil, nil
	case err != nil:
		return nil, err
	case l == nil:
		return nil, fmt.Errorf("ONES answered the address list of tenant %s with no content", tenant)
	}
	return &l.Pool, nil
}

// IsIPAMUnsupported reports whether err says that the Fabric Manager has no
// IPAM API.
func IsIPAMUnsupported(err error) bool { return errors.Is(err, errIPAMUnsupported) }

// errIPAMUnsupported is returned when FM has no IPAM API.
var errIPAMUnsupported = errors.New("this ONES Fabric Manager has no IPAM API")

func (unconfigured) GetIPAMConfig(context.Context, string) (*ones.IpamConfig, error) {
	return nil, ErrNotConfigured
}
func (unconfigured) GetTenantIPPool(context.Context, string, string) (*ones.IpamPoolSummary, error) {
	return nil, ErrNotConfigured
}
