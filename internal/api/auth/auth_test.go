// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
)

// echoIdentity is a terminal handler that reports what the middleware attached,
// so a test can tell "rejected" from "admitted as nobody".
func echoIdentity(t *testing.T) (http.Handler, *Identity) {
	t.Helper()
	var seen Identity
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := FromContext(r.Context()); ok {
			seen = id
		}
		w.WriteHeader(http.StatusOK)
	})
	return h, &seen
}

func TestDisabledSSOAttributesEveryRequestToDevUser(t *testing.T) {
	a, err := New(context.Background(), Config{DevUser: "local-dev"})
	if err != nil {
		t.Fatal(err)
	}
	h, seen := echoIdentity(t)
	rr := httptest.NewRecorder()
	a.Middleware(h).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/builds", nil))

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 with SSO off", rr.Code)
	}
	if seen.Owner() != "local-dev" {
		t.Fatalf("owner = %q, want local-dev", seen.Owner())
	}
}

// With SSO on, a request carrying no credential must not reach the handler at
// all. The regression this guards: admitting it with an empty identity, which
// every ownership check would then read as an anonymous user.
func TestEnabledSSORejectsMissingAndMalformedCredentials(t *testing.T) {
	a, err := New(context.Background(), Config{
		Enabled: true,
		JWKSURL: "https://example.invalid/keys",
		Issuer:  "https://example.invalid/",
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, header string }{
		{"no header", ""},
		{"empty bearer", "Bearer "},
		{"wrong scheme", "Basic dXNlcjpwYXNz"},
		{"raw token without scheme", "token-without-scheme"},
		{"garbage token", "Bearer not-a-jwt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, seen := echoIdentity(t)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/builds", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rr := httptest.NewRecorder()
			a.Middleware(h).ServeHTTP(rr, req)

			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rr.Code)
			}
			if seen.Owner() != "" {
				t.Fatalf("handler ran with identity %+v; it must not run at all", *seen)
			}
			if got := rr.Header().Get("WWW-Authenticate"); got == "" {
				t.Error("no WWW-Authenticate header; the client cannot tell this is recoverable")
			}
			var body struct {
				Error struct{ Code, Message string } `json:"error"`
			}
			if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
				t.Fatalf("body is not the API's error shape: %v", err)
			}
			if body.Error.Code != "UNAUTHENTICATED" {
				t.Errorf("code = %q, want UNAUTHENTICATED", body.Error.Code)
			}
		})
	}
}

// The reason a token failed must not leak: "expired" versus "bad signature"
// tells an attacker which half of a guess was right.
func TestRejectionMessageIsUniform(t *testing.T) {
	a, _ := New(context.Background(), Config{
		Enabled: true, JWKSURL: "https://example.invalid/keys", Issuer: "https://example.invalid/",
	})
	msg := func(header string) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/builds", nil)
		req.Header.Set("Authorization", header)
		rr := httptest.NewRecorder()
		a.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rr, req)
		var body struct {
			Error struct{ Message string } `json:"error"`
		}
		_ = json.NewDecoder(rr.Body).Decode(&body)
		return body.Error.Message
	}
	if a, b := msg("Bearer not-a-jwt"), msg("Bearer eyJhbGciOiJSUzI1NiJ9.e30.bad"); a != b {
		t.Fatalf("distinguishable rejections: %q vs %q", a, b)
	}
}

func TestOwnerPrefersIDSIDAndZeroValueOwnsNothing(t *testing.T) {
	if got := (Identity{IDSID: "abc", Subject: "oid-1"}).Owner(); got != "abc" {
		t.Errorf("owner = %q, want the IDSID", got)
	}
	if got := (Identity{Subject: "oid-1"}).Owner(); got != "oid-1" {
		t.Errorf("owner = %q, want the subject as fallback", got)
	}
	if got := (Identity{}).Owner(); got != "" {
		t.Errorf("zero identity owns %q; it must own nothing", got)
	}
}

func TestEnabledSSORequiresIssuerAndJWKS(t *testing.T) {
	if _, err := New(context.Background(), Config{Enabled: true}); err == nil {
		t.Fatal("SSO enabled with no issuer or JWKS URL was accepted")
	}
}

// The frontend renews its token and retries when the API answers 401, so a 401
// with code UNAUTHENTICATED for an expired token is the contract it relies on.
// go-oidc checks exp with no leeway: one second past expiry is refused, while the
// same token unexpired is admitted.
func TestExpiredTokenIsRefusedAsUnauthenticated(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &oidctest.Server{
		PublicKeys: []oidctest.PublicKey{{PublicKey: priv.Public(), KeyID: "k1", Algorithm: oidc.RS256}},
	}
	srv := httptest.NewServer(issuer)
	defer srv.Close()
	issuer.SetIssuer(srv.URL)

	a, err := New(context.Background(), Config{
		Enabled: true, JWKSURL: srv.URL + "/keys", Issuer: srv.URL, Audience: "spa-client",
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(exp time.Time) (*httptest.ResponseRecorder, bool) {
		claims := fmt.Sprintf(`{"iss":%q,"aud":"spa-client","sub":"oid-1","enterpriseID":"abc","exp":%d}`,
			srv.URL, exp.Unix())
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.Header.Set("Authorization", "Bearer "+oidctest.SignIDToken(priv, "k1", oidc.RS256, claims))
		h, seen := echoIdentity(t)
		rr := httptest.NewRecorder()
		a.Middleware(h).ServeHTTP(rr, req)
		return rr, seen.Owner() == "abc"
	}

	if rr, admitted := call(time.Now().Add(time.Hour)); rr.Code != http.StatusOK || !admitted {
		t.Fatalf("unexpired token: status %d, admitted %v; want 200 as abc", rr.Code, admitted)
	}

	rr, admitted := call(time.Now().Add(-time.Second))
	if rr.Code != http.StatusUnauthorized || admitted {
		t.Fatalf("expired token: status %d, admitted %v; want 401 and refused", rr.Code, admitted)
	}
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "UNAUTHENTICATED" || body.Error.Message != "invalid or expired token" {
		t.Errorf("expired token: error %+v, want UNAUTHENTICATED / invalid or expired token", body.Error)
	}
}
