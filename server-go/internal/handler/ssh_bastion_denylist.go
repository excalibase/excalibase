package handler

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
	"github.com/go-chi/chi/v5"
)

// SSHBastionDenyListPath is the bastion's pull of the banned source addresses (EXC-966).
const SSHBastionDenyListPath = "/internal/ssh/denylist"

type sshDenyLister interface {
	DenyAfter(ctx context.Context, after string) (sshtunnel.DenyList, error)
}

// SSHBastionDenyListHandler serves the bastion's copy of the address bans.
type SSHBastionDenyListHandler struct{ bans sshDenyLister }

// NewSSHBastionDenyListHandler serves from bans.
func NewSSHBastionDenyListHandler(bans sshDenyLister) *SSHBastionDenyListHandler {
	return &SSHBastionDenyListHandler{bans: bans}
}

// Routes mounts the pull behind its own capability.
func (h *SSHBastionDenyListHandler) Routes(r chi.Router) {
	r.With(bastionGate(middleware.SSHBastionDenyListReadCapability())).Get(SSHBastionDenyListPath, h.list)
}

type denyEntryAnswer struct {
	CIDR      string    `json:"cidr"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type denyListAnswer struct {
	Cursor   string            `json:"cursor"`
	Snapshot bool              `json:"snapshot"`
	Entries  []denyEntryAnswer `json:"entries"`
}

// list answers ?after=<cursor> with the bans changed since it, or a snapshot
// of every ban in force when after is empty or not a cursor the store can use.
// Only the address and its expiry are sent: never why, who or how often.
func (h *SSHBastionDenyListHandler) list(w http.ResponseWriter, r *http.Request) {
	after := r.URL.Query().Get(sshCursorParam)
	if len(after) > maxKeyCursorBytes {
		writeRawJSON(w, http.StatusBadRequest, errBodyBastionCall)
		return
	}
	list, err := h.bans.DenyAfter(r.Context(), after)
	if err != nil {
		log.Printf("ERROR: ssh bastion deny-list: %v", err)
		writeRawJSON(w, http.StatusServiceUnavailable, errBodyBastionOffline)
		return
	}
	answer := denyListAnswer{Cursor: list.Cursor, Snapshot: list.Snapshot, Entries: make([]denyEntryAnswer, len(list.Entries))}
	for i, entry := range list.Entries {
		answer.Entries[i] = denyEntryAnswer{CIDR: entry.CIDR, ExpiresAt: entry.ExpiresAt}
	}
	writeJSON(w, answer)
}
