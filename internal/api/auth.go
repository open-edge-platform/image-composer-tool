// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"crypto/subtle"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// downloadTicketTTL bounds how long a download ticket can wait to be used.
const downloadTicketTTL = 60 * time.Second

// downloadPath matches the file downloads a ticket may unlock.
var downloadPath = regexp.MustCompile(`^/api/v1/builds/[^/]+/(template|logfile|artifacts/[^/]+)$`)

// apiAuth holds the API token and the single-use download tickets issued
// against it. A browser download cannot send an Authorization header, so the UI
// trades the token for a ticket bound to one path and redeems it in the URL.
type apiAuth struct {
	bearer  []byte
	mu      sync.Mutex
	tickets map[string]downloadTicket
}

type downloadTicket struct {
	path    string
	expires time.Time
}

func newAPIAuth(token string) *apiAuth {
	return &apiAuth{bearer: []byte("Bearer " + token), tickets: map[string]downloadTicket{}}
}

func (a *apiAuth) validBearer(r *http.Request) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), a.bearer) == 1
}

// issueTicket returns a new ticket for path, dropping any expired ones.
func (a *apiAuth) issueTicket(path string) (string, error) {
	t, err := newAPIToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, v := range a.tickets {
		if now.After(v.expires) {
			delete(a.tickets, k)
		}
	}
	a.tickets[t] = downloadTicket{path: path, expires: now.Add(downloadTicketTTL)}
	return t, nil
}

// redeemTicket consumes ticket and reports whether it was issued for path and
// has not expired. A ticket works once, whatever the outcome.
func (a *apiAuth) redeemTicket(ticket, path string) bool {
	if ticket == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.tickets[ticket]
	delete(a.tickets, ticket)
	return ok && t.path == path && time.Now().Before(t.expires)
}

// requireToken rejects /api/ requests with 401 before the handler runs unless
// they carry "Authorization: Bearer <token>", or are a GET download redeeming a
// ticket for that exact path. The UI's static files are not gated: the browser
// needs them to read the token from the URL fragment.
func requireToken(next http.Handler, a *apiAuth) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && !a.validBearer(r) &&
			(r.Method != http.MethodGet || !a.redeemTicket(r.URL.Query().Get("ticket"), r.URL.Path)) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="image-composer-tool"`)
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED",
				"missing or invalid API token: open the address printed by image-composer-tool serve")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleCreateDownloadTicket handles POST /download-tickets: it returns a ticket
// that lets a GET of one build file (path, unescaped) succeed once within
// downloadTicketTTL when passed as ?ticket=.
func (s *Server) handleCreateDownloadTicket(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if !downloadPath.MatchString(req.Path) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "path is not a build file download")
		return
	}
	t, err := s.auth.issueTicket(req.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "could not issue a download ticket")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ticket": t})
}
