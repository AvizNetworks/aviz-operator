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

// Package onesclient wraps the ONES GFX SDK behind the small interface the
// controllers need, and owns the connection settings and login.
package onesclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones_gfx/resources"
)

// API is the subset of ONES Fabric Manager the operator uses.
type API interface {
	GetTenant(ctx context.Context, fabric, name string) (*ones.Tenant, error)
	CreateTenant(ctx context.Context, req ones.CreateTenantRequest, idempotencyKey string) error
	DeleteTenant(ctx context.Context, fabric, name string) error
	UpdateTenantServers(ctx context.Context, req ones.UpdateTenantServersRequest) error
	ModifyGpuAllocations(ctx context.Context, req ones.ModifyAllocationsRequest) error
	// GetTenantGPUs returns the GPUs ONES lists as the tenant's, by server and
	// name, and whether each is configured rather than failed or in progress.
	GetTenantGPUs(ctx context.Context, fabric, tenant string) (map[string]map[string]bool, error)

	// GetIPAMConfig returns how the fabric assigns server addresses.
	GetIPAMConfig(ctx context.Context, fabric string) (*ones.IpamConfig, error)
	// GetTenantIPPool returns the counters of the tenant's address pool, or
	// nil, nil when the tenant has no pool, as while the fabric's IPAM is off.
	GetTenantIPPool(ctx context.Context, fabric, tenant string) (*ones.IpamPoolSummary, error)
	// EnableDHCP turns the fabric's IPAM on in DHCP mode.
	EnableDHCP(ctx context.Context, fabric string) error

	GetVpcPeering(ctx context.Context, fabric, name string) (*ones.VPCPeering, error)
	CreateVpcPeering(ctx context.Context, fabric, name, vpc, peerVpc, idempotencyKey string) error
	DeleteVpcPeering(ctx context.Context, fabric, name, vpc, peerVpc string) error

	// ListVFs returns the VFs that a server's DPUs present to it. vf in
	// AssignVF and UnassignVF is a VF's DPU interface or host interface name.
	ListVFs(ctx context.Context, fabric, server string) (*ones.VFInterfaceList, error)
	AssignVF(ctx context.Context, fabric, server, vf, tenant string) (*ones.VFAssignment, error)
	UnassignVF(ctx context.Context, fabric, server, vf string) error

	// GetNetworkPolicy returns nil, nil when the policy does not exist.
	GetNetworkPolicy(ctx context.Context, fabric, name string) (*ones.NetworkPolicy, error)
	CreateNetworkPolicy(ctx context.Context, fabric string, req NetworkPolicyRequest, idempotencyKey string) error
	DeleteNetworkPolicy(ctx context.Context, fabric, name string) error

	// Ping checks that ONES answers and accepts the operator's login.
	Ping(ctx context.Context) error
}

// Config holds the ONES connection settings.
type Config struct {
	// Host is the ONES root URL, for example https://10.4.5.76:8089.
	Host     string
	Username string
	Password string
	// Insecure skips TLS certificate verification.
	Insecure bool
	// CAFile is a PEM bundle of CAs to verify ONES against, instead of the
	// system roots.
	CAFile string
	// ClientCertFile and ClientKeyFile are a PEM client certificate and key
	// presented to ONES (mutual TLS).
	ClientCertFile, ClientKeyFile string
	// CallTimeout bounds each synchronous ONES call.
	CallTimeout time.Duration
	// Simulator runs the operator against an in-memory ONES instead of a real
	// one; the other settings are then ignored.
	Simulator bool
}

