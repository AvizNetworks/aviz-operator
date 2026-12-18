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

// NetworkPolicyRequest is a network policy to create.
type NetworkPolicyRequest struct {
	Name        string
	Source      ones.NetworkPolicySide
	Destination ones.NetworkPolicySide
	// Rules limit the traffic the policy covers; with none it covers all
	// traffic.
	Rules []NetworkPolicyRule
}

// NetworkPolicyRule is one traffic rule, in the form FM takes: protocol tcp,
// udp or icmp; a port or range such as "443" or "8000-8080"; action allow or
// deny. It is the operator's own type, not the SDK's, so that the spec hash
// the controller keeps does not change when the SDK does.
type NetworkPolicyRule struct {
	Protocol   string `json:"protocol"`
	Port       string `json:"port,omitempty"`
	SourcePort string `json:"sourcePort,omitempty"`
	Action     string `json:"action"`
}

// GetNetworkPolicy returns nil, nil when the policy, or the fabric, does not
// exist. FM has no read by name, so it reads the fabric's list.
func (o *Client) GetNetworkPolicy(ctx context.Context, fabric, name string) (*ones.NetworkPolicy, error) {
	var l *ones.NetworkPolicyList
	err := o.call(func(c *ones.Client) (err error) {
		l, err = ones.ListNetworkPolicies(ctx, c, fabric)
		return err
	})
	if IsNotFound(err) {
		if routeMissing(err) {
			return nil, errNetworkPoliciesUnsupported
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if l == nil {
		return nil, fmt.Errorf("ONES answered the network policy list for %s with no content", fabric)
	}
	for i := range l.Policies {
		if l.Policies[i].Policy.Name == name {
			return &l.Policies[i], nil
		}
	}
	return nil, nil
}

// IsNetworkPoliciesUnsupported reports whether err says that the Fabric
// Manager has no network policy API.
func IsNetworkPoliciesUnsupported(err error) bool {
	return errors.Is(err, errNetworkPoliciesUnsupported)
}

// errNetworkPoliciesUnsupported is returned when FM has no network policy API.
var errNetworkPoliciesUnsupported = errors.New("this ONES Fabric Manager has no network policy API")

// CreateNetworkPolicy creates the policy, with its rules.
func (o *Client) CreateNetworkPolicy(ctx context.Context, fabric string, req NetworkPolicyRequest, idempotencyKey string) error {
	r := ones.NetworkPolicyRequest{
		FabricName:  fabric,
		PolicyName:  req.Name,
		Source:      req.Source,
		Destination: req.Destination,
	}
	for _, rule := range req.Rules {
		r.Rules = append(r.Rules, ones.NetworkPolicyRule{
			Protocol:   rule.Protocol,
			Port:       ones.NetworkPolicyPort(rule.Port),
			SourcePort: ones.NetworkPolicyPort(rule.SourcePort),
			Action:     rule.Action,
		})
	}
	return o.call(func(c *ones.Client) error {
		_, err := ones.CreateNetworkPolicyWith(ctx, c, r, ones.WithIdempotencyKey(idempotencyKey))
		return err
	})
}

func (o *Client) DeleteNetworkPolicy(ctx context.Context, fabric, name string) error {
	return o.call(func(c *ones.Client) error {
		_, err := ones.DeleteNetworkPolicy(ctx, c, fabric, name)
		return err
	})
}
