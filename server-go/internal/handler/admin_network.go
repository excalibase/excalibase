package handler

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/go-chi/chi/v5"
)

// AttackReader is the attack view the handler serves.
type AttackReader interface {
	Report(ctx context.Context, window attackview.Window) (*attackview.Report, error)
}

// AdminNetworkHandler serves the admin console's Network tab (EXC-924). Like
// the analytics routes it is for a platform admin's session only: it names
// source addresses.
type AdminNetworkHandler struct {
	attacks AttackReader
	flags   features.Flags
}

func NewAdminNetworkHandler(attacks AttackReader, flags features.Flags) *AdminNetworkHandler {
	return &AdminNetworkHandler{attacks: attacks, flags: flags}
}

// Routes mounts under /api/admin/network. Anyone but a platform admin's session
// gets an unmounted route's 404, and the flag is checked after that.
func (h *AdminNetworkHandler) Routes(r chi.Router) {
	r.Use(staffOnlyOr404)
	r.Use(features.Require(h.flags, features.AttackView))
	r.Get("/attacks", h.read)
}

func (h *AdminNetworkHandler) read(w http.ResponseWriter, r *http.Request) {
	window, ok := windowFromQuery(w, r)
	if !ok {
		return
	}
	report, err := h.attacks.Report(r.Context(), window)
	if err != nil {
		attackFailure(w, err)
		return
	}
	writeJSON(w, report)
}

// windowFromQuery defaults an absent window to one hour; a present one must be
// in the enum, so no query text ever comes from the caller.
func windowFromQuery(w http.ResponseWriter, r *http.Request) (attackview.Window, bool) {
	values := r.URL.Query()["window"]
	if len(values) == 0 {
		return attackview.Window1h, true
	}
	window, err := attackview.ParseWindow(values[0])
	if err != nil || len(values) > 1 {
		httpError(w, attackview.ErrInvalidWindow.Error(), http.StatusBadRequest)
		return "", false
	}
	return window, true
}

// attackFailure says which source is missing without echoing addresses or
// driver text; the detail goes to the log.
func attackFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, attackview.ErrNoDataSource):
		httpError(w, attackview.ErrNoDataSource.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, attackview.ErrSourceFailed):
		log.Printf("WARN: attack view: %v", err)
		httpError(w, attackview.ErrSourceFailed.Error(), http.StatusServiceUnavailable)
	default:
		log.Printf("ERROR: attack view: %v", err)
		httpError(w, "attack view request failed", http.StatusInternalServerError)
	}
}