// ConfigFromEnv reads ONES_HOST, ONES_USERNAME, ONES_PASSWORD, ONES_INSECURE,
// ONES_CA_FILE, ONES_CLIENT_CERT_FILE, ONES_CLIENT_KEY_FILE, ONES_CALL_TIMEOUT
// and ONES_SIMULATOR.
func ConfigFromEnv() (Config, error) {
	c := Config{
		Host:           strings.TrimSpace(os.Getenv("ONES_HOST")),
		Username:       os.Getenv("ONES_USERNAME"),
		Password:       os.Getenv("ONES_PASSWORD"),
		CAFile:         os.Getenv("ONES_CA_FILE"),
		ClientCertFile: os.Getenv("ONES_CLIENT_CERT_FILE"),
		ClientKeyFile:  os.Getenv("ONES_CLIENT_KEY_FILE"),
		CallTimeout:    15 * time.Minute,
	}
	if v := os.Getenv("ONES_SIMULATOR"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c, fmt.Errorf("ONES_SIMULATOR: %w", err)
		}
		if c.Simulator = b; b {
			return c, nil
		}
	}
	if v := os.Getenv("ONES_INSECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c, fmt.Errorf("ONES_INSECURE: %w", err)
		}
		c.Insecure = b
	}
	if v := os.Getenv("ONES_CALL_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return c, fmt.Errorf("ONES_CALL_TIMEOUT: %w", err)
		}
		c.CallTimeout = d
	}
	if c.Host == "" && c.Username == "" && c.Password == "" {
		return c, ErrNotConfigured
	}
	var missing []string
	if c.Host == "" {
		missing = append(missing, "ONES_HOST")
	}
	if c.Username == "" {
		missing = append(missing, "ONES_USERNAME")
	}
	if c.Password == "" {
		missing = append(missing, "ONES_PASSWORD")
	}
	if len(missing) > 0 {
		return c, fmt.Errorf("missing ONES settings: %s", strings.Join(missing, ", "))
	}
	if (c.ClientCertFile == "") != (c.ClientKeyFile == "") {
		return c, errors.New("ONES_CLIENT_CERT_FILE and ONES_CLIENT_KEY_FILE must be set together")
	}
	if c.Insecure && c.CAFile != "" {
		return c, errors.New("ONES_INSECURE and ONES_CA_FILE cannot be used together")
	}
	return c, nil
}

// tlsConfig builds the TLS settings for every ONES connection, login included.
func (c Config) tlsConfig() (*tls.Config, error) {
	// Verification is off only when ONES_INSECURE asks for it, for the
	// self-signed certificates ONES ships with.
	tc := &tls.Config{InsecureSkipVerify: c.Insecure}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("ONES_CA_FILE: %w", err)
		}
		tc.RootCAs = x509.NewCertPool()
		if !tc.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ONES_CA_FILE: no PEM certificates in %s", c.CAFile)
		}
	}
	if c.ClientCertFile != "" {
		cert, err := tls.LoadX509KeyPair(c.ClientCertFile, c.ClientKeyFile)
		if err != nil {
			return nil, fmt.Errorf("ONES client certificate: %w", err)
		}
		tc.Certificates = []tls.Certificate{cert}
	}
	return tc, nil
}

// Client implements API on top of the ONES GFX SDK. It logs in on the first
// call, so the manager starts even while ONES is unreachable, renews the token
// before it expires, and logs in again when ONES rejects the session (see
// call).
type Client struct {
	c       *ones.Client
	session *session
	cfg     Config
}

var _ API = (*Client)(nil)

// New returns a Client for cfg. It reads the TLS files but does not contact
// ONES.
func New(cfg Config) (*Client, error) {
	tc, err := cfg.tlsConfig()
	if err != nil {
		return nil, err
	}
	root := strings.TrimRight(cfg.Host, "/")
	// No proxy, like the SDK's own transport, so that logins and API calls
	// take the same path.
	s := newSession(root, cfg.Username, cfg.Password,
		&http.Client{Timeout: cfg.CallTimeout, Transport: &http.Transport{TLSClientConfig: tc}})
	// WithTLSVerify(true) makes the SDK use tc as given; tc itself skips
	// verification when cfg.Insecure is set.
	c := ones.NewClientWithAuth(root, s,
		ones.WithTLSVerify(true),
		ones.WithTLSConfig(tc),
		ones.WithClientTimeout(cfg.CallTimeout),
	)
	return &Client{c: c, session: s, cfg: cfg}, nil
}

// call runs fn with the client. ONES answers an expired or revoked session
// with 403, which the SDK does not recover from, so on an authentication error
// call logs in again and retries once. ONES rejected the first attempt, so the
// retry cannot repeat a change.
func (o *Client) call(fn func(*ones.Client) error) error {
	err := fn(o.c)
	if !isAuth(err) {
		return err
	}
	// The token the rejected request carried is the current one, read after
	// fn: fn may have logged in or refreshed the token before sending it.
	if err := o.session.relogin(o.session.current()); err != nil {
		return err
	}
	return fn(o.c)
}

