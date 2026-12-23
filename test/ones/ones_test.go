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
	"strings"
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
	// Each FM network policy call takes up to nine minutes, and a rule change
	// deletes the policy and creates it again.
	policyTimeout = 20 * time.Minute
	// invalidSpec is the Ready reason for a spec ONES refuses.
	invalidSpec = "InvalidSpec"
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
	for _, name := range append([]string{tenantName}, policyTenantNames()...) {
		t, err := onesAPI.GetTenant(ctx, fabric, name)
		Expect(err).NotTo(HaveOccurred())
		Expect(t).To(BeNil(), "tenant %s already exists in ONES", name)
	}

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
	Expect((&controller.GPUAllocationReconciler{Client: c, APIReader: mgr.GetAPIReader(), Scheme: s, ONES: onesAPI}).SetupWithManager(mgr)).To(Succeed())
	Expect((&controller.ServerAllocationReconciler{Client: c, APIReader: mgr.GetAPIReader(), Scheme: s, ONES: onesAPI}).SetupWithManager(mgr)).To(Succeed())
	Expect((&controller.VPCPeeringReconciler{Client: c, Scheme: s, ONES: onesAPI}).SetupWithManager(mgr)).To(Succeed())
	Expect((&controller.FabricNetworkPolicyReconciler{Client: c, Scheme: s, ONES: onesAPI}).
		SetupWithManager(mgr)).To(Succeed())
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
		for _, name := range []string{policyName(), waitPolicyName()} {
			_ = onesAPI.DeleteNetworkPolicy(bg, fabric, name)
		}
		for _, name := range policyTenantNames() {
			if t, err := onesAPI.GetTenant(bg, fabric, name); err == nil && t != nil {
				_ = onesAPI.DeleteTenant(bg, fabric, name)
			}
		}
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

// policyTenantNames are the two tenants the network policy test joins.
func policyTenantNames() []string { return []string{tenantName + "-a", tenantName + "-b"} }

// policyName is the policy between configured tenants, in Kubernetes and
// ONES; waitPolicyName the one between the test's own tenants.
func policyName() string     { return tenantName + "-np" }
func waitPolicyName() string { return tenantName + "-wait" }

// policyTenantsFromEnv are the configured tenants named in
// ONES_TEST_POLICY_TENANTS, or nil.
func policyTenantsFromEnv() []string {
	names := strings.Split(os.Getenv("ONES_TEST_POLICY_TENANTS"), ",")
	if len(names) != 2 || names[0] == "" || names[1] == "" {
		return nil
	}
	return names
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
	case *onesv1alpha1.FabricNetworkPolicy:
		return o.Status.Conditions
	}
	return nil
}

func ready(obj client.Object) func(Gomega) {
	return func(g Gomega) {
		g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
		c := meta.FindStatusCondition(conditions(obj), "Ready")
		g.Expect(c).NotTo(BeNil())
		if c.Reason == invalidSpec {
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
			if c := meta.FindStatusCondition(tenant.Status.Conditions, "Ready"); c != nil && c.Reason == invalidSpec {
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
			g.Expect(c.Reason).To(BeElementOf(invalidSpec, "ONESError"))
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

// current is ready for the object's latest spec.
func current(p *onesv1alpha1.FabricNetworkPolicy) func(Gomega) {
	return func(g Gomega) {
		ready(p)(g)
		g.Expect(p.Status.ObservedGeneration).To(Equal(p.Generation))
	}
}

func updatePolicy(p *onesv1alpha1.FabricNetworkPolicy, mutate func(*onesv1alpha1.FabricNetworkPolicy)) {
	Eventually(func() error {
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
			return err
		}
		mutate(p)
		return k8sClient.Update(ctx, p)
	}, timeout, interval).Should(Succeed())
}

func remotePolicy(name string) *ones.NetworkPolicy {
	p, err := onesAPI.GetNetworkPolicy(ctx, fabric, name)
	Expect(err).NotTo(HaveOccurred())
	return p
}

// addRuleInONES adds a rule to a tenant-to-tenant policy in ONES directly, as
// a change made outside the operator would.
func addRuleInONES(name, src, dst string, rule ones.NetworkPolicyRule) {
	cfg, err := onesclient.ConfigFromEnv()
	Expect(err).NotTo(HaveOccurred())
	c, err := ones.NewClient(cfg.Host, ones.WithClientTimeout(cfg.CallTimeout))
	Expect(err).NotTo(HaveOccurred())
	_, err = c.Login(cfg.Username, cfg.Password)
	Expect(err).NotTo(HaveOccurred())
	_, err = ones.PatchNetworkPolicyWith(ctx, c, ones.NetworkPolicyRequest{FabricName: fabric, PolicyName: name,
		Source:      ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: src},
		Destination: ones.NetworkPolicySide{Type: ones.NetworkPolicyTypeTenant, TenantName: dst},
		Rules:       []ones.NetworkPolicyRule{rule}})
	Expect(err).NotTo(HaveOccurred())
}

// denyRule is the test policy's second rule as ONES reports it.
var denyRule = ones.NetworkPolicyRule{Protocol: "udp", Port: "8000-8100", SourcePort: "53", Action: "deny"}

// testPolicy joins tenant src to tenant dst, allowing TCP 443 and denying
// denyRule.
func testPolicy(name, src, dst string) *onesv1alpha1.FabricNetworkPolicy {
	return &onesv1alpha1.FabricNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: onesv1alpha1.FabricNetworkPolicySpec{
			Fabric:      fabric,
			Source:      onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerTenant, TenantName: src},
			Destination: onesv1alpha1.NetworkPolicyPeer{Type: onesv1alpha1.NetworkPolicyPeerTenant, TenantName: dst},
			Rules: []onesv1alpha1.NetworkPolicyRule{
				{Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "443"},
				{Protocol: onesv1alpha1.NetworkPolicyProtocolUDP, Port: onesv1alpha1.PortRange(denyRule.Port),
					SourcePort: onesv1alpha1.PortRange(denyRule.SourcePort), Action: onesv1alpha1.NetworkPolicyActionDeny},
			},
		},
	}
}

