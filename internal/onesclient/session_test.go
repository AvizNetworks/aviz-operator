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

package onesclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	loginPath   = "/api/user/login"
	refreshPath = "/api/user/refresh"
	tenantPath  = "/api/fm/fabrics/fab1/tenants/blue"
	tenantBody  = `{"tenant":{"id":7,"name":"blue","fabricName":"fab1","config_status":"1"}}`
)

// jwt returns an unsigned JWT issued age ago that expires after ttl.
func jwt(id string, age, ttl time.Duration) string {
	now := time.Now()
	payload := fmt.Sprintf(`{"jti":%q,"iat":%d,"exp":%d}`, id, now.Add(-age).Unix(), now.Add(ttl).Unix())
	return "eyJhbGciOiJIUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
}

// sessionServer counts logins and refreshes and records the token each tenant
// call carried. login and refresh choose the replies.
type sessionServer struct {
	logins, refreshes atomic.Int32
	mu                sync.Mutex
	used              []string
	login             func(n int32) string
	refresh           func() (string, int)
	reject            string // a token ONES no longer accepts
}

func (s *sessionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case loginPath:
		_, _ = fmt.Fprintf(w, `{"data":{"token":%q}}`, s.login(s.logins.Add(1)))
	case refreshPath:
		s.refreshes.Add(1)
		tok, code := s.refresh()
		w.WriteHeader(code)
		_, _ = fmt.Fprintf(w, `{"data":{"token":%q}}`, tok)
	case mePath:
		s.mu.Lock()
		s.used = append(s.used, r.Header.Get("authorization"))
		s.mu.Unlock()
		if s.reject != "" && r.Header.Get("authorization") == s.reject {
			w.WriteHeader(http.StatusForbidden)
		}
		_, _ = w.Write([]byte(`{"data":{}}`))
	case tenantPath:
		s.mu.Lock()
		s.used = append(s.used, r.Header.Get("authorization"))
		s.mu.Unlock()
		_, _ = w.Write([]byte(tenantBody))
	default:
		http.NotFound(w, r)
	}
}

// TestRenewsSession checks that a token close to expiry is renewed before the
// next call, and that a token ONES will not renew leads to a new login.
func TestRenewsSession(t *testing.T) {
	renewed := jwt("renewed", 0, time.Hour)
	cases := []struct {
		name              string
		refresh           func() (string, int)
		logins, refreshes int32
	}{
		{"refresh accepted", func() (string, int) { return renewed, http.StatusOK }, 1, 1},
		{"refresh refused", func() (string, int) { return "", http.StatusForbidden }, 2, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := jwt("first", time.Hour, time.Minute) // inside refreshBefore
			second := jwt("second", 0, time.Hour)
			s := &sessionServer{refresh: tc.refresh, login: func(n int32) string {
				if n == 1 {
					return first
				}
				return second
			}}
			srv := httptest.NewTLSServer(s)
			defer srv.Close()
			c := newTestClient(t, srv.URL)
			for range 2 {
				if _, err := c.GetTenant(context.Background(), "fab1", "blue"); err != nil {
					t.Fatalf("GetTenant: %v", err)
				}
			}
			if got := s.logins.Load(); got != tc.logins {
				t.Errorf("logins = %d, want %d", got, tc.logins)
			}
			if got := s.refreshes.Load(); got != tc.refreshes {
				t.Errorf("refreshes = %d, want %d", got, tc.refreshes)
			}
			if s.used[0] != first || s.used[1] == first {
				t.Errorf("tokens used = %q, want %q and then a new one", s.used, first)
			}
		})
	}
}

// TestRenewsOnce checks that concurrent calls share one login, and one new
// login after ONES rejects the session, instead of each logging in.
func TestRenewsOnce(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case loginPath:
			n := logins.Add(1)
			time.Sleep(50 * time.Millisecond) // let the other calls queue up
			_, _ = fmt.Fprintf(w, `{"data":{"token":"tok-%d"}}`, n)
		case tenantPath:
			if r.Header.Get("authorization") == "tok-1" { // the first session expires
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(tenantBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			_, err := c.GetTenant(context.Background(), "fab1", "blue")
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("GetTenant: %v", err)
		}
	}
	if got := logins.Load(); got != 2 {
		t.Errorf("logins = %d, want 2 (first login, then one after the 403s)", got)
	}
}

// TestPing checks that Ping logs in, keeps a valid token instead of renewing
// it on every ping, and fails when ONES rejects the login.
func TestPing(t *testing.T) {
	s := &sessionServer{login: func(int32) string { return jwt("tok-a", 0, time.Hour) }}
	srv := httptest.NewTLSServer(s)
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	for range 3 {
		if err := c.Ping(context.Background()); err != nil {
			t.Fatalf("Ping: %v", err)
		}
	}
	if s.logins.Load() != 1 || s.refreshes.Load() != 0 {
		t.Errorf("logins, refreshes = %d, %d, want 1, 0", s.logins.Load(), s.refreshes.Load())
	}
	if len(s.used) != 2 {
		t.Errorf("authenticated reads = %d, want 2 (after the first ping logged in)", len(s.used))
	}

	s.reject = c.session.current()
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("Ping with a revoked token: %v", err)
	}
	if s.logins.Load() != 2 {
		t.Errorf("logins = %d, want 2: a revoked token must lead to a new login", s.logins.Load())
	}

	down := httptest.NewTLSServer(http.NotFoundHandler())
	defer down.Close()
	if err := newTestClient(t, down.URL).Ping(context.Background()); err == nil {
		t.Error("Ping succeeded against a server without a login endpoint")
	}
}

