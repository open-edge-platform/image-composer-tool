// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Package auth authenticates callers against Entra ID and carries the resulting
// identity through the request context.
//
// The browser acquires an ID token through MSAL and sends it as a bearer token;
// the server validates it against the tenant's JWKS with an issuer check and
// reads the enterpriseID, name, email and groups claims. Nothing here mints or
// stores a token — Entra remains the only issuer, and the server holds no
// session state.
package auth

import "context"

// Identity is the authenticated caller, reduced to the claims this service acts
// on. It is deliberately not the raw token: handlers should never need to parse
// JWTs, and nothing downstream should be able to forge one by constructing a
// struct literal it found in a public type.
type Identity struct {
	// Subject is the token's `sub`/`oid`, unique and immutable within the tenant.
	Subject string
	// IDSID is the `enterpriseID` claim — the Intel alias a person recognises.
	IDSID string
	Name  string
	Email string
	// Groups is the `groups` claim when the tenant is configured to emit it, and
	// empty otherwise. No authorisation decision currently reads it.
	Groups []string
}

// Owner is the key a build is attributed to, and the key history is filtered by.
//
// It prefers the IDSID because that is the identifier that stays stable when a
// person's display name or primary email changes, and the one an operator can
// read off a row and act on. Subject is the fallback for a tenant that does not
// emit enterpriseID; it is stable too, just opaque. An Identity with neither is
// not authenticated and owns nothing, which is why the zero value returns "".
func (i Identity) Owner() string {
	switch {
	case i.IDSID != "":
		return i.IDSID
	case i.Subject != "":
		return i.Subject
	default:
		return ""
	}
}

// DisplayName is what the UI shows. Falls back through the claims that might be
// populated rather than rendering an empty header.
func (i Identity) DisplayName() string {
	switch {
	case i.Name != "":
		return i.Name
	case i.IDSID != "":
		return i.IDSID
	case i.Email != "":
		return i.Email
	default:
		return "unknown"
	}
}

type ctxKey struct{}

// NewContext returns ctx carrying id.
func NewContext(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext returns the identity the middleware attached. The false result
// means the request never passed through the middleware — callers must treat
// that as unauthenticated rather than as an anonymous user, otherwise a route
// mounted outside the middleware would silently serve everyone's data.
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	return id, ok
}