// ONES configures a tenant once it first has servers, and cannot join
// tenants before that. These steps use two new tenants without servers, so
// the policy waits and never reaches ONES.
var _ = Describe("network policies between new tenants", Ordered, func() {
	var (
		tenants []*onesv1alpha1.Tenant
		policy  *onesv1alpha1.FabricNetworkPolicy
	)

	It("creates the two tenants in ONES", func() {
		for _, name := range policyTenantNames() {
			t := &onesv1alpha1.Tenant{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
				Spec:       onesv1alpha1.TenantSpec{Fabric: fabric, Description: "aviz-operator test", MaxGpusAllowed: new(8)},
			}
			Expect(k8sClient.Create(ctx, t)).To(Succeed())
			tenants = append(tenants, t)
		}
		for _, t := range tenants {
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(t), t)).To(Succeed())
				if c := meta.FindStatusCondition(t.Status.Conditions, "Ready"); c != nil && c.Reason == invalidSpec {
					StopTrying("ONES rejected the tenant: " + c.Message).Now()
				}
				g.Expect(t.Status.ID).NotTo(BeZero())
			}, timeout, interval).Should(Succeed())
		}
	})

	It("waits for ONES to configure the tenants", func() {
		names := policyTenantNames()
		policy = testPolicy(waitPolicyName(), names[0], names[1])
		Expect(k8sClient.Create(ctx, policy)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(policy), policy)).To(Succeed())
			c := meta.FindStatusCondition(policy.Status.Conditions, "Ready")
			g.Expect(c).NotTo(BeNil())
			g.Expect(c.Reason).To(Equal("TenantNotReady"), "Ready: %s: %s", c.Reason, c.Message)
		}, timeout, interval).Should(Succeed())
		Expect(remotePolicy(waitPolicyName())).To(BeNil())
	})

	It("holds a tenant's deletion while the policy names it", func() {
		Expect(k8sClient.Delete(ctx, tenants[0])).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tenants[0]), tenants[0])).To(Succeed())
			c := meta.FindStatusCondition(tenants[0].Status.Conditions, "Ready")
			g.Expect(c).NotTo(BeNil())
			g.Expect(c.Reason).To(Equal("Deleting"))
			g.Expect(c.Message).To(ContainSubstring("FabricNetworkPolicy"))
		}, timeout, interval).Should(Succeed())
		remote, err := onesAPI.GetTenant(ctx, fabric, tenants[0].Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(remote).NotTo(BeNil())
	})

	It("deletes the policy, then the tenants from ONES", func() {
		Expect(k8sClient.Delete(ctx, policy)).To(Succeed())
		Eventually(gone(policy), timeout, interval).Should(Succeed())
		Eventually(gone(tenants[0]), timeout, interval).Should(Succeed())
		Expect(k8sClient.Delete(ctx, tenants[1])).To(Succeed())
		Eventually(gone(tenants[1]), timeout, interval).Should(Succeed())
		for _, name := range policyTenantNames() {
			remote, err := onesAPI.GetTenant(ctx, fabric, name)
			Expect(err).NotTo(HaveOccurred())
			Expect(remote).To(BeNil())
		}
	})
})

