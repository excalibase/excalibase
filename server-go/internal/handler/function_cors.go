package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var (
	functionCORSMethods = "GET, POST, PUT, DELETE, PATCH, OPTIONS"
	// What the SDK and common clients send: the publishable key and the role
	// header ride every SDK call.
	functionCORSHeaders = strings.Join([]string{
		"Authorization", "Content-Type", "X-Excalibase-Publishable-Key", "X-Excalibase-Role", "apikey", "x-client-info",
	}, ", ")
)

// SetCorsStore wires the per-project browser-origin allowlist, the one the
// project's GraphQL and REST answer to, for its public functions.
func (h *FunctionHandler) SetCorsStore(s storage.ProjectCorsStore) {
	h.corsStore = s
}

// answerCORS sets the CORS headers a project's allowlist grants the request's
// origin and answers a preflight itself, reporting whether it did. The rule is
// the engine's and auth's (EXC-563): without a store, an unreadable one or an
// unlisted origin the browser gets no grant and a preflight is a 403; an actual
// request is still served, because functions take a bearer token, never a
// cookie, and the browser withholds an ungranted response from the page.
func (h *FunctionHandler) answerCORS(w http.ResponseWriter, r *http.Request, projectID string) bool {
	origin := r.Header.Get("Origin")
	if origin != "" {
		w.Header().Add("Vary", "Origin")
	}
	allowed, err := readCorsGrant(r, projectID, h.corsStore)
	// A read nobody answered ends the call too: the browser could not read the
	// function's answer without a grant, and the next read would wait again.
	if err != nil && origin != "" && (r.Method == http.MethodOptions || errors.Is(err, context.DeadlineExceeded)) {
		// Not a refusal of the origin: the list could not be read.
		writeLookupFailed(w, projectID, err)
		return true
	}
	if allowed != "" {
		w.Header().Set("Access-Control-Allow-Origin", allowed)
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", functionCORSMethods)
			w.Header().Set("Access-Control-Allow-Headers", functionCORSHeaders)
			w.Header().Set("Access-Control-Max-Age", "3600")
		}
	}
	if r.Method != http.MethodOptions {
		return false
	}
	if origin != "" && allowed == "" {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

// corsGrant is the Access-Control-Allow-Origin value for the request, or "".
func (h *FunctionHandler) corsGrant(r *http.Request, projectID string) string {
	return projectCorsGrant(r, projectID, h.corsStore)
}

// projectCorsGrant is readCorsGrant for a caller that serves without a grant when the list cannot be read.
func projectCorsGrant(r *http.Request, projectID string, store storage.ProjectCorsStore) string {
	allowed, err := readCorsGrant(r, projectID, store)
	if err != nil {
		log.Printf("WARN: CORS allowlist for %s unreadable: %v", projectID, err)
	}
	return allowed
}

// readCorsGrant is the Access-Control-Allow-Origin value the project's
// allowlist gives the request's origin, or "".
func readCorsGrant(r *http.Request, projectID string, store storage.ProjectCorsStore) (string, error) {
	origin := r.Header.Get("Origin")
	if origin == "" || store == nil || !isValidID(projectID) {
		return "", nil
	}
	listed, err := storage.Within(r.Context(), callLookupTimeout, func(ctx context.Context) ([]string, error) {
		return store.GetCorsOrigins(ctx, projectID)
	})
	if err != nil {
		return "", err
	}
	if domain.IsCorsWildcard(listed) {
		return "*", nil
	}
	canonical, err := domain.ParseCorsOrigins([]string{origin}, false)
	if err != nil || len(canonical) != 1 {
		return "", nil
	}
	for _, entry := range listed {
		if entry == canonical[0] {
			return origin, nil
		}
	}
	return "", nil
}

// PublicRequireFunctions is middleware.RequireFunctions for the public /functions/v1 routes: those skip
// the global CORS, so a refusal answers the project's own CORS grant first (EXC-965).
func (h *FunctionHandler) PublicRequireFunctions(available bool) func(http.Handler) http.Handler {
	refuse := custommw.RequireFunctions(available)
	return func(next http.Handler) http.Handler {
		refusal := refuse(next)
		if available {
			return refusal
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h.answerCORS(w, r, chi.URLParam(r, snapshotProjectParam)) {
				return
			}
			refusal.ServeHTTP(w, r)
		})
	}
}
