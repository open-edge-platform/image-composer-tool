// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// The blank-page bug: index.html names content-hashed bundles, and was served
// with no cache headers, so a browser could hold a copy from an earlier run of a
// server on the same port. Its bundle no longer existed, and the SPA fallback
// answered that request with index.html at status 200 — HTML where a module
// script was expected. The browser refuses to execute it and renders nothing,
// with no failed request to point at.
func TestSPAHandlerDoesNotServeHTMLForMissingBundles(t *testing.T) {
	assets := fstest.MapFS{
		"index.html":        {Data: []byte(`<script src="/assets/app-new.js">`)},
		"assets/app-new.js": {Data: []byte("console.log(1)")},
		"favicon.svg":       {Data: []byte("<svg/>")},
	}
	h := spaHandler(assets)

	get := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr
	}

	t.Run("a bundle this build does not have is a 404", func(t *testing.T) {
		rr := get("/assets/app-stale.js")
		if rr.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (serving HTML here is what blanks the page)", rr.Code)
		}
		if ct := rr.Header().Get("Content-Type"); ct == "text/html; charset=utf-8" {
			t.Errorf("Content-Type = %q; a missing script must not come back as HTML", ct)
		}
	})

	t.Run("index.html is revalidated", func(t *testing.T) {
		if cc := get("/").Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("Cache-Control = %q, want no-cache; a cached index outlives the bundles it names", cc)
		}
	})

	t.Run("client-side routes still fall back to index.html", func(t *testing.T) {
		rr := get("/builds")
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 — deep links must still resolve", rr.Code)
		}
	})

	t.Run("real assets are still served", func(t *testing.T) {
		if rr := get("/assets/app-new.js"); rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
	})
}
