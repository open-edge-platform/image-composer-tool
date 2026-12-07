// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/api/auth"
)

// The split matters in both directions, and both are easy to get wrong:
//
//   - Guarding the SPA makes the app unloadable. The browser cannot fetch the
//     code that performs sign-in, so it can never obtain the token the server is
//     demanding, and the user sees a blank page rather than a login prompt.
//   - Leaving the API open serves other people's build history to anyone.
func TestOnlyTheAPIRequiresAToken(t *testing.T) {
	authn, err := auth.New(context.Background(), auth.Config{
		Enabled: true,
		JWKSURL: "https://example.invalid/keys",
		Issuer:  "https://example.invalid/",
	})
	if err != nil {
		t.Fatal(err)
	}

	reached := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})
	h := authenticateAPI(authn, inner)

	get := func(path string) (int, bool) {
		reached = false
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr.Code, reached
	}

	t.Run("the app and its assets load without a token", func(t *testing.T) {
		for _, p := range []string{"/", "/assets/index-abc123.js", "/favicon.svg", "/builds"} {
			code, served := get(p)
			if code != http.StatusOK || !served {
				t.Errorf("%s = %d (served=%v), want 200; sign-in cannot start if the app will not load",
					p, code, served)
			}
		}
	})

	t.Run("every API route demands one", func(t *testing.T) {
		for _, p := range []string{
			"/api/v1/me",
			"/api/v1/builds",
			"/api/v1/manifest",
			"/api/v1/builds/some-id/logs",
			"/api/v1/builds/some-id/artifacts/image.iso",
			"/api/v1/packages/search",
		} {
			code, served := get(p)
			if code != http.StatusUnauthorized {
				t.Errorf("%s = %d, want 401", p, code)
			}
			if served {
				t.Errorf("%s reached the handler unauthenticated", p)
			}
		}
	})
}
