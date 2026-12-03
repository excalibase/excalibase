package handler

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/go-chi/chi/v5"
)

// TenantCapabilities is what the admin console knows of the single host's tenant containers (EXC-683): which still
// hold NET_RAW, and a recreate of one without it.
type TenantCapabilities interface {
	ContainersWithNetRaw(ctx context.Context) ([]provisioner.NetRawContainer, error)
	RecreateWithoutNetRaw(ctx context.Context, name string) error
}

// netRawContainersKey is the field of the list response that holds the containers.
const netRawContainersKey = "containers"

// recreateWithin bounds one recreate, rollback included, however the caller's connection goes.
const recreateWithin = 15 * time.Minute

// containerNameShape is what a managed container's name looks like; the engine's refusal is the real check.
var containerNameShape = regexp.MustCompile(`^excalibase-[a-z0-9][a-z0-9-]{0,200}$`)

// AdminTenantContainersHandler lists the tenant containers that still hold NET_RAW and recreates one when a
// platform admin asks. It never recreates anything by itself: a customer's database restarts only on request.
type AdminTenantContainersHandler struct {
	caps TenantCapabilities
	// one recreate at a time: each stops a database.
	mu sync.Mutex
}

func NewAdminTenantContainersHandler(caps TenantCapabilities) *AdminTenantContainersHandler {
	return &AdminTenantContainersHandler{caps: caps}
}

// Routes mounts under /api/admin/tenant-containers; the caller has authenticated the request. A platform admin's
// signed-in session alone, as the console's other attention routes.
func (h *AdminTenantContainersHandler) Routes(r chi.Router) {
	r.Use(auth.RequirePermission(auth.PermManageOrgs))
	r.Use(requireSession)
	r.Get("/net-raw", h.list)
	r.Post("/net-raw/recreate", h.recreate)
}

func (h *AdminTenantContainersHandler) list(w http.ResponseWriter, r *http.Request) {
	found, err := h.caps.ContainersWithNetRaw(r.Context())
	if err != nil {
		consoleFailure(w, "list tenant containers holding NET_RAW", err)
		return
	}
	if found == nil {
		found = []provisioner.NetRawContainer{}
	}
	writeJSON(w, map[string]any{"count": len(found), netRawContainersKey: found})
}

func (h *AdminTenantContainersHandler) recreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || !containerNameShape.MatchString(body.Name) {
		httpError(w, "the body is {\"name\": \"<container>\"}, a tenant container as listed", http.StatusBadRequest)
		return
	}
	if !h.mu.TryLock() {
		httpError(w, "another recreate is running; wait for it to finish", http.StatusConflict)
		return
	}
	defer h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), recreateWithin)
	defer cancel()
	found, err := h.caps.ContainersWithNetRaw(ctx)
	if err != nil {
		consoleFailure(w, "list tenant containers holding NET_RAW", err)
		return
	}
	if !listedByName(found, body.Name) {
		httpError(w, "no tenant container of that name holds NET_RAW", http.StatusNotFound)
		return
	}
	actor := ""
	if user := auth.GetUser(r.Context()); user != nil {
		actor = user.ID
	}
	log.Printf("admin %s recreates %s without NET_RAW", actor, body.Name)
	if err := h.caps.RecreateWithoutNetRaw(ctx, body.Name); err != nil {
		log.Printf("recreate %s without NET_RAW: %v", body.Name, err)
		// The error says whether the old container is back; it names containers and the engine's words, for an admin.
		httpError(w, safeError(err), http.StatusBadGateway)
		return
	}
	log.Printf("admin %s recreated %s without NET_RAW", actor, body.Name)
	writeJSON(w, map[string]any{"recreated": body.Name})
}

func listedByName(found []provisioner.NetRawContainer, name string) bool {
	for _, one := range found {
		if one.Name == name {
			return true
		}
	}
	return false
}
