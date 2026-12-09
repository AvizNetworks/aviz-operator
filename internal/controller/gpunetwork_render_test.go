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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

const (
	testMaster = "ens34"
	goldCPU    = "192.6.0.0/16"
)

// goldStatus is the live gold-k8s tenant on the lab's ONES.
func goldStatus() *onesv1alpha1.TenantStatus {
	return &onesv1alpha1.TenantStatus{VlanID: new(106), VlanSubnetCPU: goldCPU, VlanSubnetStorage: "10.3.13.32/27"}
}

func gpuNet(spec onesv1alpha1.GPUNetworkSpec) *onesv1alpha1.GPUNetwork {
	if spec.TenantRef == "" {
		spec.TenantRef = "gold-k8s"
	}
	if spec.Master == "" {
		spec.Master = testMaster
	}
	return &onesv1alpha1.GPUNetwork{ObjectMeta: metav1.ObjectMeta{Name: "gold-backend"}, Spec: spec}
}

func TestRenderGPUNetwork(t *testing.T) {
	cases := []struct {
		name       string
		spec       onesv1alpha1.GPUNetworkSpec
		status     *onesv1alpha1.TenantStatus
		wantConfig string
		wantMaster string
		wantRange  string
		wantErr    string
	}{{
		name:       "defaults: macvlan, tagged, CPU subnet, gateway excluded",
		status:     goldStatus(),
		wantConfig: `{"cniVersion":"0.3.1","ipam":{"exclude":["192.6.0.1/32"],"range":"192.6.0.0/16","type":"whereabouts"},"master":"ens34.106","mode":"bridge","name":"gold-backend","type":"macvlan"}`,
		wantMaster: "ens34.106", wantRange: goldCPU,
	}, {
		name:   "storage subnet, ipvlan, untagged, mtu, explicit exclude and gateway",
		status: goldStatus(),
		spec: onesv1alpha1.GPUNetworkSpec{
			Subnet: onesv1alpha1.GPUNetworkSubnetStorage, CNI: onesv1alpha1.GPUNetworkCNIIpvlan,
			VLANMode: onesv1alpha1.VLANModeUntagged, MTU: new(9000), NetworkName: "gold-storage",
			IPAM: onesv1alpha1.GPUNetworkIPAM{Exclude: []string{"10.3.13.33/32", "10.3.13.62/31"}, Gateway: "10.3.13.33"},
		},
		wantConfig: `{"cniVersion":"0.3.1","ipam":{"exclude":["10.3.13.33/32","10.3.13.62/31"],"gateway":"10.3.13.33","range":"10.3.13.32/27","type":"whereabouts"},"master":"ens34","mode":"l2","mtu":9000,"name":"gold-storage","type":"ipvlan"}`,
		wantMaster: "ens34", wantRange: "10.3.13.32/27",
	}, {
		name:       "a range that leaves out the gateway excludes nothing by default",
		status:     goldStatus(),
		spec:       onesv1alpha1.GPUNetworkSpec{IPAM: onesv1alpha1.GPUNetworkIPAM{Range: "192.6.10.0/24"}},
		wantConfig: `{"cniVersion":"0.3.1","ipam":{"range":"192.6.10.0/24","type":"whereabouts"},"master":"ens34.106","mode":"bridge","name":"gold-backend","type":"macvlan"}`,
		wantMaster: "ens34.106", wantRange: "192.6.10.0/24",
	}, {
		name:    "range outside the subnet",
		status:  goldStatus(),
		spec:    onesv1alpha1.GPUNetworkSpec{IPAM: onesv1alpha1.GPUNetworkIPAM{Range: "192.7.0.0/24"}},
		wantErr: "not inside the tenant CPU subnet",
	}, {
		name:    "range wider than the subnet",
		status:  goldStatus(),
		spec:    onesv1alpha1.GPUNetworkSpec{IPAM: onesv1alpha1.GPUNetworkIPAM{Range: "192.0.0.0/8"}},
		wantErr: "not inside",
	}, {
		name:    "gateway outside the subnet",
		status:  goldStatus(),
		spec:    onesv1alpha1.GPUNetworkSpec{IPAM: onesv1alpha1.GPUNetworkIPAM{Gateway: "10.0.0.1"}},
		wantErr: "ipam.gateway",
	}, {
		name:    "tagged without a VLAN",
		status:  &onesv1alpha1.TenantStatus{VlanSubnetCPU: goldCPU},
		wantErr: "reports none",
	}, {
		name:    "no storage subnet",
		status:  &onesv1alpha1.TenantStatus{VlanID: new(106), VlanSubnetCPU: goldCPU},
		spec:    onesv1alpha1.GPUNetworkSpec{Subnet: onesv1alpha1.GPUNetworkSubnetStorage},
		wantErr: "no Storage subnet",
	}, {
		name:    "VLAN subinterface name too long",
		status:  goldStatus(),
		spec:    onesv1alpha1.GPUNetworkSpec{Master: "enp129s0f1np1"},
		wantErr: "longer than 15",
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := renderGPUNetwork(gpuNet(c.spec), c.status)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Config != c.wantConfig {
				t.Errorf("config\n got %s\nwant %s", got.Config, c.wantConfig)
			}
			if got.Master != c.wantMaster || got.Range != c.wantRange {
				t.Errorf("master, range = %s, %s; want %s, %s", got.Master, got.Range, c.wantMaster, c.wantRange)
			}
		})
	}
}
