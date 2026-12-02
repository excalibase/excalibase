package handler

import (
	"context"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/go-chi/chi/v5"
)

// AdminAttentionHandler serves the lists of the console's "needs attention"
// card a page at a time. It has the console's gate: manage_orgs and a signed-in
// session, since the rows name accounts by address.
type AdminAttentionHandler struct {
	attention *adminconsole.Attention
	execDisks func() []ExecDiskApp
}

// ExecDiskApp is an app whose running container still mounts its disk executable (EXC-844).
type ExecDiskApp struct {
	ProjectID string `json:"projectId"`
	AppID     string `json:"appId"`
}

// WithExecDisks adds the list of apps whose disk is not yet noexec, where the runtime can tell; without
// it the route is not mounted.
func (h *AdminAttentionHandler) WithExecDisks(source func() []ExecDiskApp) *AdminAttentionHandler {
	h.execDisks = source
	return h
}

// ExecDisks answers how many apps still run on an executable disk, and which: the rollout of noexec
// is finished when the count reaches 0.
func (h *AdminAttentionHandler) ExecDisks(w http.ResponseWriter, _ *http.Request) {
	apps := h.execDisks()
	if apps == nil {
		apps = []ExecDiskApp{}
	}
	writeJSON(w, struct {
		Count int           `json:"count"`
		Apps  []ExecDiskApp `json:"apps"`
	}{len(apps), apps})
}

func NewAdminAttentionHandler(attention *adminconsole.Attention) *AdminAttentionHandler {
	return &AdminAttentionHandler{attention: attention}
}

// Routes mounts under /api/admin/attention; the caller has authenticated the request.
func (h *AdminAttentionHandler) Routes(r chi.Router) {
	r.Use(auth.RequirePermission(auth.PermManageOrgs))
	r.Use(requireSession)
	r.Get("/suspensions", attentionRead(h.attention.Suspensions, "attention suspensions"))
	r.Get("/failed-projects", attentionRead(h.attention.FailedProjects, "attention failed projects"))
	if h.execDisks != nil {
		r.Get("/exec-disks", h.ExecDisks)
	}
}

func attentionRead[T any](read func(ctx context.Context, cursor string, limit int) (adminconsole.CursorPage[T], error), what string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, err := optionalInt(r.URL.Query().Get("limit"))
		if err != nil {
			httpError(w, err.Error(), http.StatusBadRequest)
			return
		}
		page, err := read(r.Context(), r.URL.Query().Get("cursor"), limit)
		if err != nil {
			consoleFailure(w, what, err)
			return
		}
		writeJSON(w, page)
	}
}
