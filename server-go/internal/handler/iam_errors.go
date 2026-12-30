package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// staleSignIn is said to a write refused because an undo reset the caller's credentials since it signed in.
const staleSignIn = "your sign-in ended; sign in again"

// iamRefusals are the store's refusals and what each is told: a missing thing is 404, a clash 409, a change the
// caller may not make 403, an input that is wrong 400.
var iamRefusals = []struct {
	err    error
	status int
}{
	{storage.ErrOrgNotFound, http.StatusNotFound},
	{storage.ErrPolicyNotFound, http.StatusNotFound},
	{storage.ErrOrgMemberNotFound, http.StatusNotFound},
	{storage.ErrUserNotFound, http.StatusNotFound},
	{storage.ErrAttachmentNotFound, http.StatusNotFound},
	{storage.ErrServiceAccountNotFound, http.StatusNotFound},
	{storage.ErrServiceAccountKeyGone, http.StatusNotFound},
	{storage.ErrServiceAccountNameTaken, http.StatusConflict},
	{storage.ErrServiceAccountLimit, http.StatusConflict},
	{storage.ErrServiceAccountDisabled, http.StatusConflict},
	{storage.ErrServiceAccountKeyLimit, http.StatusConflict},
	{storage.ErrServiceAccountName, http.StatusBadRequest},
	{storage.ErrServiceAccountKeyLifetime, http.StatusBadRequest},
	{storage.ErrActorNotAllowed, http.StatusForbidden},
	{storage.ErrOwnerOnly, http.StatusForbidden},
	{storage.ErrBeyondActor, http.StatusForbidden},
	{storage.ErrDenyOwnRemoval, http.StatusForbidden},
	{storage.ErrAccountableOwner, http.StatusConflict},
	{storage.ErrLastOwner, http.StatusConflict},
	{storage.ErrPolicyNameTaken, http.StatusConflict},
	{storage.ErrPolicyAttached, http.StatusConflict},
	{storage.ErrPolicyLimitReached, http.StatusConflict},
	{storage.ErrAttachmentLimit, http.StatusConflict},
	{storage.ErrAttachmentExists, http.StatusConflict},
	{storage.ErrPolicyDenyFlagChanged, http.StatusConflict},
	{storage.ErrMembershipRaced, http.StatusConflict},
	{storage.ErrRoleMoved, http.StatusConflict},
	{storage.ErrPolicyNameInvalid, http.StatusBadRequest},
	{storage.ErrScopeInvalid, http.StatusBadRequest},
	{errUnknownProject, http.StatusBadRequest},
	{errProjectByID, http.StatusBadRequest},
	{errDenyOfCreate, http.StatusBadRequest},
	{errScopeNotProject, http.StatusBadRequest},
}

// refusalOf is the status and the words for an error from the IAM store. An error it does not know is a plain 500.
func refusalOf(err error) (int, string) {
	if errors.Is(err, credgen.ErrStale) {
		return http.StatusUnauthorized, staleSignIn
	}
	for _, known := range iamRefusals {
		if errors.Is(err, known.err) {
			return known.status, err.Error()
		}
	}
	return http.StatusInternalServerError, "the change could not be made"
}
