package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
)

// While a release owes the app a start the guard neither stops it nor writes, and its crashes do not count afterwards.
func TestTheCrashGuardLeavesAnAppAReleaseOwesAStart(t *testing.T) {
	for name, answer := range map[string]struct {
		owed bool
		err  error
	}{"owed": {true, nil}, "cannot be read": {false, errors.New("the database is away")}} {
		t.Run(name, func(t *testing.T) {
			rig := newGuardRig(t)
			now := answer
			rig.guard.config.Owed = func(context.Context, string, string) (bool, error) { return now.owed, now.err }
			rig.sweepAt(0, 0, "", 0)
			rig.sweepAt(1, 30, "Error", 1)
			if len(rig.stopper.calls)+len(rig.mail.stopped) != 0 {
				t.Fatalf("stopped %v, mails %v", rig.stopper.calls, rig.mail.stopped)
			}
			now.owed, now.err = false, nil
			rig.sweepAt(1, 30, "Error", 1)
			rig.sweepAt(1, 39, "Error", 1)
			if len(rig.stopper.calls) != 0 {
				t.Errorf("the crashes of the outage are held against the app: %v", rig.stopper.calls)
			}
			rig.sweepAt(1, 40, "Error", 1)
			if len(rig.stopper.calls) != 1 || len(rig.mail.stopped) != 1 {
				t.Errorf("ten new crashes: stops %v, mails %v", rig.stopper.calls, rig.mail.stopped)
			}
		})
	}
}

// The guard stops a crashing app in every case. It writes unless a release told the owners within the day.
func TestTheCrashGuardWritesUnlessTheOwnersWereToldLately(t *testing.T) {
	for name, c := range map[string]struct {
		kind  string
		ago   time.Duration
		mails int
	}{
		"told an hour ago":            {apphost.SuspensionNotStarted, time.Hour, 0},
		"told a month ago":            {apphost.SuspensionNotStarted, 30 * 24 * time.Hour, 1},
		"the telling server died":     {apphost.SuspensionTelling, time.Hour, 1},
		"an earlier stop for crashes": {apphost.SuspensionCrashLoop, time.Hour, 1},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newGuardRig(t)
			rig.guard.config.Apps.(*crashApps).apps[0].Suspension = &apphost.Suspension{Kind: c.kind, At: rig.now.Add(-c.ago)}
			rig.sweepAt(0, 0, "", 0)
			rig.sweepAt(1, 20, "Error", 1)
			if len(rig.stopper.calls) != 1 || len(rig.mail.stopped) != c.mails {
				t.Errorf("stops %v, mails %v, want 1 stop and %d", rig.stopper.calls, rig.mail.stopped, c.mails)
			}
		})
	}
}

type notedApps struct {
	app      *apphost.App
	err      error
	claimed  bool
	claimErr error
	ended    []bool
}

func (n *notedApps) Get(string, string) (*apphost.App, error) { return n.app, n.err }
func (n *notedApps) ClaimNotStarted(string, string, time.Time, time.Time, time.Time) (bool, error) {
	return !n.claimed, n.claimErr
}
func (n *notedApps) EndNotStarted(_, _ string, told bool) error {
	n.ended = append(n.ended, told)
	return nil
}

func noticeOf(apps *notedApps, sender email.Sender, inst *domain.DatabaseInstance, err error) NotStartedNotice {
	owner := memberList{members: []*domain.OrgMember{{Role: "owner", Email: "owner@example.test"}, {Role: "developer", Email: "dev@example.test"}}}
	return NotStartedNotice{Apps: apps, Mail: NewCrashStopMail(owner, sender, "a@example.test", "x", "https://s.example.test/"),
		Project: func(string) (*domain.DatabaseInstance, error) { return inst, err }}
}

func TestTheMailOfAnAppGivenUpSaysWhatToDo(t *testing.T) {
	for name, c := range map[string]struct {
		refused bool
		want    string
	}{
		"tried for a day": {false, "tried for a day and it did not come up. Check its logs and its image, then deploy it again"},
		"plan too small":  {true, "plan or its disk is too small for it. Change the plan or make the app smaller, then start it again"},
	} {
		t.Run(name, func(t *testing.T) { theMailSays(t, c.refused, c.want) })
	}
}

