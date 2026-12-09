// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"mime"
	"net"
	"net/http"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

// maxRequestBodyBytes caps request bodies; the largest bundled template is ~23 KiB.
const maxRequestBodyBytes = 1 << 20

// viteDevOrigin is the Vite development server (web/vite.config.ts).
const viteDevOrigin = "http://localhost:5174"

// listenPort returns the port of a listen address, defaulting to 8080.
func listenPort(addr string) string {
	if _, p, err := net.SplitHostPort(addr); err == nil && p != "" {
		return p
	}
	return "8080"
}

// allowedOrigins returns the browser origins accepted by the API: the UI served
// by ICT on its listen port (8080 by default) and the Vite development server.
func allowedOrigins(addr string) map[string]bool {
	return map[string]bool{"http://localhost:" + listenPort(addr): true, viteDevOrigin: true}
}

// withMiddleware wraps the mux with security headers, origin checks, API token
// authentication, request-body checks, request logging, and panic recovery.
func withMiddleware(next http.Handler, origins map[string]bool, auth *apiAuth) http.Handler {
	return recoverPanic(securityHeaders(logRequests(cors(requireToken(requireJSONBody(next), auth), origins))))
}

// contentSecurityPolicy lets the UI load only its own bundled scripts, styles,
// images and API, and forbids framing, plugins and <base> rewriting.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; " +
	"base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// securityHeaders sets the Content Security Policy and related headers on every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// requireJSONBody rejects state-changing requests that are not
// application/json (415) or whose body exceeds maxRequestBodyBytes (413).
// Requiring JSON forces a CORS preflight, so a cross-origin page cannot slip a
// text/plain "simple request" past the browser's CORS checks.
func requireJSONBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			next.ServeHTTP(w, r)
			return
		}
		if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json")
			return
		}
		if r.ContentLength > maxRequestBodyBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "request body too large")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// cors accepts API requests from a browser only when the Origin is an exact
// match (scheme, host and port) in origins, and rejects any other supplied
// Origin with 403 before the handler runs. Requests without an Origin header
// (same-origin GETs, CLI clients) and the UI's static files pass through.
func cors(next http.Handler, origins map[string]bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && strings.HasPrefix(r.URL.Path, "/api/") {
			if !origins[origin] {
				writeError(w, http.StatusForbidden, "FORBIDDEN_ORIGIN", "origin not allowed")
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Debug level: request logging is useful for troubleshooting but noisy in
		// normal operation (the UI polls GET /builds every few seconds while a
		// compose runs). Run the server with a debug log level to see these.
		logger.Logger().Debugf("%s %s", r.Method, r.URL.Path)
		next.ServeHTTP(w, r)
	})
}

func recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Logger().Errorf("panic serving %s %s: %v", r.Method, r.URL.Path, rec)
				writeError(w, http.StatusInternalServerError, "INTERNAL", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// writeJSON serializes v as JSON with the given status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		logger.Logger().Errorf("encoding response: %v", err)
	}
}

// errorBody mirrors the Error schema in the OpenAPI spec.
type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	var b errorBody
	b.Error.Code = code
	b.Error.Message = msg
	writeJSON(w, status, b)
}
