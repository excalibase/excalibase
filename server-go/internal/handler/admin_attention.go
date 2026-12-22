package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/go-chi/chi/v5"
)

// AdminAttentionHandler serves the lists of the console's "needs attention"
// card a page at a time. It has the console's gate: manage_orgs and a signed-in
// session, since the rows name accounts by address.
type AdminAttentionHandler struct {
	attention *adminconsole.Attention
	execDisks func() ExecDiskScan
}

// ExecDiskApp is an app whose running container still mounts its disk executable (EXC-844).
type ExecDiskApp struct {
	ProjectID string `json:"projectId"`
	AppID     string `json:"appId"`
	// Reason is why the disk can be run from, e.g. "created before noexec".
	Reason string `json:"reason"`
}

// ExecDiskScan is the runtime's last look at the disks. Without a successful scan the route answers
// 503, not a count of 0 that nothing checked.
type ExecDiskScan struct {
	Apps      []ExecDiskApp
	ScannedAt time.Time
	// Stale: the latest scan failed; Apps is from ScannedAt.
	Stale bool
}

// WithExecDisks adds the list of apps whose disk is not yet noexec, where the runtime can tell; without
// it the route is not mounted.
func (h *AdminAttentionHandler) WithExecDisks(source func() ExecDiskScan) *AdminAttentionHandler {
	h.execDisks = source
	return h
}

// ExecDisks answers how many apps still run on an executable disk, and which: the rollout of noexec
// is finished when the count reaches 0.
func (h *AdminAttentionHandler) ExecDisks(w http.ResponseWriter, _ *http.Request) {
	scan := h.execDisks()
	if scan.ScannedAt.IsZero() {
		httpError(w, "no scan of the app disks has succeeded yet", http.StatusServiceUnavailable)
		return
	}
	apps := scan.Apps
	if apps == nil {
		apps = []ExecDiskApp{}
	}
	writeJSON(w, struct {
		Count     int           `json:"count"`
		Apps      []ExecDiskApp `json:"apps"`
		ScannedAt time.Time     `json:"scannedAt"`
		Stale     bool          `json:"stale"`
	}{len(apps), apps, scan.ScannedAt, scan.Stale})
}

// WithStuckAccounts adds the list of account deletions that cannot finish (EXC-1127); without it the route is not mounted.
func (h *AdminAttentionHandler) WithStuckAccounts(source adminconsole.StuckAccountSource) *AdminAttentionHandler {
	h.attention.WithStuckAccounts(source)
	return h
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
	r.Get("/stuck-containers", attentionRead(h.attention.StuckContainers, "attention stuck containers"))
	if h.attention.HasStuckAccounts() {
		r.Get("/stuck-account-deletions", attentionRead(h.attention.StuckAccounts, "attention stuck account deletions"))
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
