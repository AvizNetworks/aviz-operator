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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aviznetworks/ones-gfx-sdk/ones-gfx-sdk-go/ones"
)

// refreshBefore is how long before its expiry a token is renewed, at most
// half its lifetime.
const refreshBefore = 5 * time.Minute

// sessionTimeout bounds a login or token refresh. Callers wait for one renewal
// at a time, and the SDK and the retry after a 403 start it without a
// deadline of their own, so a hung ONES login must not hold them for the whole
// call timeout.
var sessionTimeout = 30 * time.Second

// session is the operator's ONES login. The SDK calls it before each request:
// it logs in on first use, renews the token shortly before it expires, and
// logs in again when ONES will not renew it.
//
// It replaces the SDK's own login, whose HTTP client ignores a custom TLS
// configuration, so that logins use the same CA and client certificate as
// every other ONES call.
//
// One renewal runs at a time; callers that waited for it use its token
// instead of renewing again. No lock is held during a network call.
type session struct {
	root               string
	username, password string
	http               *http.Client

	// renewing holds a token while a renewal runs. A channel, so that
	// waiting for it can be cancelled.
	renewing chan struct{}

	mu      sync.Mutex
	token   string
	expires time.Time // zero when the token carries no expiry
	renewAt time.Time
}

var _ ones.AuthProvider = (*session)(nil)

func newSession(root, username, password string, client *http.Client) *session {
	return &session{root: root, username: username, password: password, http: client,
		renewing: make(chan struct{}, 1)}
}

// mePath returns the logged-in user: a cheap read that needs a valid token.
const mePath = "/api/user/me"

func (s *session) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

func (s *session) Apply(headers map[string]string) {
	if tok := s.current(); tok != "" {
		headers["authorization"] = tok
	}
}

// NeedsProactiveRefresh reports whether there is no token yet or it is about
// to expire.
func (s *session) NeedsProactiveRefresh() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token == "" || (!s.renewAt.IsZero() && !time.Now().Before(s.renewAt))
}

// Refresh renews the current token. The SDK calls it when
// NeedsProactiveRefresh says so, and after a 401.
func (s *session) Refresh() error { return s.renew(context.Background(), s.current(), false) }

// relogin logs in again, for a token ONES has rejected.
func (s *session) relogin(rejected string) error {
	return s.renew(context.Background(), rejected, true)
}

// renew replaces token old: it refreshes it while it is still valid, unless
// login is set, and otherwise logs in. When another caller has replaced old
// already, it returns at once.
func (s *session) renew(ctx context.Context, old string, login bool) error {
	select {
	case s.renewing <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.renewing }()
	ctx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()

	s.mu.Lock()
	tok, expires := s.token, s.expires
	s.mu.Unlock()
	if tok != old {
		return nil
	}
	if !login && tok != "" && (expires.IsZero() || time.Now().Before(expires)) {
		if fresh, err := s.post(ctx, "/api/user/refresh", nil, tok); err == nil {
			s.set(fresh)
			return nil
		}
	}
	return s.login(ctx)
}

// accepted reports whether ONES accepts token, by reading the operator's own
// user (GET /api/user/me): ONES answers 401 or 403 for a token it rejects.
func (s *session) accepted(ctx context.Context, token string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.root+mePath, http.NoBody)
	if err != nil {
		return false, err
	}
	req.Header.Set("authorization", token)
	resp, err := s.http.Do(req)
	if err != nil {
		return false, err
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return false, nil
	}
	return false, fmt.Errorf("GET %s: HTTP %d", mePath, resp.StatusCode)
}

func (s *session) Close() error { return nil }

func (s *session) login(ctx context.Context) error {
	tok, err := s.post(ctx, "/api/user/login", map[string]string{"username": s.username, "password": s.password}, "")
	if err != nil {
		return fmt.Errorf("log in to ONES at %s: %w", s.root, err)
	}
	s.set(tok)
	return nil
}

func (s *session) set(token string) {
	issued, expires := tokenTimes(token)
	if issued.IsZero() {
		issued = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token, s.expires, s.renewAt = token, expires, time.Time{}
	if !expires.IsZero() {
		s.renewAt = expires.Add(-min(refreshBefore, expires.Sub(issued)/2))
	}
}

// post sends a session request and returns the token from its
// {"data":{"token":...}} reply.
func (s *session) post(ctx context.Context, path string, body any, token string) (string, error) {
	var payload io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return "", err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.root+path, payload)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("authorization", token)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("%s: HTTP %d: %s", path, resp.StatusCode, errorMessage(raw))
	}
	var out struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if out.Data.Token == "" {
		return "", fmt.Errorf("%s: reply carried no token", path)
	}
	return out.Data.Token, nil
}

// errorMessage returns the message of a ONES error reply, {"error":{"message"}}
// or {"message"}, without the stack trace the gateway adds, or the start of
// the body when it is not one.
func errorMessage(body []byte) string {
	var e struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil {
		if e.Error.Message != "" {
			return e.Error.Message
		}
		if e.Message != "" {
			return e.Message
		}
	}
	return strings.TrimSpace(string(body[:min(len(body), 200)]))
}

// tokenTimes returns the "iat" and "exp" claims of a JWT, zero when absent or
// for any other token. The signature is not checked: the times only decide
// when to renew.
func tokenTimes(token string) (issued, expires time.Time) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return
	}
	var claims struct {
		Iat int64 `json:"iat"`
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(b, &claims) != nil {
		return
	}
	if claims.Iat != 0 {
		issued = time.Unix(claims.Iat, 0)
	}
	if claims.Exp != 0 {
		expires = time.Unix(claims.Exp, 0)
	}
	return
}
