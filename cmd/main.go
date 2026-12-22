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

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
	"github.com/aviznetworks/aviz-operator/internal/controller"
	"github.com/aviznetworks/aviz-operator/internal/onesclient"
	"github.com/aviznetworks/aviz-operator/internal/onesclient/onesfake"
	webhookv1alpha1 "github.com/aviznetworks/aviz-operator/internal/webhook/v1alpha1"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(onesv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var webhookPort int
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.IntVar(&webhookPort, "webhook-port", 9443, "Port the webhook server listens on. "+
		"Defaults to 9443. Set -1 to disable the webhook server.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
		Port:    webhookPort,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// TODO(user): If you enable certManager, uncomment the following lines:
	// - [METRICS-WITH-CERTS] at config/default/kustomization.yaml to generate and use certificates
	// managed by cert-manager for the metrics server.
	// - [PROMETHEUS-WITH-CERTS] at config/prometheus/kustomization.yaml for TLS certification.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	namespaces, err := allowedNamespaces(ownNamespaceFile)
	if err != nil {
		setupLog.Error(err, "Failed to find the allowed namespaces")
		os.Exit(1)
	}
	setupLog.Info("Managing objects in the allowed namespaces only", "namespaces", namespaces)

	resync, err := resyncInterval()
	if err != nil {
		setupLog.Error(err, "Failed to read the resync interval")
		os.Exit(1)
	}
	controller.SetResyncInterval(resync)
	setupLog.Info("Checking Ready objects against ONES periodically", "interval", resync.String())
	watched := make(map[string]cache.Config, len(namespaces))
	for _, ns := range namespaces {
		watched[ns] = cache.Config{}
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Cache:                  cache.Options{DefaultNamespaces: watched},
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "e8794ce2.aviznetworks.com",
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	onesCfg, err := onesclient.ConfigFromEnv()
	var onesAPI onesclient.API
	switch {
	case errors.Is(err, onesclient.ErrNotConfigured):
		// Start anyway, so that installing the operator succeeds before its
		// Secret exists; every object then reports the missing settings.
		setupLog.Info("ONES is not configured: create the Secret ones-credentials and restart the operator")
		onesAPI = onesclient.Unconfigured()
	case err != nil:
		setupLog.Error(err, "Invalid ONES connection settings")
		os.Exit(1)
	case onesCfg.Simulator:
		setupLog.Info("ONES_SIMULATOR is set: using an in-memory ONES; nothing reaches a real fabric")
		onesAPI = onesfake.NewSimulator()
	default:
		setupLog.Info("Using ONES Fabric Manager", "host", onesCfg.Host, "insecure", onesCfg.Insecure,
			"caFile", onesCfg.CAFile, "clientCertificate", onesCfg.ClientCertFile != "")
		if onesAPI, err = onesclient.New(onesCfg); err != nil {
			setupLog.Error(err, "Invalid ONES TLS settings")
			os.Exit(1)
		}
	}
	if err := mgr.Add(&onesclient.Monitor{ONES: onesAPI, Interval: time.Minute}); err != nil {
		setupLog.Error(err, "Failed to set up the ONES monitor")
		os.Exit(1)
	}

	if err := (&controller.TenantReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		ONES:   onesAPI,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "tenant")
		os.Exit(1)
	}
	if err := (&controller.GPUAllocationReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Scheme:    mgr.GetScheme(),
		ONES:      onesAPI,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "gpuallocation")
		os.Exit(1)
	}
	if err := (&controller.ServerAllocationReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Scheme:    mgr.GetScheme(),
		ONES:      onesAPI,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "serverallocation")
		os.Exit(1)
	}
	if err := (&controller.VPCPeeringReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		ONES:   onesAPI,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "vpcpeering")
		os.Exit(1)
	}
	if err := (&controller.FabricNetworkPolicyReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		ONES:   onesAPI,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "fabricnetworkpolicy")
		os.Exit(1)
	}
	// ENABLE_WEBHOOKS=false runs without the admission webhooks, for example
	// with `make run`, which has no webhook certificate.
	if os.Getenv("ENABLE_WEBHOOKS") != "false" {
		for kind, setup := range map[string]func(ctrl.Manager, []string) error{
			"Tenant":              webhookv1alpha1.SetupTenantWebhookWithManager,
			"GPUAllocation":       webhookv1alpha1.SetupGPUAllocationWebhookWithManager,
			"ServerAllocation":    webhookv1alpha1.SetupServerAllocationWebhookWithManager,
			"VPCPeering":          webhookv1alpha1.SetupVPCPeeringWebhookWithManager,
			"FabricNetworkPolicy": webhookv1alpha1.SetupFabricNetworkPolicyWebhookWithManager,
		} {
			if err := setup(mgr, namespaces); err != nil {
				setupLog.Error(err, "Failed to create webhook", "webhook", kind)
				os.Exit(1)
			}
		}
	}
	// +kubebuilder:scaffold:builder

	// Ignored objects keep their last status, so only the log can tell.
	if err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		ignored, err := ignoredObjects(ctx, mgr.GetAPIReader(), namespaces)
		if err != nil {
			setupLog.Error(err, "Failed to look for objects outside the allowed namespaces")
		}
		if len(ignored) > 0 {
			setupLog.Info("WARNING: ignoring objects outside the allowed namespaces; "+
				"to manage them, add their namespaces to ONES_ALLOWED_NAMESPACES", "objects", ignored)
		}
		return nil
	})); err != nil {
		setupLog.Error(err, "Failed to set up the check for ignored objects")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}

