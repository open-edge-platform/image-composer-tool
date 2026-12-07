// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

// Config selects how callers are identified.
type Config struct {
	// Enabled turns on real token validation. With it false the server attributes
	// every request to DevUser — usable on a laptop, never on a shared host.
	Enabled bool

	// JWKSURL serves the tenant's signing keys. go-oidc caches them and refetches
	// when a token arrives with an unknown `kid`, so key rotation needs no restart.
	JWKSURL string

	// Issuer is matched against the token's `iss` exactly.
	Issuer string

	// Audience is the app registration's client ID, matched against `aud`. Leaving
	// it empty disables the check, which is what the reference implementation does
	// (`verify_aud: False`) — see the warning in New.
	Audience string

	// DevUser is the identity used when Enabled is false.
	DevUser string
}

// Authenticator validates bearer tokens against a remote JWKS.
type Authenticator struct {
	cfg      Config
	verifier *oidc.IDTokenVerifier
}

// New builds an Authenticator. With SSO disabled it returns one that hands out a
// fixed development identity and never contacts Entra, so a local run needs no
// tenant configuration at all.
func New(ctx context.Context, cfg Config) (*Authenticator, error) {
	if !cfg.Enabled {
		if cfg.DevUser == "" {
			cfg.DevUser = "local-dev"
		}
		logger.Logger().Warnf(
			"AUTHENTICATION DISABLED: every request is attributed to %q, and build "+
				"history is filtered as if one person made all of them. Set the OIDC "+
				"flags to enable real sign-in.", cfg.DevUser)
		return &Authenticator{cfg: cfg}, nil
	}

	if cfg.JWKSURL == "" || cfg.Issuer == "" {
		return nil, errors.New("auth: JWKS URL and issuer are both required when SSO is enabled")
	}

	// Audience verification is what stops a token minted for a *different*
	// application in the same tenant from being replayed here. The reference
	// implementation skips it; we allow that for compatibility but refuse to do it
	// quietly, because with it off any Entra token the tenant issues is accepted.
	if cfg.Audience == "" {
		logger.Logger().Warn(
			"auth: no audience configured — any token this issuer mints will be " +
				"accepted, including ones issued to other applications in the tenant. " +
				"Set the audience to the ICT app registration's client ID.")
	}

	keys := oidc.NewRemoteKeySet(ctx, cfg.JWKSURL)
	verifier := oidc.NewVerifier(cfg.Issuer, keys, &oidc.Config{
		ClientID:             cfg.Audience,
		SkipClientIDCheck:    cfg.Audience == "",
		SupportedSigningAlgs: []string{oidc.RS256},
	})
	return &Authenticator{cfg: cfg, verifier: verifier}, nil
}

// Enabled reports whether real tokens are being validated.
func (a *Authenticator) Enabled() bool { return a.cfg.Enabled }

// entraClaims are the claims read off a validated token. Entra spells the Intel
// alias `enterpriseID`; the rest are standard OIDC.
type entraClaims struct {
	Subject      string   `json:"sub"`
	ObjectID     string   `json:"oid"`
	EnterpriseID string   `json:"enterpriseID"`
	Name         string   `json:"name"`
	Email        string   `json:"email"`
	UPN          string   `json:"preferred_username"`
	Groups       []string `json:"groups"`
}

// Authenticate validates a raw bearer token and returns the caller.
func (a *Authenticator) Authenticate(ctx context.Context, raw string) (Identity, error) {
	if !a.cfg.Enabled {
		return Identity{IDSID: a.cfg.DevUser, Name: a.cfg.DevUser}, nil
	}
	tok, err := a.verifier.Verify(ctx, raw)
	if err != nil {
		return Identity{}, fmt.Errorf("token rejected: %w", err)
	}
	var c entraClaims
	if err := tok.Claims(&c); err != nil {
		return Identity{}, fmt.Errorf("token has unreadable claims: %w", err)
	}

	subject := c.ObjectID
	if subject == "" {
		subject = c.Subject
	}
	email := c.Email
	if email == "" {
		email = c.UPN
	}
	id := Identity{
		Subject: subject,
		IDSID:   c.EnterpriseID,
		Name:    c.Name,
		Email:   email,
		Groups:  c.Groups,
	}
	// A token that validates but carries nothing we can attribute a build to is
	// useless to us: accepting it would file every such caller's builds under the
	// same empty owner, making them visible to each other.
	if id.Owner() == "" {
		return Identity{}, errors.New("token carries neither enterpriseID nor sub")
	}
	return id, nil
}

// Middleware rejects unauthenticated requests and attaches the caller.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := bearerToken(r)
		if err != nil && a.cfg.Enabled {
			unauthorized(w, err.Error())
			return
		}
		id, err := a.Authenticate(r.Context(), raw)
		if err != nil {
			// The reason is logged rather than returned: "expired" vs "bad signature"
			// tells an attacker which half of a guess was right.
			logger.Logger().Warnf("auth: rejected request to %s: %v", r.URL.Path, err)
			unauthorized(w, "invalid or expired token")
			return
		}
		next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), id)))
	})
}

// bearerToken pulls the credential out of the Authorization header.
func bearerToken(r *http.Request) (string, error) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", errors.New("missing Authorization header")
	}
	scheme, token, found := strings.Cut(h, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", errors.New("Authorization header is not a bearer token")
	}
	return token, nil
}

// unauthorized writes the error shape the rest of the API uses, so the frontend
// can read `.error.code` here exactly as it does elsewhere.
func unauthorized(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	// Tells a browser client this is an auth failure it can recover from by
	// re-running the MSAL flow, rather than a permanent error.
	w.Header().Set("WWW-Authenticate", `Bearer realm="ict"`)
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": "UNAUTHENTICATED", "message": msg},
	})
}
