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
	"errors"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

// The tenants' address pools in these tests.
const (
	ipamPoolA = "192.6.64.0/18"
	ipamPoolB = "192.7.64.0/18"
)

var _ = Describe("Tenant IPAM status", func() {
	tenantIPAM := func(t *onesv1alpha1.Tenant) func() *onesv1alpha1.TenantIPAM {
		return func() *onesv1alpha1.TenantIPAM {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(t), t); err != nil {
				return nil
			}
			return t.Status.IPAM
		}
	}
	count := func(n int64) *int64 { return &n }
	dhcpOn := ones.IpamConfig{EnableIpam: true, Static: &ones.IpamStaticConfig{}, Dhcp: &ones.IpamDhcpConfig{Enabled: true}}

	It("shows the pool and mode Off on a fabric with IPAM off, and the counts once it is on", func() {
		t := newTenant("ipam-a", "ipam-fab1")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		fakeAPI.SetTenantExtra("ipam-fab1", "ipam-a", "tenantIpPool", ipamPoolA)

		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{
			Mode: onesv1alpha1.IPAMModeOff, Pool: ipamPoolA,
		}))

		fakeAPI.SetIPAMConfig("ipam-fab1", dhcpOn)
		fakeAPI.SetTenantIPPool("ipam-fab1", "ipam-a", ones.IpamPoolSummary{
			Cidr: ipamPoolA, AllocatableAddressCount: 16382, AllocatedCount: 12,
		})
		fakeAPI.SetTenantDHCPPool("ipam-fab1", "ipam-a", "192.6.96.0/19")
		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{
			Mode: onesv1alpha1.IPAMModeDHCP, Pool: ipamPoolA, DHCPPool: "192.6.96.0/19",
			Allocated: count(12), Allocatable: count(16382),
		}))

		By("turning IPAM off again, which clears the counts")
		fakeAPI.SetIPAMConfig("ipam-fab1", ones.IpamConfig{Static: &ones.IpamStaticConfig{}, Dhcp: &ones.IpamDhcpConfig{}})
		fakeAPI.SetTenantDHCPPool("ipam-fab1", "ipam-a", "")
		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{
			Mode: onesv1alpha1.IPAMModeOff, Pool: ipamPoolA,
		}))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("keeps the last values and stays Ready when the IPAM reads fail", func() {
		t := newTenant("ipam-b", "ipam-fab2")
		fakeAPI.SetIPAMConfig("ipam-fab2", dhcpOn)
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(readyReason(t, func() []metav1.Condition { return t.Status.Conditions }), timeout, interval).Should(Equal(reasonReady))
		fakeAPI.SetTenantIPPool("ipam-fab2", "ipam-b", ones.IpamPoolSummary{
			Cidr: ipamPoolB, AllocatableAddressCount: 100, AllocatedCount: 3,
		})
		want := &onesv1alpha1.TenantIPAM{
			Mode: onesv1alpha1.IPAMModeDHCP, Pool: ipamPoolB, Allocated: count(3), Allocatable: count(100),
		}
		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(want))

		fakeAPI.SetIPAMError(errors.New("FM is down"))
		DeferCleanup(func() { fakeAPI.SetIPAMError(nil) })
		fakeAPI.SetTenantIPPool("ipam-fab2", "ipam-b", ones.IpamPoolSummary{Cidr: ipamPoolB, AllocatedCount: 99})
		Consistently(tenantIPAM(t), 3*resyncInterval, interval).Should(Equal(want))
		Expect(readyReason(t, func() []metav1.Condition { return t.Status.Conditions })()).To(Equal(reasonReady))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("reads no counts for a tenant without a pool", func() {
		t := newTenant("ipam-c", "ipam-fab3")
		fakeAPI.SetIPAMConfig("ipam-fab3", dhcpOn)
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeDHCP}))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})
})

var _ = Describe("ipamMode", func() {
	It("reads FM's IPAM configuration", func() {
		Expect(ipamMode(&ones.IpamConfig{})).To(Equal(onesv1alpha1.IPAMModeOff))
		Expect(ipamMode(&ones.IpamConfig{Dhcp: &ones.IpamDhcpConfig{Enabled: true}})).To(Equal(onesv1alpha1.IPAMModeOff))
		Expect(ipamMode(&ones.IpamConfig{EnableIpam: true, Dhcp: &ones.IpamDhcpConfig{Enabled: true}})).To(Equal(onesv1alpha1.IPAMModeDHCP))
		Expect(ipamMode(&ones.IpamConfig{EnableIpam: true, Static: &ones.IpamStaticConfig{Enabled: true}})).To(Equal(onesv1alpha1.IPAMModeStatic))
	})
})