func theMailSays(t *testing.T, refused bool, want string) {
	t.Helper()
	inst, app, _ := stoppedFixture()
	sender, apps := &sentMail{}, &notedApps{app: app}
	noticeOf(apps, sender, inst, nil).Tell(t.Context(), "proj-1", "app-1", refused)
	if len(sender.messages) != 1 {
		t.Fatalf("mails %+v", sender.messages)
	}
	msg := sender.messages[0]
	if len(msg.To) != 1 || msg.To[0] != "owner@example.test" || msg.Subject != `Your app "web" did not start` {
		t.Errorf("to %v, subject %q", msg.To, msg.Subject)
	}
	for _, part := range []string{want, `"web" in project "Shop"`, "https://s.example.test/project/proj-1/containers/app-1"} {
		if !strings.Contains(msg.TextBody, part) {
			t.Errorf("mail lacks %q: %s", part, msg.TextBody)
		}
	}
	if strings.Contains(msg.TextBody, "account") {
		t.Errorf("another owner reads about an account that is not theirs: %s", msg.TextBody)
	}
	if len(apps.ended) != 1 || !apps.ended[0] {
		t.Errorf("not noted that they know: %v", apps.ended)
	}
}

// Nothing is sent, and nothing noted as told: then the guard's own mail still goes out.
func TestNoMailAboutAnAppGivenUp(t *testing.T) {
	inst, app, _ := stoppedFixture()
	away := errors.New("the database is away")
	status := func(s domain.ProvisioningStage) *domain.DatabaseInstance {
		going := *inst
		going.Status = string(s)
		return &going
	}
	for name, c := range map[string]struct {
		apps *notedApps
		inst *domain.DatabaseInstance
		err  error
	}{
		"app gone":                       {&notedApps{}, inst, nil},
		"app cannot be read":             {&notedApps{err: away}, inst, nil},
		"project gone":                   {&notedApps{app: app}, nil, nil},
		"project cannot be read":         {&notedApps{app: app}, nil, away},
		"project waits for its deletion": {&notedApps{app: app}, status(domain.StatusPendingDeletion), nil},
		"project is being deleted":       {&notedApps{app: app}, status(domain.StatusDeleting), nil},
		"another server tells them":      {&notedApps{app: app, claimed: true}, inst, nil},
		"the note cannot be written":     {&notedApps{app: app, claimErr: errors.New("could not extend file")}, inst, nil},
	} {
		t.Run(name, func(t *testing.T) {
			sender := &sentMail{}
			noticeOf(c.apps, sender, c.inst, c.err).Tell(t.Context(), "proj-1", "app-1", false)
			if len(sender.messages) != 0 || len(c.apps.ended) != 0 {
				t.Errorf("mails %+v, noted %v", sender.messages, c.apps.ended)
			}
		})
	}
	apps := &notedApps{app: app, err: away}
	NotStartedNotice{Apps: apps}.Tell(t.Context(), "proj-1", "app-1", false) // no mail sender: nothing is read
	if len(apps.ended) != 0 {
		t.Errorf("without a mail sender: noted %v", apps.ended)
	}
}

// hungMail answers only when it is no longer waited for.
type hungMail struct{}

func (hungMail) Send(ctx context.Context, _ email.Message) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestAMailThatDoesNotGoOutIsNotNotedAsTold(t *testing.T) {
	inst, app, _ := stoppedFixture()
	for name, sender := range map[string]email.Sender{"refused": &sentMail{err: errors.New("mail server down")}, "hangs": hungMail{}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				apps, began := &notedApps{app: app}, time.Now()
				noticeOf(apps, sender, inst, nil).Tell(t.Context(), "proj-1", "app-1", false)
				if took := time.Since(began); took >= tellingEnds {
					t.Errorf("took %s, another server tells them after %s", took, tellingEnds)
				}
				if len(apps.ended) != 1 || apps.ended[0] {
					t.Errorf("noted %v, want not told", apps.ended)
				}
			})
		})
	}
}