// ownNamespaceFile is where Kubernetes tells a pod its namespace.
const ownNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// allowedNamespaces returns the namespaces whose objects the operator manages:
// those ONES_ALLOWED_NAMESPACES lists, or else only the operator's own. The
// operator acts on every object with its own ONES login, so whoever can create
// objects in these namespaces controls the fabric. The result is never empty,
// which the manager's cache would take as all namespaces.
func allowedNamespaces(ownFile string) ([]string, error) {
	separator := func(r rune) bool { return r == ',' || unicode.IsSpace(r) }
	if listed := strings.FieldsFunc(os.Getenv("ONES_ALLOWED_NAMESPACES"), separator); len(listed) > 0 {
		return listed, nil
	}
	own, err := os.ReadFile(ownFile)
	if err != nil {
		return nil, fmt.Errorf("outside a cluster, set ONES_ALLOWED_NAMESPACES: %w", err)
	}
	if ns := strings.TrimSpace(string(own)); ns != "" {
		return []string{ns}, nil
	}
	return nil, fmt.Errorf("%s is empty: set ONES_ALLOWED_NAMESPACES", ownFile)
}

// minResyncInterval is the shortest ONES_RESYNC_INTERVAL accepted, so that a
// typo such as 1s does not query ONES for every object every second.
const minResyncInterval = 30 * time.Second

// resyncInterval returns how often a Ready object is checked against ONES:
// ONES_RESYNC_INTERVAL, a Go duration such as 1m, or else
// controller.DefaultResyncInterval.
func resyncInterval() (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv("ONES_RESYNC_INTERVAL"))
	if v == "" {
		return controller.DefaultResyncInterval, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("ONES_RESYNC_INTERVAL: %w", err)
	}
	if d < minResyncInterval {
		return 0, fmt.Errorf("ONES_RESYNC_INTERVAL is %s; the minimum is %s", d, minResyncInterval)
	}
	return d, nil
}

// ignoredObjects names the objects outside the allowed namespaces, such as
// those left from version 0.1.0, which managed every namespace.
func ignoredObjects(ctx context.Context, c client.Reader, allowed []string) ([]string, error) {
	var ignored []string
	for kind, list := range map[string]client.ObjectList{
		"Tenant":              &onesv1alpha1.TenantList{},
		"GPUAllocation":       &onesv1alpha1.GPUAllocationList{},
		"ServerAllocation":    &onesv1alpha1.ServerAllocationList{},
		"VPCPeering":          &onesv1alpha1.VPCPeeringList{},
		"FabricNetworkPolicy": &onesv1alpha1.FabricNetworkPolicyList{},
	} {
		if err := c.List(ctx, list); err != nil {
			return nil, err
		}
		if err := meta.EachListItem(list, func(o runtime.Object) error {
			if obj := o.(client.Object); !slices.Contains(allowed, obj.GetNamespace()) {
				ignored = append(ignored, fmt.Sprintf("%s %s/%s", kind, obj.GetNamespace(), obj.GetName()))
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	slices.Sort(ignored)
	return ignored, nil
}
