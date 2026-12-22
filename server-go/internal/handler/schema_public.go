package handler

import (
	"context"
	"fmt"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// RestorePublicSchema puts back a public schema the owner dropped before a
// request that may change the schema (EXC-1077). A failure is logged and the
// request runs anyway: it reports its own error.
func (h *SchemaHandler) RestorePublicSchema(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			projectID := chi.URLParam(r, projectParam)
			if err := h.restorePublicSchema(r.Context(), projectID); err != nil {
				log.Printf("restore the public schema of %q: %v", projectID, err)
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (h *SchemaHandler) restorePublicSchema(ctx context.Context, projectID string) error {
	if !isValidID(projectID) {
		return nil
	}
	mysqlProject, err := h.isMySQL(projectID)
	if err != nil || mysqlProject {
		return err
	}
	app, err := h.pools.Open(ctx, projectID)
	if err != nil {
		return err
	}
	var gone, unshared bool
	if err := app.QueryRowContext(ctx, pgroles.PublicSchemaStateSQL).Scan(&gone, &unshared); err != nil {
		return fmt.Errorf("read the public schema: %w", err)
	}
	if gone {
		owner, err := h.pools.OpenOwner(ctx, projectID)
		if err != nil {
			return err
		}
		if _, err := owner.ExecContext(ctx, pgroles.CreatePublicSchemaSQL); err != nil {
			return fmt.Errorf("create the public schema: %w", err)
		}
	}
	if !unshared {
		return nil
	}
	if _, err := app.ExecContext(ctx, pgroles.SharePublicSchemaSQL); err != nil {
		return fmt.Errorf("share the public schema: %w", err)
	}
	return nil
}
