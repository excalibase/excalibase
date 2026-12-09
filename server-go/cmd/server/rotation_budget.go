package main

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// accessKeyLookup says whether a stored credential is an access key.
type accessKeyLookup interface {
	IsAccessKey(ctx context.Context, tokenHash string) bool
}

// rotationBudget makes a rotation spend the create budget, as a rotation mints
// a credential. That holds for every rotation while access keys are on, and
// for an access key whatever the flag says; a legacy token rotated with the
// flag off stays unbudgeted.
func rotationBudget(flags features.Flags, keys accessKeyLookup, budget func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		budgeted := budget(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if features.Enabled(r.Context(), flags, features.AccessKeys) || keys.IsAccessKey(r.Context(), chi.URLParam(r, "tokenHash")) {
				budgeted.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
