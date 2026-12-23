package accountdelete

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestDeleteNowDueAtNowAndNoGraceForProjects(t *testing.T) {
	h := newHarness(soloHoldings())
	out, err := h.svc.Request(context.Background(), testUser, true)
	if err != nil {
		t.Fatal(err)
	}
	if !out.DeleteNow || !out.DueAt.Equal(testNow) {
		t.Fatalf("outcome %+v, want due now with no grace", out)
	}
	if got := h.store.requests[0]; !got.DueAt.Equal(testNow) || got.CancelHash != "" {
		t.Fatalf("recorded %+v, want due now and no cancel link", got)
	}
	if len(h.projects.scheduled) != 0 {
		t.Fatalf("scheduled %v: a delete-now deletion gives the projects no 7 days", h.projects.scheduled)
	}
	if !slices.Equal(h.projects.deleted, []string{testProj}) {
		t.Fatalf("deleted now %v, want the solo org's project", h.projects.deleted)
	}
	if h.mail.cancelToken != "" {
		t.Fatal("a cancel link was mailed for a deletion that cannot be cancelled")
	}
}

func TestDeleteNowRemovesTheAccountOnceItsProjectsAreGone(t *testing.T) {
	h := newHarness(soloHoldings())
	h.store.projectsN = 1
	if _, err := h.svc.Request(context.Background(), testUser, true); err != nil {
		t.Fatal(err)
	}
	if h.store.purged {
		t.Fatal("the account went while a project was still being deleted")
	}
	h.store.projectsN = 0
	h.svc.RunDue(context.Background())
	if !h.store.purged || len(h.mail.deleted) != 1 {
		t.Fatalf("purged %v, mailed %v: the sweep must finish a delete-now deletion at once, not after 7 days", h.store.purged, h.mail.deleted)
	}
}

func TestDeleteNowWithNoProjectsGoesInTheCall(t *testing.T) {
	h := newHarness(Holdings{})
	if _, err := h.svc.Request(context.Background(), testUser, true); err != nil {
		t.Fatal(err)
	}
	if !h.store.purged {
		t.Fatal("an account with no projects stayed after delete now")
	}
}

func TestDeleteNowLeavesAProjectWhoseTeardownAlreadyRuns(t *testing.T) {
	h := newHarness(soloHoldings())
	h.projects.status[testProj] = string(domain.StatusDeleting)
	h.store.projectsN = 1
	if _, err := h.svc.Request(context.Background(), testUser, true); err != nil {
		t.Fatal(err)
	}
	if len(h.projects.deleted) != 0 {
		t.Fatalf("deleted %v: a project already being deleted must not be started again", h.projects.deleted)
	}
}

func TestDeleteNowAuditsTheChoice(t *testing.T) {
	h := newHarness(soloHoldings())
	if _, err := h.svc.Request(context.Background(), testUser, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.audit.actions, AuditDeleteNow) {
		t.Fatalf("audit %v has no delete-now row", h.audit.actions)
	}
}

func TestDeleteNowKeepsTheDefaultSevenDays(t *testing.T) {
	h := newHarness(soloHoldings())
	out, err := h.svc.Request(context.Background(), testUser, false)
	if err != nil {
		t.Fatal(err)
	}
	if out.DeleteNow || !out.DueAt.Equal(testNow.Add(GracePeriod)) || len(h.projects.deleted) != 0 || h.mail.cancelToken == "" {
		t.Fatalf("a plain request changed: %+v deleted %v", out, h.projects.deleted)
	}
}

func TestDeleteNowRefusedWithProtectedProjects(t *testing.T) {
	holdings := soloHoldings()
	holdings.Projects[0].Protected = true
	h := newHarness(holdings)
	_, err := h.svc.Request(context.Background(), testUser, true)
	var refused *ProtectedProjectsError
	if !errors.As(err, &refused) || len(h.projects.deleted) != 0 {
		t.Fatalf("got %v, deleted %v: protection must still stop it", err, h.projects.deleted)
	}
}

func TestDeleteNowOfASharedOrgStillRefused(t *testing.T) {
	holdings := soloHoldings()
	holdings.Orgs = append(holdings.Orgs, Org{ID: "org-team", Name: "Team", OtherMembers: 1})
	h := newHarness(holdings)
	_, err := h.svc.Request(context.Background(), testUser, true)
	var refused *SharedOrgsError
	if !errors.As(err, &refused) {
		t.Fatalf("got %v, want the shared org refusal", err)
	}
}

func TestDeleteNowAChoiceCarriedByTheMailedLink(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	if err := h.svc.StartConfirm(ctx, &domain.User{ID: testUser, Email: testEmail}, true); err != nil {
		t.Fatal(err)
	}
	out, err := h.svc.Confirm(ctx, testUser, h.mail.confirmTok)
	if err != nil {
		t.Fatal(err)
	}
	if !out.DeleteNow || !slices.Equal(h.projects.deleted, []string{testProj}) || h.mail.cancelToken != "" {
		t.Fatalf("outcome %+v deleted %v: the link must carry the delete-now choice", out, h.projects.deleted)
	}
}

