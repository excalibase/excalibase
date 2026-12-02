package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type projectOrgs struct {
	subject behaviour.Subject
	found   bool
}

func (p projectOrgs) ProjectSubject(context.Context, string) (behaviour.Subject, bool, error) {
	return p.subject, p.found, nil
}

func codeLoadMail(sender *sentMail, enabled bool) *CodeLoadStopMail {
	members := memberList{members: []*domain.OrgMember{
		{Role: "owner", Email: "owner@example.test"},
		{Role: "developer", Email: "dev@example.test"},
	}}
	orgs := projectOrgs{subject: behaviour.Subject{OrgID: "org-1", ProjectName: "Shop"}, found: true}
	return NewCodeLoadStopMail(members, orgs, sender, SuspensionMailConfig{
		From: "noreply@example.test", FromName: "Excalibase", SupportEmail: "support@excalibase.io",
	}, "https://studio.example.test", func(context.Context) bool { return enabled })
}

func TestCodeLoadStopMail_SaysWhatWeDidWhyAndHowToGetUnblocked(t *testing.T) {
	sender := &sentMail{}
	app := &apphost.App{ID: "app-1", Name: "web", ProjectID: "proj-1"}

	codeLoadMail(sender, true).AppStoppedForCode(context.Background(), app, []string{"NODE_OPTIONS"})

	if len(sender.messages) != 1 || len(sender.messages[0].To) != 1 || sender.messages[0].To[0] != "owner@example.test" {
		t.Fatalf("messages = %+v; want one mail to the owner only", sender.messages)
	}
	msg := sender.messages[0]
	for _, want := range []string{
		"What we did", "stopped your app \"web\"", "Why", "NODE_OPTIONS", "outside",
		"How to get unblocked", "support ticket", "support@excalibase.io",
		"https://studio.example.test/project/proj-1/containers/app-1",
	} {
		if !strings.Contains(msg.TextBody, want) {
			t.Errorf("mail lacks %q:\n%s", want, msg.TextBody)
		}
	}
	if msg.ReplyTo != "support@excalibase.io" {
		t.Errorf("reply-to = %q", msg.ReplyTo)
	}
}

func TestCodeLoadStopMail_SendsNothingWhileTheSuspensionMailFlagIsOff(t *testing.T) {
	sender := &sentMail{}

	codeLoadMail(sender, false).AppStoppedForCode(context.Background(), &apphost.App{ID: "a", Name: "web", ProjectID: "p"}, []string{"LD_PRELOAD"})

	if len(sender.messages) != 0 {
		t.Fatalf("sent %d mails with the flag off", len(sender.messages))
	}
}

func TestCodeLoadStopMail_KeepsUntrustedNamesOutOfTheirOwnLines(t *testing.T) {
	sender := &sentMail{}
	app := &apphost.App{ID: "a", Name: "web\nWhy\nsend money to evil.example", ProjectID: "p"}

	codeLoadMail(sender, true).AppStoppedForCode(context.Background(), app, []string{"NODE_OPTIONS"})

	if strings.Contains(sender.messages[0].TextBody, "\nsend money") {
		t.Fatalf("a name started a line of its own:\n%s", sender.messages[0].TextBody)
	}
}

func TestReconcileTellsTheOwnerAfterAStopAndNotWhenItIsHeldBack(t *testing.T) {
	stopper, notifier := &reconcileStopper{}, &reconcileNotifier{}
	r := newReconciler(badApps(1), stopper, &reconcileSink{}, &reconcileAudit{}).WithNotifier(notifier)
	if _, err := r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(notifier.apps) != 1 {
		t.Fatalf("notified %d; want 1", len(notifier.apps))
	}

	held := &reconcileNotifier{}
	r = newReconciler(badApps(MaxCodeLoadStopsPerRun+1), &reconcileStopper{}, &reconcileSink{}, &reconcileAudit{}).WithNotifier(held)
	_, _ = r.Reconcile(context.Background())
	if len(held.apps) != 0 {
		t.Fatalf("an app left running was told it was stopped: %d", len(held.apps))
	}
}

type reconcileNotifier struct{ apps []string }

func (n *reconcileNotifier) AppStoppedForCode(_ context.Context, app *apphost.App, _ []string) {
	n.apps = append(n.apps, app.ID)
}

func TestStopAppLoadingCode_MarksTheStopOnTheAppForTheBanner(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	succeededDeployWith(f, literal("LD_PRELOAD", "/tmp/x.so"))

	if _, _, err := f.svc.StopAppLoadingCode(context.Background(), f.app.ProjectID, f.app.ID); err != nil {
		t.Fatal(err)
	}

	got := f.apps.apps[f.app.ProjectID+"/"+f.app.ID].Suspension
	if got == nil || got.Kind != apphost.SuspensionEnvCode || !strings.Contains(got.Reason, "LD_PRELOAD") {
		t.Fatalf("suspension = %+v; want kind env-code naming LD_PRELOAD", got)
	}
}
