package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

// A Studio account's own deletion (EXC-989): a preview, the request (the
// password again, the second step when on, and the account's address typed
// out), the mailed confirmation for an account with no password, and the
// public cancel with the mailed token. Ownership transfer lives here too: it
// is what unblocks the owner of a shared org.

const (
	accountDeleteBodyLimit    = 8 * 1024
	accountDeleteInvalidBody  = "invalid request"
	accountDeleteFailed       = "account deletion failed"
	auditActionTransfer       = "org.ownership_transferred"
	auditResourceOrg          = "org"
	statusPendingDeletion     = "pending"
	statusDeletingNow         = "deleting"
	statusConfirmByEmail      = "confirm_by_email"
	accountDeleteUnavailable  = "account deletion is unavailable"
	accountDeleteNowTyped     = "type the words delete now to confirm"
	transferNeedsPassword     = "set a password first (use the reset link), then transfer the organization"
	accountDeleteConfirmTyped = "type your account's email address to confirm"
)

type accountDeleter interface {
	Preview(ctx context.Context, userID string) (*accountdelete.Holdings, error)
	Request(ctx context.Context, userID string, deleteNow bool) (*accountdelete.Outcome, error)
	StartConfirm(ctx context.Context, user *domain.User, deleteNow bool) error
	Confirm(ctx context.Context, userID, token string) (*accountdelete.Outcome, error)
	Cancel(ctx context.Context, token string) (*accountdelete.Cancelled, error)
	accountDeleteNower
}

type ownershipStore interface {
	TransferOwnership(ctx context.Context, orgID, fromUserID, toUserID string) (*accountdelete.Transfer, error)
}

// stuckHandOver is staff handing the org of a stuck deletion to somebody in it (EXC-1324).
type stuckHandOver interface {
	HandOverChoice(ctx context.Context, userID, orgID string) (*accountdelete.HandOverChoice, error)
	HandOverStuck(ctx context.Context, staffID, userID, orgID, toUserID string) (*accountdelete.Transfer, error)
}

type ownershipNotifier interface {
	OwnershipTransferred(transfer *accountdelete.Transfer)
}

// AccountDeleteHandler serves the account's own deletion and the org ownership transfer.
type AccountDeleteHandler struct {
	svc       accountDeleter
	fresh     freshAuth
	ownership ownershipStore
	notifier  ownershipNotifier
	audit     auditWriter
	users     deletionUsers
	// tokenLimit bounds guesses at a mailed token; nil adds none.
	tokenLimit func(http.Handler) http.Handler
}

func NewAccountDeleteHandler(svc accountDeleter) *AccountDeleteHandler {
	return &AccountDeleteHandler{svc: svc}
}

// SetFreshAuth wires the password (and second step) check; without one every request is refused.
func (h *AccountDeleteHandler) SetFreshAuth(fresh freshAuth) { h.fresh = fresh }

// SetOwnership wires the transfer and its mail; without a store every transfer is refused.
func (h *AccountDeleteHandler) SetOwnership(store ownershipStore, notifier ownershipNotifier) {
	h.ownership, h.notifier = store, notifier
}

// SetAuditLog records transfers; the deletion service audits the deletion itself.
func (h *AccountDeleteHandler) SetAuditLog(audit auditWriter) { h.audit = audit }

// SetUsers wires the account lookup the delete-now route re-checks the password of; without it that route is refused.
func (h *AccountDeleteHandler) SetUsers(users deletionUsers) { h.users = users }

// SetTokenLimit puts a limiter in front of the two routes that take a mailed token.
func (h *AccountDeleteHandler) SetTokenLimit(limit func(http.Handler) http.Handler) {
	h.tokenLimit = limit
}

// SelfRoutes mounts under /api/auth/account behind a signed-in session.
func (h *AccountDeleteHandler) SelfRoutes(r chi.Router) {
	r.Get("/deletion-preview", h.preview)
	r.Post("/delete", h.request)
	h.limited(r).Post("/delete/confirm", h.confirm)
}

// CancelRoute mounts the public cancel, and the public delete-now of the grace period, under /api/auth/account:
// the account is switched off, so no session exists. Both take the mailed token, so they share the guess limit.
func (h *AccountDeleteHandler) CancelRoute(r chi.Router) {
	h.limited(r).Post("/delete/cancel", h.cancel)
	h.limited(r).Post("/delete/now", h.deleteNowDuringGrace)
}

func (h *AccountDeleteHandler) limited(r chi.Router) chi.Router {
	if h.tokenLimit == nil {
		return r
	}
	return r.With(h.tokenLimit)
}

type deletionPreview struct {
	SoloOrgs          []accountdelete.Org     `json:"soloOrgs"`
	SharedOrgs        []accountdelete.Org     `json:"sharedOrgs"`
	Projects          []accountdelete.Project `json:"projects"`
	ProtectedProjects []accountdelete.Project `json:"protectedProjects"`
	// UnscheduledProjects must be deleted first: the deletion cannot schedule them.
	UnscheduledProjects []accountdelete.Project `json:"unscheduledProjects"`
	TeamKeys            []accountdelete.Key     `json:"teamKeys"`
	Keys                []accountdelete.Key     `json:"keys"`
	Suspended           bool                    `json:"suspended"`
	LastAdmin           bool                    `json:"lastAdmin"`
	PendingDueAt        *time.Time              `json:"pendingDueAt,omitempty"`
	CanDelete           bool                    `json:"canDelete"`
	GraceDays           int                     `json:"graceDays"`
}