func TestDeleteNowAProjectThatFailsIsRetriedBySweepAndKeepsTheAccount(t *testing.T) {
	h := newHarness(soloHoldings())
	h.projects.deleteErr = errors.New("teardown failed")
	h.store.projectsN = 1
	if _, err := h.svc.Request(context.Background(), testUser, true); err != nil {
		t.Fatal(err)
	}
	h.svc.RunDue(context.Background())
	if h.store.purged {
		t.Fatal("the account went with a project that was not deleted")
	}
	h.projects.deleteErr = nil
	h.store.projectsN = 0
	h.svc.RunDue(context.Background())
	if !slices.Equal(h.projects.deleted, []string{testProj}) || !h.store.purged {
		t.Fatalf("deleted %v purged %v: the sweep must retry the project and then finish", h.projects.deleted, h.store.purged)
	}
}

// duringGrace is a deletion with the default 7 days, as the cancel link's page finds it.
func duringGrace(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(soloHoldings())
	if _, err := h.svc.Request(context.Background(), testUser, false); err != nil {
		t.Fatal(err)
	}
	return h, h.mail.cancelToken
}

func TestDeleteNowDuringGraceNeedsTheCancelToken(t *testing.T) {
	h, token := duringGrace(t)
	ctx := context.Background()
	for _, wrong := range []string{"", "not-the-token", token + "x"} {
		if _, err := h.svc.DeleteNowWithPassword(ctx, wrong); !errors.Is(err, ErrTokenInvalid) {
			t.Fatalf("token %q: got %v, want ErrTokenInvalid", wrong, err)
		}
	}
	if len(h.projects.deleted) != 0 {
		t.Fatalf("a wrong token deleted %v", h.projects.deleted)
	}
	out, err := h.svc.DeleteNowWithPassword(ctx, token)
	if err != nil || !out.DeleteNow {
		t.Fatalf("got %+v, %v", out, err)
	}
	if !slices.Equal(h.projects.deleted, []string{testProj}) {
		t.Fatalf("deleted %v, want the project deleted now, not left to its 7 days", h.projects.deleted)
	}
}

func TestDeleteNowDuringGraceCannotBeCancelledAfterwards(t *testing.T) {
	h, token := duringGrace(t)
	ctx := context.Background()
	if _, err := h.svc.DeleteNowWithPassword(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Cancel(ctx, token); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("a cancel after delete now got %v, want the same invalid-link answer", err)
	}
	if _, err := h.svc.DeleteNowWithPassword(ctx, token); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("the token worked twice: %v", err)
	}
}

func TestDeleteNowDuringGraceRemovesTheAccountWhenProjectsAreGone(t *testing.T) {
	h, token := duringGrace(t)
	if _, err := h.svc.DeleteNowWithPassword(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if !h.store.purged {
		t.Fatal("the account stayed after delete now during the grace")
	}
}

func TestCancelStillRestoresDuringGrace(t *testing.T) {
	h, token := duringGrace(t)
	if _, err := h.svc.Cancel(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if len(h.projects.deleted) != 0 || h.store.purged {
		t.Fatal("the default path's cancel changed")
	}
}

func TestDeleteNowDuringGraceWaitsOutARunningSchedule(t *testing.T) {
	h, token := duringGrace(t)
	h.store.busy = true
	if _, err := h.svc.DeleteNowWithPassword(context.Background(), token); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy with the token unspent", err)
	}
	h.store.busy = false
	if _, err := h.svc.DeleteNowWithPassword(context.Background(), token); err != nil {
		t.Fatalf("the token was spent by the busy answer: %v", err)
	}
}

// A suspension never takes "delete now" away from the holder (owner decision, EXC-1134).
func TestDeleteNowDuringGraceIsOpenToASuspendedAccount(t *testing.T) {
	h, token := duringGrace(t)
	h.store.holdings.Suspended = true
	if out, err := h.svc.DeleteNowWithPassword(context.Background(), token); err != nil || !out.DeleteNow {
		t.Fatalf("got %+v %v", out, err)
	}
}

func TestDeleteNowDuringGraceAfterTheGraceIsRefused(t *testing.T) {
	h, token := duringGrace(t)
	h.store.dbNow = testNow.Add(GracePeriod + time.Minute)
	if _, err := h.svc.DeleteNowWithPassword(context.Background(), token); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestDeleteNowWithoutPasswordNeedsTheSecondMailedLink(t *testing.T) {
	h, token := duringGrace(t)
	ctx := context.Background()
	if err := h.svc.StartDeleteNowConfirm(ctx, token); err != nil {
		t.Fatal(err)
	}
	if h.mail.nowTok == "" || len(h.projects.deleted) != 0 {
		t.Fatal("starting must mail a link and delete nothing")
	}
	// The cancel token alone never deletes without a password check; the mailed link is the proof.
	if _, err := h.svc.DeleteNowWithLink(ctx, token); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("the cancel token worked as a mailed link: %v", err)
	}
	if _, err := h.svc.DeleteNowWithLink(ctx, h.mail.nowTok); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.projects.deleted, []string{testProj}) {
		t.Fatalf("deleted %v", h.projects.deleted)
	}
}

func TestStartDeleteNowConfirmRefusesAWrongTokenAndMailsNothing(t *testing.T) {
	h, _ := duringGrace(t)
	if err := h.svc.StartDeleteNowConfirm(context.Background(), "wrong"); !errors.Is(err, ErrTokenInvalid) || h.mail.nowTok != "" {
		t.Fatalf("got %v, mailed %q", err, h.mail.nowTok)
	}
}
