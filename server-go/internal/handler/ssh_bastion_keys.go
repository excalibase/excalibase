package handler

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/go-chi/chi/v5"
)

// SSHBastionKeysPath is the bastion's pull of the active keys (EXC-966).
const SSHBastionKeysPath = "/internal/ssh/keys"

// maxKeyCursorBytes is longer than any xid8 written in decimal.
const maxKeyCursorBytes = 20

type sshKeyLister interface {
	KeysAfter(ctx context.Context, after string) (sshkeys.KeyList, error)
}

// SSHBastionKeysHandler serves the bastion's copy of the active keys.
type SSHBastionKeysHandler struct{ keys sshKeyLister }

// NewSSHBastionKeysHandler serves from keys.
func NewSSHBastionKeysHandler(keys sshKeyLister) *SSHBastionKeysHandler {
	return &SSHBastionKeysHandler{keys: keys}
}

// Routes mounts the pull behind its own capability.
func (h *SSHBastionKeysHandler) Routes(r chi.Router) {
	r.With(bastionGate(middleware.SSHBastionKeysReadCapability())).Get(SSHBastionKeysPath, h.list)
}

type keyChangeAnswer struct {
	ID          string     `json:"id"`
	Fingerprint string     `json:"fingerprint"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	Revoked     bool       `json:"revoked"`
}

type keyListAnswer struct {
	Cursor   string            `json:"cursor"`
	Snapshot bool              `json:"snapshot"`
	Keys     []keyChangeAnswer `json:"keys"`
}

// list answers ?after=<cursor> with the changes since it, or a snapshot of
// every active key when after is empty or not a cursor the store can use.
func (h *SSHBastionKeysHandler) list(w http.ResponseWriter, r *http.Request) {
	after := r.URL.Query().Get(sshCursorParam)
	if len(after) > maxKeyCursorBytes {
		writeRawJSON(w, http.StatusBadRequest, errBodyBastionCall)
		return
	}
	list, err := h.keys.KeysAfter(r.Context(), after)
	if err != nil {
		log.Printf("ERROR: ssh bastion key list: %v", err)
		writeRawJSON(w, http.StatusServiceUnavailable, errBodyBastionOffline)
		return
	}
	writeJSON(w, keyListAnswerFor(list))
}

func keyListAnswerFor(list sshkeys.KeyList) keyListAnswer {
	answer := keyListAnswer{Cursor: list.Cursor, Snapshot: list.Snapshot, Keys: make([]keyChangeAnswer, len(list.Keys))}
	for i, key := range list.Keys {
		answer.Keys[i] = keyChangeAnswer{ID: key.ID, Fingerprint: key.Fingerprint, ExpiresAt: key.ExpiresAt, Revoked: key.Revoked}
	}
	return answer
}