// Ping succeeds when the ONES gateway answers and accepts the operator's
// session. It logs in or renews the token only when that is due, or when ONES
// rejects it, so that a valid token is not replaced every minute.
func (o *Client) Ping(ctx context.Context) error {
	tok := o.session.current()
	if o.session.NeedsProactiveRefresh() {
		return o.session.renew(ctx, tok, false)
	}
	accepted, err := o.session.accepted(ctx, tok)
	if err != nil || accepted {
		return err
	}
	return o.session.renew(ctx, tok, true)
}

// GetTenant returns nil, nil when the tenant does not exist.
func (o *Client) GetTenant(ctx context.Context, fabric, name string) (*ones.Tenant, error) {
	var t *ones.Tenant
	err := o.call(func(c *ones.Client) (err error) {
		t, err = ones.GetTenant(ctx, c, fabric, name)
		return err
	})
	if IsNotFound(err) {
		return nil, nil
	}
	return t, err
}

func (o *Client) CreateTenant(ctx context.Context, req ones.CreateTenantRequest, idempotencyKey string) error {
	return o.call(func(c *ones.Client) error {
		_, err := ones.CreateTenantWith(ctx, c, req, ones.WithIdempotencyKey(idempotencyKey))
		return err
	})
}

func (o *Client) DeleteTenant(ctx context.Context, fabric, name string) error {
	return o.call(func(c *ones.Client) error {
		_, err := ones.DeleteTenant(ctx, c, fabric, name)
		return err
	})
}

func (o *Client) UpdateTenantServers(ctx context.Context, req ones.UpdateTenantServersRequest) error {
	return o.call(func(c *ones.Client) error {
		_, err := ones.UpdateTenantWith(ctx, c, req)
		return err
	})
}

func (o *Client) ModifyGpuAllocations(ctx context.Context, req ones.ModifyAllocationsRequest) error {
	return o.call(func(c *ones.Client) error {
		_, err := ones.ModifyGpuAllocationsWith(ctx, c, req)
		return err
	})
}

// The config statuses of a GPU mapping that is not in place, as ONES writes
// them there: ones.ConfigStatusFail and ones.ConfigStatusInProgress.
const (
	gpuFailed     = "0"
	gpuInProgress = "3"
)

