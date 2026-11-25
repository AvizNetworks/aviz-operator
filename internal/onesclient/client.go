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
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
)

// API is the subset of ONES Fabric Manager the operator uses.
type API interface {
	GetTenant(ctx context.Context, fabric, name string) (*ones.Tenant, error)
	CreateTenant(ctx context.Context, req ones.CreateTenantRequest, idempotencyKey string) error
	DeleteTenant(ctx context.Context, fabric, name string) error
	UpdateTenantServers(ctx context.Context, req ones.UpdateTenantServersRequest) error
	ModifyGpuAllocations(ctx context.Context, req ones.ModifyAllocationsRequest) error

	GetVpcPeering(ctx context.Context, fabric, name string) (*ones.VPCPeering, error)
	CreateVpcPeering(ctx context.Context, fabric, name, vpc, peerVpc, idempotencyKey string) error
	DeleteVpcPeering(ctx context.Context, fabric, name, vpc, peerVpc string) error
}

// Config holds the ONES connection settings.
type Config struct {
	// Host is the ONES root URL, for example https://10.4.5.76:8089.
	Host     string
	Username string
	Password string
	// Insecure skips TLS certificate verification.
	Insecure bool
	// CallTimeout bounds each synchronous ONES call.
	CallTimeout time.Duration
}

// ConfigFromEnv reads ONES_HOST, ONES_USERNAME, ONES_PASSWORD, ONES_INSECURE
// and ONES_CALL_TIMEOUT.
func ConfigFromEnv() (Config, error) {
	c := Config{
		Host:        strings.TrimSpace(os.Getenv("ONES_HOST")),
		Username:    os.Getenv("ONES_USERNAME"),
		Password:    os.Getenv("ONES_PASSWORD"),
		CallTimeout: 5 * time.Minute,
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
	return c, nil
}

// Client implements API on top of the ONES GFX SDK. It logs in lazily, so the
// manager starts even while ONES is unreachable, and logs in again when ONES
// rejects an expired session (see call).
type Client struct {
	cfg Config

	mu sync.Mutex
	c  *ones.Client
}

var _ API = (*Client)(nil)

// New returns a Client for cfg. It does not contact ONES.
func New(cfg Config) *Client { return &Client{cfg: cfg} }

func (o *Client) client() (*ones.Client, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.c != nil {
		return o.c, nil
	}
	c, err := ones.InitializeWithCreds(o.cfg.Host, o.cfg.Username, o.cfg.Password,
		ones.WithTLSVerify(!o.cfg.Insecure),
		ones.WithClientTimeout(o.cfg.CallTimeout),
	)
	if err != nil {
		return nil, fmt.Errorf("log in to ONES at %s: %w", o.cfg.Host, err)
	}
	o.c = c
	return c, nil
}

// call runs fn with the logged-in client. ONES answers an expired session with
// 403, which the SDK does not refresh on, so on an authentication error call
// logs in again and retries once. ONES rejected the first attempt, so the retry
// cannot repeat a change.
func (o *Client) call(fn func(*ones.Client) error) error {
	c, err := o.client()
	if err != nil {
		return err
	}
	if err = fn(c); !isAuth(err) {
		return err
	}
	o.mu.Lock()
	if o.c == c {
		o.c = nil
	}
	o.mu.Unlock()
	if c, err = o.client(); err != nil {
		return err
	}
	return fn(c)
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

// IsPermanent reports whether retrying the same request cannot succeed:
// a client-side validation failure or a ONES 400.
func IsPermanent(err error) bool {
	var v *ones.ValidationError
	var b *ones.BadRequestError
	return errors.As(err, &v) || errors.As(err, &b)
}
