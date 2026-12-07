// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/api/auth"
	"github.com/open-edge-platform/image-composer-tool/internal/api/store"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

// ownerOf returns the key the authenticated caller's builds are filed under.
//
// A request that never passed through the auth middleware has no identity, and
// gets "" — which every ownership check treats as owning nothing. That is the
// safe direction: a route accidentally mounted outside the middleware serves
// nobody's history rather than everybody's.
func ownerOf(r *http.Request) string {
	id, ok := auth.FromContext(r.Context())
	if !ok {
		return ""
	}
	return id.Owner()
}

// authenticateAPI requires a token for /api/ and leaves everything else public.
//
// The SPA and its assets have to stay reachable without one: they are the code
// that performs sign-in, so protecting them makes the app unloadable and there
// is no way to obtain the token it would be demanding. The bundle is identical
// for every user and carries no data — everything worth protecting is behind
// the API this does guard.
func authenticateAPI(a *auth.Authenticator, next http.Handler) http.Handler {
	protected := a.Middleware(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			protected.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireOwner writes the standard not-found response unless the caller owns the
// build, and reports whether the request may proceed.
//
// The routes that stream logs or serve files are registered on the mux directly
// rather than generated from the OpenAPI spec, so they do not get an ownership
// check for free — each one calls this first. Not-found rather than forbidden,
// for the same reason as elsewhere: a distinct "forbidden" would confirm that
// somebody else's build exists.
func (s *Server) requireOwner(w http.ResponseWriter, r *http.Request, id string) bool {
	if s.svc.OwnsBuild(id, ownerOf(r)) {
		return true
	}
	writeError(w, http.StatusNotFound, "NOT_FOUND", "build not found")
	return false
}

// handleMe reports the signed-in user. The UI reads it to label the header and
// to confirm the token it holds is one this server actually accepts — MSAL
// having a cached account says nothing about whether the API agrees.
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "not signed in")
		return
	}
	// Recorded here rather than in the middleware so it costs one write per page
	// load instead of one per request. Nothing reads it to make a decision, so a
	// failure is not worth failing the request over.
	if s.store != nil {
		err := s.store.SeeUser(r.Context(), store.User{
			Owner:   id.Owner(),
			Subject: id.Subject,
			IDSID:   id.IDSID,
			Name:    id.Name,
			Email:   id.Email,
		})
		if err != nil {
			logger.Logger().Warnf("could not record sign-in for %s: %v", id.Owner(), err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"owner":       id.Owner(),
		"idsid":       id.IDSID,
		"displayName": id.DisplayName(),
		"email":       id.Email,
		// Lets the UI show that sign-in is bypassed, rather than silently
		// presenting a development identity as if it were a real one.
		"ssoEnabled": s.auth.Enabled(),
	})
}
