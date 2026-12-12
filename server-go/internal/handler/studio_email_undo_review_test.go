package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const accountUndonePath = "/api/auth/email-change/undone"

func listedChange(kind, subject string) domain.AccessChangeListed {
	return domain.AccessChangeListed{Kind: kind, OrgID: "org-1", OrgName: "Acme", Subject: subject, At: time.Unix(1_800_000_000, 0).UTC()}
}

// The undo rolls back no role, policy or service-account change: its mail counts each
// kind it listed and sends the owner to the list, and the audit row counts them too.
func TestEmailChange_RevertListsWhatItDidNotRollBack(t *testing.T) {
	f := newAccountFixture(t)
	_, revert := f.confirmed(t)
	f.changes.took = domain.StudioEmailRevert{Listed: []domain.AccessChangeListed{
		listedChange(domain.AccessChangeOrgAccess, "a@example.test"), listedChange(domain.AccessChangeOrgAccess, "b@example.test"),
		listedChange(domain.AccessChangePolicyEdit, "readers"), listedChange(domain.AccessChangeMemberKept, "c@example.test"),
	}}
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	last := f.mail.sent[len(f.mail.sent)-1]
	for _, want := range []string{"2 role or access changes", "1 policy edit", "1 member kept as the only owner of their org", accountStudioURL + "/account/security"} {
		if !strings.Contains(last.TextBody, want) || !strings.Contains(last.HTMLBody, want) {
			t.Fatalf("undo notice lacks %q:\n%s", want, last.TextBody)
		}
	}
	entry := f.audit.entries[len(f.audit.entries)-1]
	if !strings.Contains(entry.Details, `"listed":{"member_kept":1,"org_access":2,"policy_edit":1}`) {
		t.Fatalf("audit details %q do not count what the undo listed", entry.Details)
	}
}

func TestEmailChange_RevertListsNothingWhenNothingWasChanged(t *testing.T) {
	f := newAccountFixture(t)
	_, revert := f.confirmed(t)
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	last := f.mail.sent[len(f.mail.sent)-1]
	if strings.Contains(last.TextBody, "not undone") || strings.Contains(last.TextBody, "/account/security") {
		t.Fatalf("the notice lists changes though there were none:\n%s", last.TextBody)
	}
}

type undoneView struct {
	Undone *domain.StudioEmailUndoReview `json:"undone"`
}

// Studio reads the caller's own last undo review; an account with none gets null.
func TestEmailChange_UndoneShowsTheCallersLastReview(t *testing.T) {
	f := newAccountFixture(t)
	w := f.call(http.MethodGet, accountUndonePath, f.session, "")
	var empty undoneView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &empty) != nil || empty.Undone != nil || !strings.Contains(w.Body.String(), `"undone":null`) {
		t.Fatalf("no undo: %d %s", w.Code, w.Body.String())
	}
	f.changes.reviews = map[string]*domain.StudioEmailUndoReview{mfaUserID: {
		RevertedAt: time.Unix(1_800_000_100, 0).UTC(), Since: time.Unix(1_799_950_000, 0).UTC(),
		Changes: []domain.AccessChangeListed{listedChange(domain.AccessChangeProjectRole, "a@example.test")},
	}}
	w = f.call(http.MethodGet, accountUndonePath, f.session, "")
	var got undoneView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Undone == nil || len(got.Undone.Changes) != 1 ||
		got.Undone.Changes[0].Kind != domain.AccessChangeProjectRole || got.Undone.Changes[0].OrgName != "Acme" {
		t.Fatalf("the review: %d %s", w.Code, w.Body.String())
	}
	if w := f.call(http.MethodGet, accountUndonePath, "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("an anonymous caller read a review: %d", w.Code)
	}
}
