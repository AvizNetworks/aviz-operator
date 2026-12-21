//go:build ones

/*
Copyright 2026.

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

// Package ones runs the operator against a real ONES Fabric Manager. It
// creates a test tenant, attaches a server with a GPUAllocation and then with a
// ServerAllocation, peers the tenant with a VPC, and removes it all again,
// checking ONES after every step. Run it with
// `make test-ones`; see README.md for the settings.
package ones

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/controller"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
)

const (
	namespace = "default"
	// A ONES call such as attaching a server can take over a minute, and the
	// controllers poll every 15 seconds.
	timeout  = 6 * time.Minute
	interval = 5 * time.Second
)

var (
	ctx       context.Context
	cancel    context.CancelFunc
	mgrDone   chan struct{}
	testEnv   *envtest.Environment
	k8sClient client.Client
	onesAPI   *onesclient.Client

	fabric, server, peerVPC string
	tenantName              string
)

func TestONES(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Real ONES Suite")
}

func requiredEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		Fail(fmt.Sprintf("set %s; see the real ONES test in README.md", name))
	}
	return v
}

var _ = BeforeSuite(func() {
	logf.SetLogger(zap.New(zap.WriteTo(GinkgoWriter), zap.UseDevMode(true)))
	ctx, cancel = context.WithCancel(context.Background())

	fabric = requiredEnv("ONES_TEST_FABRIC")
	server = requiredEnv("ONES_TEST_SERVER")
	peerVPC = os.Getenv("ONES_TEST_PEER_VPC")
	// ONES tenant names have at most 12 characters.
	tenantName = fmt.Sprintf("e2e-%04d", rand.IntN(10000))

	cfg, err := onesclient.ConfigFromEnv()
	Expect(err).NotTo(HaveOccurred())
	onesAPI, err = onesclient.New(cfg)
	Expect(err).NotTo(HaveOccurred())
	Expect(onesAPI.Ping(ctx)).To(Succeed(), "ONES must be reachable")
	t, err := onesAPI.GetTenant(ctx, fabric, tenantName)
	Expect(err).NotTo(HaveOccurred())
	Expect(t).To(BeNil(), "tenant %s already exists in ONES", tenantName)

	Expect(onesv1alpha1.AddToScheme(scheme.Scheme)).To(Succeed())
	testEnv = &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	restCfg, err := testEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	k8sClient, err = client.New(restCfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())

	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		Scheme:  scheme.Scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	Expect(err).NotTo(HaveOccurred())
	c, s := mgr.GetClient(), mgr.GetScheme()
	Expect((&controller.TenantReconciler{Client: c, Scheme: s, ONES: onesAPI}).SetupWithManager(mgr)).To(Succeed())
	Expect((&controller.GPUAllocationReconciler{Client: c, Scheme: s, ONES: onesAPI}).SetupWithManager(mgr)).To(Succeed())
	Expect((&controller.ServerAllocationReconciler{Client: c, Scheme: s, ONES: onesAPI}).SetupWithManager(mgr)).To(Succeed())
	Expect((&controller.VPCPeeringReconciler{Client: c, Scheme: s, ONES: onesAPI}).SetupWithManager(mgr)).To(Succeed())
	mgrDone = make(chan struct{})
	go func() {
		defer GinkgoRecover()
		defer close(mgrDone)
		Expect(mgr.Start(ctx)).To(Succeed())
	}()
	GinkgoWriter.Printf("test tenant %s on fabric %s, server %s\n", tenantName, fabric, server)
})

var _ = AfterSuite(func() {
	// Stop the controllers first, so they cannot recreate what is removed
	// next.
	if cancel != nil {
		cancel()
	}
	if mgrDone != nil {
		<-mgrDone
	}
	// Leave ONES as it was even if a step failed: remove what the test may
	// have created, directly.
	if onesAPI != nil && tenantName != "" {
		bg := context.Background()
		if peerVPC != "" {
			_ = onesAPI.DeleteVpcPeering(bg, fabric, tenantName+"-p", tenantVPC(), peerVPC)
		}
		if t, err := onesAPI.GetTenant(bg, fabric, tenantName); err == nil && t != nil {
			if slices.Contains(t.AllottedServers(), server) {
				_ = onesAPI.UpdateTenantServers(bg, detachRequest())
			}
			_ = onesAPI.DeleteTenant(bg, fabric, tenantName)
		}
	}
	if testEnv != nil {
		Expect(testEnv.Stop()).To(Succeed())
	}
})

func detachRequest() ones.UpdateTenantServersRequest {
	return ones.UpdateTenantServersRequest{
		FabricName: fabric, TenantName: tenantName, Action: ones.GpuActionDelete,
		Servers: []ones.GpuServerInfo{{ServerName: server}},
	}
}

// tenantVPC is the VPC ONES creates for the test tenant.
func tenantVPC() string { return tenantName + "-" + fabric + "-north-south" }

func conditions(obj client.Object) []metav1.Condition {
	switch o := obj.(type) {
	case *onesv1alpha1.Tenant:
		return o.Status.Conditions
	case *onesv1alpha1.GPUAllocation:
		return o.Status.Conditions
	case *onesv1alpha1.ServerAllocation:
		return o.Status.Conditions
	case *onesv1alpha1.VPCPeering:
		return o.Status.Conditions
	}
	return nil
}

func ready(obj client.Object) func(Gomega) {
	return func(g Gomega) {
		g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
		c := meta.FindStatusCondition(conditions(obj), "Ready")
		g.Expect(c).NotTo(BeNil())
		if c.Reason == "InvalidSpec" {
			StopTrying("ONES rejected the spec: " + c.Message).Now()
		}
		g.Expect(c.Status).To(Equal(metav1.ConditionTrue), "Ready: %s: %s", c.Reason, c.Message)
	}
}

func gone(obj client.Object) func(Gomega) {
	return func(g Gomega) {
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		g.Expect(client.IgnoreNotFound(err)).To(Succeed())
		g.Expect(err).To(HaveOccurred(), "%s still exists", obj.GetName())
	}
}

var _ = Describe("aviz-operator against ONES", Ordered, func() {
	var (
		tenant *onesv1alpha1.Tenant
		alloc  *onesv1alpha1.GPUAllocation
		salloc *onesv1alpha1.ServerAllocation
		peer   *onesv1alpha1.VPCPeering
	)

	It("creates the tenant in ONES", func() {
		tenant = &onesv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: tenantName},
			Spec:       onesv1alpha1.TenantSpec{Fabric: fabric, Description: "aviz-operator test", MaxGpusAllowed: new(8)},
		}
		Expect(k8sClient.Create(ctx, tenant)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tenant), tenant)).To(Succeed())
			if c := meta.FindStatusCondition(tenant.Status.Conditions, "Ready"); c != nil && c.Reason == "InvalidSpec" {
				StopTrying("ONES rejected the tenant: " + c.Message).Now()
			}
			g.Expect(tenant.Status.ID).NotTo(BeZero())
		}, timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetTenant(ctx, fabric, tenantName)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote).NotTo(BeNil())
	})

	It("attaches the server, and ONES configures the tenant", func() {
		alloc = &onesv1alpha1.GPUAllocation{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: tenantName + "-servers"},
			Spec: onesv1alpha1.GPUAllocationSpec{
				TenantRef: tenantName,
				Servers:   []onesv1alpha1.GPUServer{{Name: server}},
			},
		}
		Expect(k8sClient.Create(ctx, alloc)).To(Succeed())
		Eventually(ready(alloc), timeout, interval).Should(Succeed())
		Eventually(ready(tenant), timeout, interval).Should(Succeed())
		Expect(tenant.Status.AllottedServers).To(ContainElement(server))
		remote, err := onesAPI.GetTenant(ctx, fabric, tenantName)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote.AllottedServers()).To(ContainElement(server))
	})

	It("peers the tenant's VPC", func() {
		if peerVPC == "" {
			Skip("ONES_TEST_PEER_VPC not set")
		}
		peer = &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: tenantName + "-p"},
			Spec:       onesv1alpha1.VPCPeeringSpec{Fabric: fabric, VPC: tenantVPC(), PeerVPC: peerVPC},
		}
		Expect(k8sClient.Create(ctx, peer)).To(Succeed())
		Eventually(ready(peer), timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetVpcPeering(ctx, fabric, peer.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote).NotTo(BeNil())
	})

	It("reports a peering with an unknown VPC without creating it", func() {
		if peerVPC == "" {
			Skip("ONES_TEST_PEER_VPC not set")
		}
		bad := &onesv1alpha1.VPCPeering{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: tenantName + "-x"},
			Spec:       onesv1alpha1.VPCPeeringSpec{Fabric: fabric, VPC: tenantVPC(), PeerVPC: "no-such-vpc-" + tenantName},
		}
		Expect(k8sClient.Create(ctx, bad)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bad), bad)).To(Succeed())
			c := meta.FindStatusCondition(bad.Status.Conditions, "Ready")
			g.Expect(c).NotTo(BeNil())
			g.Expect(c.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(c.Reason).To(BeElementOf("InvalidSpec", "ONESError"))
		}, timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetVpcPeering(ctx, fabric, bad.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote).To(BeNil())
		Expect(k8sClient.Delete(ctx, bad)).To(Succeed())
		Eventually(gone(bad), timeout, interval).Should(Succeed())
	})

	It("removes the peering from ONES", func() {
		if peer == nil {
			Skip("no peering was created")
		}
		Expect(k8sClient.Delete(ctx, peer)).To(Succeed())
		Eventually(gone(peer), timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetVpcPeering(ctx, fabric, peer.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote).To(BeNil())
	})

	It("detaches the server in ONES", func() {
		Expect(k8sClient.Delete(ctx, alloc)).To(Succeed())
		Eventually(gone(alloc), timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetTenant(ctx, fabric, tenantName)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote.AllottedServers()).NotTo(ContainElement(server))
	})

	It("attaches the server with a ServerAllocation of type CPU", func() {
		salloc = &onesv1alpha1.ServerAllocation{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: tenantName + "-cpu"},
			Spec: onesv1alpha1.ServerAllocationSpec{
				TenantRef: tenantName,
				Type:      onesv1alpha1.ServerTypeCPU,
				Servers:   []onesv1alpha1.GPUServer{{Name: server}},
			},
		}
		Expect(k8sClient.Create(ctx, salloc)).To(Succeed())
		Eventually(ready(salloc), timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetTenant(ctx, fabric, tenantName)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote.AllottedServers()).To(ContainElement(server))
	})

	It("detaches the server when the ServerAllocation is deleted", func() {
		Expect(k8sClient.Delete(ctx, salloc)).To(Succeed())
		Eventually(gone(salloc), timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetTenant(ctx, fabric, tenantName)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote.AllottedServers()).NotTo(ContainElement(server))
	})

	It("deletes the tenant from ONES", func() {
		Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())
		Eventually(gone(tenant), timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetTenant(ctx, fabric, tenantName)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote).To(BeNil())
	})
})
