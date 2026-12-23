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
	"os"
	"testing"
	"time"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones_gfx"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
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

		By("dropping the tenant's pool in ONES, which clears it")
		fakeAPI.SetTenantExtra("ipam-fab1", "ipam-a", "tenantIpPool", nil)
		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeOff}))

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

	It("switches a listed fabric with IPAM off to DHCP once, and leaves it off if ONES turns it off again", func() {
		listDHCPFabrics("ipam-fab4")
		t := newTenant("ipam-d", "ipam-fab4")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeDHCP}))
		Expect(enableDHCPCalls("ipam-fab4")).To(Equal(1))

		By("turning IPAM off in ONES")
		fakeAPI.SetIPAMConfig("ipam-fab4", ones.IpamConfig{Static: &ones.IpamStaticConfig{}, Dhcp: &ones.IpamDhcpConfig{}})
		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeOff}))
		Consistently(func() int { return enableDHCPCalls("ipam-fab4") }, 3*resyncInterval, interval).Should(Equal(1))

		Expect(k8sClient.Delete(ctx, t)).To(Succeed())
		Eventually(gone(t), timeout, interval).Should(BeTrue())
	})

	It("leaves a fabric that is not listed, and a listed fabric in Static mode, as they are", func() {
		listDHCPFabrics("ipam-fab6")
		fakeAPI.SetIPAMConfig("ipam-fab6", ones.IpamConfig{EnableIpam: true, Static: &ones.IpamStaticConfig{Enabled: true}, Dhcp: &ones.IpamDhcpConfig{}})
		off, static := newTenant("ipam-e", "ipam-fab5"), newTenant("ipam-f", "ipam-fab6")
		Expect(k8sClient.Create(ctx, off)).To(Succeed())
		Expect(k8sClient.Create(ctx, static)).To(Succeed())
		Eventually(tenantIPAM(off), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeOff}))
		Eventually(tenantIPAM(static), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeStatic}))
		Consistently(func() int { return enableDHCPCalls("ipam-fab5") + enableDHCPCalls("ipam-fab6") }, 3*resyncInterval, interval).Should(BeZero())

		Expect(k8sClient.Delete(ctx, off)).To(Succeed())
		Expect(k8sClient.Delete(ctx, static)).To(Succeed())
		Eventually(gone(off), timeout, interval).Should(BeTrue())
		Eventually(gone(static), timeout, interval).Should(BeTrue())
	})

	It("tries the switch again after a failure ONES did not answer, but not after a refusal", func() {
		listDHCPFabrics("ipam-fab7 ipam-fab8")
		refusal := &ones.ConflictError{APIError: ones_gfx.APIError{StatusCode: 409, Message: "FABRIC_NOT_EXTERNALLY_MANAGED"}}
		fakeAPI.SetEnableDHCPError("ipam-fab7", refusal)
		fakeAPI.SetEnableDHCPError("ipam-fab8", errors.New("FM is down"))
		refused, failed := newTenant("ipam-g", "ipam-fab7"), newTenant("ipam-h", "ipam-fab8")
		Expect(k8sClient.Create(ctx, refused)).To(Succeed())
		Expect(k8sClient.Create(ctx, failed)).To(Succeed())

		Eventually(func() int { return enableDHCPCalls("ipam-fab8") }, timeout, interval).Should(BeNumerically(">=", 2))
		fakeAPI.SetEnableDHCPError("ipam-fab8", nil)
		Eventually(tenantIPAM(failed), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeDHCP}))

		Expect(enableDHCPCalls("ipam-fab7")).To(Equal(1))
		Consistently(func() int { return enableDHCPCalls("ipam-fab7") }, 3*resyncInterval, interval).Should(Equal(1))
		Expect(tenantIPAM(refused)()).To(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeOff}))
		Expect(readyReason(refused, func() []metav1.Condition { return refused.Status.Conditions })()).To(Equal(reasonReady))

		Expect(k8sClient.Delete(ctx, refused)).To(Succeed())
		Expect(k8sClient.Delete(ctx, failed)).To(Succeed())
		Eventually(gone(refused), timeout, interval).Should(BeTrue())
		Eventually(gone(failed), timeout, interval).Should(BeTrue())
	})

	It("tries the switch again for a tenant ONES has not configured yet", func() {
		// ONES leaves a new tenant NotStarted until servers attach.
		fakeAPI.SetConfigStatus(ones.ConfigStatusNotStarted)
		DeferCleanup(fakeAPI.SetConfigStatus, ones.ConfigStatusPass)
		listDHCPFabrics("ipam-fab9")
		fakeAPI.SetEnableDHCPError("ipam-fab9", errors.New("FM is down"))
		t := newTenant("ipam-i", "ipam-fab9")
		Expect(k8sClient.Create(ctx, t)).To(Succeed())

		Eventually(func() int { return enableDHCPCalls("ipam-fab9") }, timeout, interval).Should(BeNumerically(">=", 2))
		fakeAPI.SetEnableDHCPError("ipam-fab9", nil)
		Eventually(tenantIPAM(t), timeout, interval).Should(Equal(&onesv1alpha1.TenantIPAM{Mode: onesv1alpha1.IPAMModeDHCP}))
		Expect(readyReason(t, func() []metav1.Condition { return t.Status.Conditions })()).To(Equal(reasonConfiguring))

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

// listDHCPFabrics sets ONES_IPAM_DHCP_FABRICS for one test.
func listDHCPFabrics(fabrics string) {
	Expect(os.Setenv(dhcpFabricsEnv, fabrics)).To(Succeed())
	DeferCleanup(os.Unsetenv, dhcpFabricsEnv)
}

// enableDHCPCalls counts the fake ONES's EnableDHCP calls for the fabric.
func enableDHCPCalls(fabric string) int {
	n := 0
	for _, c := range fakeAPI.Calls() {
		if c == "EnableDHCP "+fabric {
			n++
		}
	}
	return n
}

var _ = Describe("ipamMode", func() {
	It("reads FM's IPAM configuration", func() {
		Expect(ipamMode(&ones.IpamConfig{})).To(Equal(onesv1alpha1.IPAMModeOff))
		Expect(ipamMode(&ones.IpamConfig{Dhcp: &ones.IpamDhcpConfig{Enabled: true}})).To(Equal(onesv1alpha1.IPAMModeOff))
		Expect(ipamMode(&ones.IpamConfig{EnableIpam: true, Dhcp: &ones.IpamDhcpConfig{Enabled: true}})).To(Equal(onesv1alpha1.IPAMModeDHCP))
		Expect(ipamMode(&ones.IpamConfig{EnableIpam: true, Static: &ones.IpamStaticConfig{Enabled: true}})).To(Equal(onesv1alpha1.IPAMModeStatic))
	})
})

// slowIPAM is a ONES whose IPAM calls each take delay to answer. The fabric's
// IPAM is off until the switch turns it on.
type slowIPAM struct {
	onesclient.API
	delay time.Duration
	on    bool
}

func (s *slowIPAM) wait(ctx context.Context) error {
	select {
	case <-time.After(s.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *slowIPAM) GetIPAMConfig(ctx context.Context, _ string) (*ones.IpamConfig, error) {
	if err := s.wait(ctx); err != nil {
		return nil, err
	}
	return &ones.IpamConfig{EnableIpam: s.on, Dhcp: &ones.IpamDhcpConfig{Enabled: s.on}}, nil
}

func (s *slowIPAM) EnableDHCP(ctx context.Context, _ string) error {
	if err := s.wait(ctx); err != nil {
		return err
	}
	s.on = true
	return nil
}

func (s *slowIPAM) GetTenantIPPool(ctx context.Context, _, _ string) (*ones.IpamPoolSummary, error) {
	if err := s.wait(ctx); err != nil {
		return nil, err
	}
	return &ones.IpamPoolSummary{}, nil
}

// All the IPAM calls of one check share one deadline, so a slow FM holds up
// the tenant's status for at most that long.
func TestIPAMCallsShareOneDeadline(t *testing.T) {
	const fabric = "ipam-slow"
	t.Setenv(dhcpFabricsEnv, fabric)
	t.Cleanup(func() { dhcpSwitched.Delete(fabric) })
	defer func(d time.Duration) { ipamReadTimeout = d }(ipamReadTimeout)
	ipamReadTimeout = 300 * time.Millisecond

	r := &TenantReconciler{ONES: &slowIPAM{delay: 200 * time.Millisecond}}
	tenant := &onesv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "slow"}, Spec: onesv1alpha1.TenantSpec{Fabric: fabric}}
	start := time.Now()
	r.recordIPAM(t.Context(), tenant, &ones.Tenant{ConfigStatus: ones.ConfigStatusPass})
	if took := time.Since(start); took > 2*ipamReadTimeout {
		t.Errorf("the IPAM calls took %v, want at most about %v", took, ipamReadTimeout)
	}
}
