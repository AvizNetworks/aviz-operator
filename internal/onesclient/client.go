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
		return nil, nil
	}
	return p, err
}

func (o *Client) CreateVpcPeering(ctx context.Context, fabric, name, vpc, peerVpc, idempotencyKey string) error {
	return o.call(func(c *ones.Client) error {
		_, err := ones.CreateVpcPeering(ctx, c, fabric, name, vpc, peerVpc, ones.WithIdempotencyKey(idempotencyKey))
		return err
	})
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