func (h *AccountDeleteHandler) preview(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	holdings, err := h.svc.Preview(r.Context(), user.ID)
	if err != nil {
		writeAccountDeletionError(w, "preview", err)
		return
	}
	writeJSON(w, deletionPreview{SoloOrgs: holdings.SoloOrgs(), SharedOrgs: holdings.SharedOrgs(), Projects: nonNilSlice(holdings.Projects),
		ProtectedProjects: holdings.ProtectedProjects(), UnscheduledProjects: nonNilSlice(holdings.Unscheduled), TeamKeys: holdings.TeamKeys(), Keys: nonNilSlice(holdings.Keys),
		Suspended: holdings.Suspended, LastAdmin: holdings.LastAdmin, PendingDueAt: holdings.PendingDue,
		CanDelete: accountdelete.Refuse(holdings, true) == nil, GraceDays: int(accountdelete.GracePeriod / (24 * time.Hour))})
}

func nonNilSlice[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

type accountDeleteBody struct {
	Password     string `json:"password"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recoveryCode"`
	Confirm      string `json:"confirm"`
	// DeleteNow skips the 7 days; ConfirmNow is then the words typed to say so (EXC-1111c).
	DeleteNow  bool   `json:"deleteNow"`
	ConfirmNow string `json:"confirmNow"`
}

type deletionTokenBody struct {
	Token string `json:"token"`
}

func decodeAccountDeleteBody(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, accountDeleteBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		httpError(w, accountDeleteInvalidBody, http.StatusBadRequest)
		return false
	}
	return true
}

func (h *AccountDeleteHandler) request(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	var body accountDeleteBody
	if !decodeAccountDeleteBody(w, r, &body) {
		return
	}
	// Before the password and the code: a typo must not spend a one-time code.
	if !strings.EqualFold(strings.TrimSpace(body.Confirm), user.Email) {
		httpError(w, accountDeleteConfirmTyped, http.StatusBadRequest)
		return
	}
	if body.DeleteNow && !typedDeleteNow(body.ConfirmNow) {
		httpError(w, accountDeleteNowTyped, http.StatusBadRequest)
		return
	}
	if h.fresh == nil {
		httpError(w, accountDeleteUnavailable, http.StatusServiceUnavailable)
		return
	}
	byEmail, err := h.fresh.Reauthenticate(r, user, FreshAuthProof{Password: body.Password, Code: body.Code, RecoveryCode: body.RecoveryCode})
	if err != nil {
		h.fresh.RefuseReauth(w, err)
		return
	}
	if byEmail {
		if err := h.svc.StartConfirm(r.Context(), user, body.DeleteNow); err != nil {
			writeAccountDeletionError(w, "start confirm", err)
			return
		}
		writeJSONStatus(w, http.StatusAccepted, map[string]string{statusKey: statusConfirmByEmail})
		return
	}
	outcome, err := h.svc.Request(r.Context(), user.ID, body.DeleteNow)
	if err != nil {
		writeAccountDeletionError(w, "request", err)
		return
	}
	writeJSONStatus(w, http.StatusAccepted, outcomeBody(outcome))
}

func (h *AccountDeleteHandler) confirm(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	var body deletionTokenBody
	if !decodeAccountDeleteBody(w, r, &body) {
		return
	}
	outcome, err := h.svc.Confirm(r.Context(), user.ID, body.Token)
	if err != nil {
		writeAccountDeletionError(w, "confirm", err)
		return
	}
	writeJSONStatus(w, http.StatusAccepted, outcomeBody(outcome))
}

// outcomeBody is the answer to a recorded deletion: pending with its date, or deleting when there is no wait.
func outcomeBody(outcome *accountdelete.Outcome) map[string]any {
	status := statusPendingDeletion
	if outcome.DeleteNow {
		status = statusDeletingNow
	}
	return map[string]any{statusKey: status, "dueAt": outcome.DueAt}
}

func (h *AccountDeleteHandler) cancel(w http.ResponseWriter, r *http.Request) {
	var body deletionTokenBody
	if !decodeAccountDeleteBody(w, r, &body) {
		return
	}
	if _, err := h.svc.Cancel(r.Context(), body.Token); err != nil {
		writeAccountDeletionError(w, cancelVerb, err)
		return
	}
	writeJSON(w, map[string]string{statusKey: "restored"})
}

// writeAccountDeletionError answers a refusal with its reason and anything else with a fixed line.
func writeAccountDeletionError(w http.ResponseWriter, op string, err error) {
	var shared *accountdelete.SharedOrgsError
	var protected *accountdelete.ProtectedProjectsError
	var unscheduled *accountdelete.UnscheduledProjectsError
	switch {
	case errors.As(err, &shared):
		writeJSONStatus(w, http.StatusConflict, map[string]any{outcomeError: shared.Error(), "orgs": shared.Orgs})
	case errors.As(err, &protected):
		writeJSONStatus(w, http.StatusConflict, map[string]any{outcomeError: protected.Error(), "projects": protected.Projects})
	case errors.As(err, &unscheduled):
		writeJSONStatus(w, http.StatusConflict, map[string]any{outcomeError: unscheduled.Error(), "projects": unscheduled.Projects})
	case errors.Is(err, accountdelete.ErrSuspended):
		httpError(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, accountdelete.ErrLastAdmin), errors.Is(err, accountdelete.ErrAlreadyPending), errors.Is(err, accountdelete.ErrBusy),
		errors.Is(err, accountdelete.ErrEmailUndoOpen),
		errors.Is(err, accountdelete.ErrRestoring):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, accountdelete.ErrTokenInvalid):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, accountdelete.ErrNotFound):
		httpError(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, accountdelete.ErrMailUnavailable):
		httpError(w, err.Error(), http.StatusServiceUnavailable)
	default:
		log.Printf("ERROR: account deletion %s: %v", op, err)
		httpError(w, accountDeleteFailed, http.StatusInternalServerError)
	}
}