// These steps need two tenants ONES has configured, with no policy between
// them, named in ONES_TEST_POLICY_TENANTS ("a,b"). The operator manages only
// the policy, never these tenants.
var _ = Describe("network policies between configured tenants", Ordered, func() {
	var (
		names  []string
		policy *onesv1alpha1.FabricNetworkPolicy
	)
	allow := func(port ones.NetworkPolicyPort) ones.NetworkPolicyRule {
		return ones.NetworkPolicyRule{Protocol: "tcp", Port: port, Action: "allow"}
	}

	BeforeAll(func() {
		if names = policyTenantsFromEnv(); names == nil {
			Skip("ONES_TEST_POLICY_TENANTS not set")
		}
		for _, n := range names {
			t, err := onesAPI.GetTenant(ctx, fabric, n)
			Expect(err).NotTo(HaveOccurred())
			Expect(t).NotTo(BeNil(), "tenant %s", n)
		}
	})

	It("creates the policy with its rules in ONES", func() {
		policy = testPolicy(policyName(), names[0], names[1])
		Expect(k8sClient.Create(ctx, policy)).To(Succeed())
		Eventually(current(policy), policyTimeout, interval).Should(Succeed())
		remote := remotePolicy(policyName())
		Expect(remote).NotTo(BeNil())
		Expect(remote.Spec.Traffic).NotTo(BeNil())
		Expect(remote.Spec.Traffic.Rules).To(ConsistOf(allow("443"), denyRule))
	})

	It("applies a rule change by creating the policy again", func() {
		updatePolicy(policy, func(p *onesv1alpha1.FabricNetworkPolicy) { p.Spec.Rules[0].Port = "8443" })
		Eventually(current(policy), policyTimeout, interval).Should(Succeed())
		remote := remotePolicy(policyName())
		Expect(remote).NotTo(BeNil())
		Expect(remote.Spec.Traffic.Rules).To(ConsistOf(allow("8443"), denyRule))
	})

	It("reports a rule added in ONES, and accepts it into the spec without making the policy again", func() {
		addRuleInONES(policyName(), names[0], names[1], allow("22"))
		// The operator checks ONES every five minutes; a change to the object
		// makes it check now.
		updatePolicy(policy, func(p *onesv1alpha1.FabricNetworkPolicy) {
			metav1.SetMetaDataAnnotation(&p.ObjectMeta, "e2e/checked", time.Now().Format(time.RFC3339))
		})
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(policy), policy)).To(Succeed())
			c := meta.FindStatusCondition(policy.Status.Conditions, "Ready")
			g.Expect(c).NotTo(BeNil())
			g.Expect(c.Reason).To(Equal("Drifted"), "Ready: %s: %s", c.Reason, c.Message)
			g.Expect(c.Message).To(HaveSuffix("only in ONES: tcp port 22 allow"))
		}, timeout, interval).Should(Succeed())

		// Deleting and creating the policy takes minutes; accepting the rule
		// takes one read of ONES.
		updatePolicy(policy, func(p *onesv1alpha1.FabricNetworkPolicy) {
			p.Spec.Rules = append(p.Spec.Rules, onesv1alpha1.NetworkPolicyRule{
				Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "22"})
		})
		Eventually(current(policy), time.Minute, interval).Should(Succeed())
		Expect(remotePolicy(policyName()).Spec.Traffic.Rules).To(ConsistOf(allow("8443"), denyRule, allow("22")))
	})

	It("keeps the policy in ONES when deleted with deletionPolicy Retain", func() {
		updatePolicy(policy, func(p *onesv1alpha1.FabricNetworkPolicy) {
			p.Spec.DeletionPolicy = onesv1alpha1.DeletionPolicyRetain
		})
		Eventually(current(policy), timeout, interval).Should(Succeed())
		Expect(k8sClient.Delete(ctx, policy)).To(Succeed())
		Eventually(gone(policy), timeout, interval).Should(Succeed())
		Expect(remotePolicy(policyName())).NotTo(BeNil())
	})

	It("adopts the kept policy", func() {
		policy = testPolicy(policyName(), names[0], names[1])
		policy.Spec.Rules[0].Port = "8443"
		policy.Spec.Rules = append(policy.Spec.Rules, onesv1alpha1.NetworkPolicyRule{
			Protocol: onesv1alpha1.NetworkPolicyProtocolTCP, Port: "22"})
		policy.Annotations = map[string]string{"ones.aviznetworks.com/adopt": "true"}
		Expect(k8sClient.Create(ctx, policy)).To(Succeed())
		Eventually(current(policy), timeout, interval).Should(Succeed())
	})

	It("deletes the policy from ONES and leaves the tenants", func() {
		Expect(k8sClient.Delete(ctx, policy)).To(Succeed())
		Eventually(gone(policy), policyTimeout, interval).Should(Succeed())
		Expect(remotePolicy(policyName())).To(BeNil())
		for _, n := range names {
			t, err := onesAPI.GetTenant(ctx, fabric, n)
			Expect(err).NotTo(HaveOccurred())
			Expect(t).NotTo(BeNil(), "tenant %s", n)
		}
	})
})