// TestMutualTLS checks that the CA and client certificate settings apply to
// the login as well as to API calls.
func TestMutualTLS(t *testing.T) {
	dir := t.TempDir()
	clientCA, caKey := selfSigned(t, nil, nil, true)
	clientCert, clientKey := selfSigned(t, clientCA, caKey, false)
	writePEM(t, filepath.Join(dir, "client.crt"), "CERTIFICATE", clientCert.Raw)
	keyDER, err := x509.MarshalECPrivateKey(clientKey)
	if err != nil {
		t.Fatal(err)
	}
	writePEM(t, filepath.Join(dir, "client.key"), "EC PRIVATE KEY", keyDER)

	s := &sessionServer{login: func(int32) string { return "tok-a" }}
	srv := httptest.NewUnstartedServer(s)
	pool := x509.NewCertPool()
	pool.AddCert(clientCA)
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	srv.StartTLS()
	defer srv.Close()
	writePEM(t, filepath.Join(dir, "ca.crt"), "CERTIFICATE", srv.Certificate().Raw)

	cfg := Config{Host: srv.URL, Username: "u", Password: "p", CallTimeout: 10 * time.Second,
		CAFile: filepath.Join(dir, "ca.crt")}
	noCert, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := noCert.GetTenant(context.Background(), "fab1", "blue"); err == nil {
		t.Error("call without a client certificate succeeded")
	}

	cfg.ClientCertFile, cfg.ClientKeyFile = filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key")
	withCert, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tenant, err := withCert.GetTenant(context.Background(), "fab1", "blue")
	if err != nil || tenant == nil {
		t.Fatalf("GetTenant with client certificate = %v, %v", tenant, err)
	}
}

// TestConfigFromEnv checks the TLS and simulator settings.
func TestConfigFromEnv(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		wantErr bool
	}{
		{"certificate without key", map[string]string{"ONES_CLIENT_CERT_FILE": "c.crt"}, true},
		{"insecure with CA", map[string]string{"ONES_INSECURE": "true", "ONES_CA_FILE": "ca.crt"}, true},
		{"certificate and key", map[string]string{"ONES_CLIENT_CERT_FILE": "c.crt", "ONES_CLIENT_KEY_FILE": "c.key"}, false},
		{"simulator needs no host", map[string]string{"ONES_SIMULATOR": "true", "ONES_HOST": "", "ONES_USERNAME": ""}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ONES_HOST", "https://ones")
			t.Setenv("ONES_USERNAME", "u")
			t.Setenv("ONES_PASSWORD", "p")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := ConfigFromEnv(); (err != nil) != tc.wantErr {
				t.Errorf("ConfigFromEnv error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

// selfSigned returns a certificate signed by parent, or self-signed when
// parent is nil.
func selfSigned(t *testing.T, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, isCA bool) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  isCA,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

func writePEM(t *testing.T, path, typ string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestErrorMessage checks that ONES error replies lose the gateway's stack
// trace.
func TestErrorMessage(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":{"message":"Invalid Login Credentials","stack":"Error: at x"}}`: "Invalid Login Credentials",
		`{"message":"session expired"}`:                                           "session expired",
		`<html>bad gateway</html>`:                                                "<html>bad gateway</html>",
	} {
		if got := errorMessage([]byte(body)); got != want {
			t.Errorf("errorMessage(%s) = %q, want %q", body, got, want)
		}
	}
}

// TestNotConfigured checks that no ONES settings at all lets the operator
// start with an API that reports the missing settings, while incomplete
// settings are still an error.
func TestNotConfigured(t *testing.T) {
	t.Setenv("ONES_HOST", "")
	t.Setenv("ONES_USERNAME", "")
	t.Setenv("ONES_PASSWORD", "")
	if _, err := ConfigFromEnv(); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("ConfigFromEnv error = %v, want ErrNotConfigured", err)
	}
	t.Setenv("ONES_HOST", "https://ones")
	if _, err := ConfigFromEnv(); err == nil || errors.Is(err, ErrNotConfigured) {
		t.Fatalf("ConfigFromEnv error = %v, want missing ONES_USERNAME and ONES_PASSWORD", err)
	}
	if err := Unconfigured().Ping(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("Ping error = %v, want ErrNotConfigured", err)
	}
}

// TestHungLoginTimesOut checks that a login ONES never answers fails after
// sessionTimeout rather than holding callers for the whole call timeout.
func TestHungLoginTimesOut(t *testing.T) {
	defer func(d time.Duration) { sessionTimeout = d }(sessionTimeout)
	sessionTimeout = 200 * time.Millisecond
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // answers only once the test is over
	}))
	defer srv.Close()
	defer close(release)
	c := newTestClient(t, srv.URL)
	start := time.Now()
	if err := c.session.relogin(""); err == nil {
		t.Fatal("relogin succeeded against a server that never answers")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("relogin took %v, want about %v", d, sessionTimeout)
	}
}