func (o *Client) GetTenantGPUs(ctx context.Context, fabric, tenant string) (map[string]map[string]bool, error) {
	var items []resources.GpuTenantMappingItem
	err := o.call(func(c *ones.Client) (err error) {
		// Not filtered by tenant: the ONES 4.5 gateway answers a filtered
		// request with an empty list.
		items, err = c.GPU.TenantMappings(ctx, fabric, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	gpus := map[string]map[string]bool{}
	for _, i := range items {
		if i.TenantName != tenant {
			continue
		}
		if gpus[i.ServerName] == nil {
			gpus[i.ServerName] = map[string]bool{}
		}
		gpus[i.ServerName][i.LogicalGpuName] = i.ConfigStatus != gpuFailed && i.ConfigStatus != gpuInProgress
	}
	return gpus, nil
}

// GetVpcPeering returns nil, nil when the peering does not exist.
func (o *Client) GetVpcPeering(ctx context.Context, fabric, name string) (*ones.VPCPeering, error) {
	var p *ones.VPCPeering
	err := o.call(func(c *ones.Client) (err error) {
		p, err = ones.GetVpcPeering(ctx, c, fabric, name)
		return err
	})
	if IsNotFound(err) {
		if routeMissing(err) {
			return nil, errPeeringReadsUnsupported
		}
		return nil, nil
	}
	return p, err
}

// CreateVpcPeering submits the peering as an async ONES operation and waits for
// it: FM can take over a minute to configure one, longer than the ONES gateway
// waits for a synchronous call.
func (o *Client) CreateVpcPeering(ctx context.Context, fabric, name, vpc, peerVpc, idempotencyKey string) error {
	var op *ones.OperationAccepted
	err := o.call(func(c *ones.Client) (err error) {
		op, err = ones.CreateVpcPeeringAsync(ctx, c, fabric, name, vpc, peerVpc, ones.WithIdempotencyKey(idempotencyKey))
		return err
	})
	if err != nil || op == nil || op.OperationID == "" {
		return err
	}
	return o.awaitOperation(ctx, op.OperationID)
}

// awaitOperation polls an async ONES operation until it succeeds or fails,
// within the call timeout.
func (o *Client) awaitOperation(ctx context.Context, id string) error {
	if o.cfg.CallTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.cfg.CallTimeout)
		defer cancel()
	}
	for {
		var st *ones.OperationStatusItem
		err := o.call(func(c *ones.Client) (err error) {
			st, err = ones.GetOperation(ctx, c, id)
			return err
		})
		if err != nil {
			return fmt.Errorf("ONES operation %s: %w", id, err)
		}
		switch ones.OperationStatus(strings.ToUpper(st.Status)) {
		case ones.OperationStatusSuccess:
			return nil
		case ones.OperationStatusFailed, ones.OperationStatusFailure:
			return operationError(st)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("ONES operation %s still %s: %w", id, st.Status, ctx.Err())
		case <-time.After(operationPollInterval):
		}
	}
}

// operationPollInterval is how often awaitOperation polls. Variable so tests
// can shorten it.
var operationPollInterval = 2 * time.Second

// operationError turns a failed operation into the error its HTTP status
// would have produced, so IsConflict and IsPermanent keep working.
func operationError(st *ones.OperationStatusItem) error {
	apiErr := ones.APIError{Message: st.ErrorMessage}
	if apiErr.Message == "" {
		apiErr.Message = "ONES operation " + st.ID + " failed"
	}
	if st.HTTPStatusCode != nil {
		apiErr.StatusCode = *st.HTTPStatusCode
	}
	switch apiErr.StatusCode {
	case http.StatusBadRequest:
		return &ones.BadRequestError{APIError: apiErr}
	case http.StatusNotFound:
		return &ones.NotFoundError{APIError: apiErr}
	case http.StatusConflict:
		return &ones.ConflictError{APIError: apiErr}
	}
	return &apiErr
}

// IsPeeringReadsUnsupported reports whether err says that the Fabric Manager
// cannot read VPC peerings (FM before 4.5.0).
func IsPeeringReadsUnsupported(err error) bool { return errors.Is(err, errPeeringReadsUnsupported) }

// errPeeringReadsUnsupported is returned when FM has no VPC peering read API.
var errPeeringReadsUnsupported = errors.New(
	"this ONES Fabric Manager cannot read VPC peerings; VPC peering needs FM 4.5.0 or later")

// routeMissing reports whether a 404 came from the web server because the
// route does not exist, rather than from FM: FM's 404s carry an error code,
// the web server's carry its own "timestamp" and "path" fields.
func routeMissing(err error) bool {
	var nf *ones.NotFoundError
	if !errors.As(err, &nf) {
		return false
	}
	body, ok := nf.ResponseBody.(map[string]any)
	if !ok {
		return false
	}
	_, hasPath := body["path"]
	_, hasTimestamp := body["timestamp"]
	return hasPath && hasTimestamp
}

func (o *Client) DeleteVpcPeering(ctx context.Context, fabric, name, vpc, peerVpc string) error {
	return o.call(func(c *ones.Client) error {
		_, err := ones.DeleteVpcPeering(ctx, c, fabric, name, vpc, peerVpc)
		return err
	})
}

func (o *Client) ListVFs(ctx context.Context, fabric, server string) (*ones.VFInterfaceList, error) {
	var l *ones.VFInterfaceList
	err := o.call(func(c *ones.Client) (err error) {
		l, err = ones.ListVfInterfaces(ctx, c, fabric, server)
		return err
	})
	if err == nil && l == nil {
		return nil, fmt.Errorf("ONES answered the VF list for %s with no content", server)
	}
	return l, err
}

// AssignVF binds a VF to the tenant's network on the DPU. FM answers only once
// the DPU is configured, about 30 seconds per VF.
func (o *Client) AssignVF(ctx context.Context, fabric, server, vf, tenant string) (*ones.VFAssignment, error) {
	var a *ones.VFAssignment
	err := o.call(func(c *ones.Client) (err error) {
		a, err = ones.AssignVfInterface(ctx, c, fabric, server, vf, tenant)
		return err
	})
	return a, err
}

func (o *Client) UnassignVF(ctx context.Context, fabric, server, vf string) error {
	return o.call(func(c *ones.Client) error {
		_, err := ones.UnassignVfInterface(ctx, c, fabric, server, vf)
		return err
	})
}

func isAuth(err error) bool {
	var a *ones.AuthenticationError
	return errors.As(err, &a)
}

// IsNotFound reports whether err is a ONES 404.
func IsNotFound(err error) bool {
	var nf *ones.NotFoundError
	return errors.As(err, &nf)
}

// IsConflict reports whether err is a ONES 409.
func IsConflict(err error) bool {
	var c *ones.ConflictError
	return errors.As(err, &c)
}

// IsNotAllocated reports ONES's 409 for an unmap naming a GPU the tenant does
// not hold ("One or more GPUs are not currently allocated to this tenant"),
// as opposed to another conflict such as a busy fabric.
func IsNotAllocated(err error) bool {
	return IsConflict(err) && strings.Contains(err.Error(), "not currently allocated")
}

// IsVFAlreadyFree reports FM's answer to unassigning a VF that no tenant
// holds, including one freed when its server left the tenant.
func IsVFAlreadyFree(err error) bool { return errorCode(err) == "VF_ALREADY_FREE" }

// errorCode returns the code FM puts in an error body
// ({"error": {"code": ...}}), or "".
func errorCode(err error) string {
	var body any
	var c *ones.ConflictError
	var nf *ones.NotFoundError
	var br *ones.BadRequestError
	switch {
	case errors.As(err, &c):
		body = c.ResponseBody
	case errors.As(err, &nf):
		body = nf.ResponseBody
	case errors.As(err, &br):
		body = br.ResponseBody
	}
	m, _ := body.(map[string]any)
	e, _ := m["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// IsPermanent reports whether retrying the same request cannot succeed:
// a client-side validation failure or a ONES 400.
func IsPermanent(err error) bool {
	var v *ones.ValidationError
	var b *ones.BadRequestError
	return errors.As(err, &v) || errors.As(err, &b)
}

// ErrNotConfigured is returned when none of ONES_HOST, ONES_USERNAME and
// ONES_PASSWORD is set, for example before the ones-credentials Secret exists.
var ErrNotConfigured = errors.New("ONES is not configured: create the Secret ones-credentials " +
	"with ONES_HOST, ONES_USERNAME and ONES_PASSWORD, then restart the operator")

// Unconfigured returns an API whose every call fails with ErrNotConfigured, so
// that the operator starts and reports the missing settings on each object
// instead of exiting.
func Unconfigured() API { return unconfigured{} }

type unconfigured struct{}

func (unconfigured) GetTenant(context.Context, string, string) (*ones.Tenant, error) {
	return nil, ErrNotConfigured
}
func (unconfigured) CreateTenant(context.Context, ones.CreateTenantRequest, string) error {
	return ErrNotConfigured
}
func (unconfigured) DeleteTenant(context.Context, string, string) error { return ErrNotConfigured }
func (unconfigured) UpdateTenantServers(context.Context, ones.UpdateTenantServersRequest) error {
	return ErrNotConfigured
}
func (unconfigured) ModifyGpuAllocations(context.Context, ones.ModifyAllocationsRequest) error {
	return ErrNotConfigured
}
func (unconfigured) GetTenantGPUs(context.Context, string, string) (map[string]map[string]bool, error) {
	return nil, ErrNotConfigured
}
func (unconfigured) GetVpcPeering(context.Context, string, string) (*ones.VPCPeering, error) {
	return nil, ErrNotConfigured
}
func (unconfigured) CreateVpcPeering(context.Context, string, string, string, string, string) error {
	return ErrNotConfigured
}
func (unconfigured) DeleteVpcPeering(context.Context, string, string, string, string) error {
	return ErrNotConfigured
}
func (unconfigured) ListVFs(context.Context, string, string) (*ones.VFInterfaceList, error) {
	return nil, ErrNotConfigured
}
func (unconfigured) AssignVF(context.Context, string, string, string, string) (*ones.VFAssignment, error) {
	return nil, ErrNotConfigured
}
func (unconfigured) UnassignVF(context.Context, string, string, string) error {
	return ErrNotConfigured
}
func (unconfigured) GetNetworkPolicy(context.Context, string, string) (*ones.NetworkPolicy, error) {
	return nil, ErrNotConfigured
}
func (unconfigured) CreateNetworkPolicy(context.Context, string, NetworkPolicyRequest, string) error {
	return ErrNotConfigured
}
func (unconfigured) DeleteNetworkPolicy(context.Context, string, string) error {
	return ErrNotConfigured
}
func (unconfigured) Ping(context.Context) error { return ErrNotConfigured }
