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
	"encoding/json"
	"fmt"
	"net/netip"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// maxIfName is the Linux limit on an interface name (IFNAMSIZ - 1).
const maxIfName = 15

// renderedNetwork is what a GPUNetwork turns into for one Tenant status.
type renderedNetwork struct {
	Config string // the NetworkAttachmentDefinition's spec.config
	Master string
	VlanID *int
	Subnet string
	Range  string
}

// renderGPUNetwork builds the Multus CNI config for gn from the tenant's ONES
// status. It is pure, so every rule is unit tested without a cluster. An error
// means the spec cannot work with this tenant and is reported as InvalidSpec.
func renderGPUNetwork(gn *onesv1alpha1.GPUNetwork, ts *onesv1alpha1.TenantStatus) (*renderedNetwork, error) {
	spec := gn.Spec

	subnetName := spec.Subnet
	if subnetName == "" {
		subnetName = onesv1alpha1.GPUNetworkSubnetCPU
	}
	subnetStr := ts.VlanSubnetCPU
	if subnetName == onesv1alpha1.GPUNetworkSubnetStorage {
		subnetStr = ts.VlanSubnetStorage
	}
	if subnetStr == "" {
		return nil, fmt.Errorf("tenant reports no %s subnet", subnetName)
	}
	subnet, err := netip.ParsePrefix(subnetStr)
	if err != nil {
		return nil, fmt.Errorf("tenant %s subnet %q: %v", subnetName, subnetStr, err)
	}
	subnet = subnet.Masked()

	rng := subnet
	if spec.IPAM.Range != "" {
		if rng, err = netip.ParsePrefix(spec.IPAM.Range); err != nil {
			return nil, fmt.Errorf("ipam.range %q: %v", spec.IPAM.Range, err)
		}
		rng = rng.Masked()
		if !within(rng, subnet) {
			return nil, fmt.Errorf("ipam.range %s is not inside the tenant %s subnet %s", rng, subnetName, subnet)
		}
	}

	exclude := spec.IPAM.Exclude
	if exclude == nil {
		// Leave the subnet's first address for the gateway.
		gw := subnet.Addr().Next()
		if rng.Contains(gw) {
			exclude = []string{netip.PrefixFrom(gw, gw.BitLen()).String()}
		}
	}
	for _, e := range exclude {
		p, err := netip.ParsePrefix(e)
		if err != nil {
			return nil, fmt.Errorf("ipam.exclude %q: %v", e, err)
		}
		if !within(p.Masked(), subnet) {
			return nil, fmt.Errorf("ipam.exclude %s is not inside the tenant %s subnet %s", e, subnetName, subnet)
		}
	}

	if spec.IPAM.Gateway != "" {
		gw, err := netip.ParseAddr(spec.IPAM.Gateway)
		if err != nil {
			return nil, fmt.Errorf("ipam.gateway %q: %v", spec.IPAM.Gateway, err)
		}
		if !subnet.Contains(gw) {
			return nil, fmt.Errorf("ipam.gateway %s is not inside the tenant %s subnet %s", gw, subnetName, subnet)
		}
	}

	master := spec.Master
	if spec.VLANMode != onesv1alpha1.VLANModeUntagged {
		if ts.VlanID == nil {
			return nil, fmt.Errorf("vlanMode Tagged needs a VLAN, and the tenant reports none")
		}
		if v := *ts.VlanID; v < 1 || v > 4094 {
			return nil, fmt.Errorf("tenant VLAN %d is outside 1-4094", v)
		}
		master = fmt.Sprintf("%s.%d", spec.Master, *ts.VlanID)
	}
	if len(master) > maxIfName {
		return nil, fmt.Errorf("interface name %q is longer than %d characters", master, maxIfName)
	}

	ipam := map[string]any{"type": "whereabouts", "range": rng.String()}
	if len(exclude) > 0 {
		ipam["exclude"] = exclude
	}
	if spec.IPAM.Gateway != "" {
		ipam["gateway"] = spec.IPAM.Gateway
	}

	cni := spec.CNI
	if cni == "" {
		cni = onesv1alpha1.GPUNetworkCNIMacvlan
	}
	conf := map[string]any{
		"cniVersion": "0.3.1",
		"name":       gn.NADName(),
		"type":       string(cni),
		"master":     master,
		"ipam":       ipam,
	}
	switch cni {
	case onesv1alpha1.GPUNetworkCNIMacvlan:
		conf["mode"] = "bridge"
	case onesv1alpha1.GPUNetworkCNIIpvlan:
		conf["mode"] = "l2"
	}
	if spec.MTU != nil {
		conf["mtu"] = *spec.MTU
	}
	b, err := json.Marshal(conf) // map keys are sorted, so the output is stable
	if err != nil {
		return nil, err
	}

	var vlan *int
	if ts.VlanID != nil {
		v := *ts.VlanID
		vlan = &v
	}
	return &renderedNetwork{Config: string(b), Master: master, VlanID: vlan, Subnet: subnet.String(), Range: rng.String()}, nil
}

// within reports whether prefix inner lies entirely inside outer.
func within(inner, outer netip.Prefix) bool {
	return inner.Addr().Is4() == outer.Addr().Is4() && inner.Bits() >= outer.Bits() && outer.Contains(inner.Addr())
}
