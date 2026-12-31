//go:build integration

package handler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// countedMail keeps what was sent; while down it refuses, and slow makes each mail take that long.
type countedMail struct {
	mu   sync.Mutex
	sent []string // "address: subject"
	down bool
	slow time.Duration
}

func (m *countedMail) Send(_ context.Context, msg email.Message) (string, error) {
	time.Sleep(m.slow)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return "", errors.New("the mail server is down")
	}
	m.sent = append(m.sent, strings.Join(msg.To, ",")+": "+msg.Subject)
	return "id", nil
}

func (m *countedMail) count(part string) (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mail := range m.sent {
		if strings.Contains(mail, part) {
			n++
		}
	}
	return n
}

type noAlerts struct{}

func (noAlerts) Track(string, string, bool, func() domain.Alert) service.AlertChange {
	return service.AlertChange{}
}

// crashing is every app of every project restarting as often as it is told.
type crashing struct{ restarts int32 }

func (c *crashing) AppContainerStates(_ context.Context, _, appID string) ([]k8s.ContainerCrash, error) {
	return []k8s.ContainerCrash{{PodUID: appID, Container: "web", RestartCount: c.restarts, LastExit: &k8s.ContainerExit{ExitCode: 1, Reason: "Error"}}}, nil
}
func (c *crashing) DatabaseContainerStates(context.Context, string) ([]k8s.ContainerCrash, error) {
	return nil, nil
}

// mailRig is the release and the crash guard as the server wires them, with a mail that only counts.
type mailRig struct {
	*releaseFixture
	mails  *countedMail
	pods   *crashing
	notice service.NotStartedNotice
}

func newMailRig(t *testing.T) *mailRig {
	f := revFixture(t)
	f.sql(`UPDATE users SET email_verified_at = now()`)
	r := &mailRig{releaseFixture: f, mails: &countedMail{}, pods: &crashing{}}
	r.notice = service.NotStartedNotice{Apps: f.apps, Project: f.store.FindByProjectID, Mail: r.mail()}
	f.suspensions.SetNotStarted(r.notice.Tell)
	return r
}

func (r *mailRig) mail() *service.CrashStopMail {
	return service.NewCrashStopMail(r.store, r.mails, "a@example.test", "x", "").WithOwnerPolicy(&membership.OwnerPolicy{Owners: r.store})
}

func (r *mailRig) guard() *service.CrashGuard {
	return service.NewCrashGuard(service.CrashGuardConfig{Apps: r.apps, Instances: r.store, Pods: r.pods, Stopper: r.deploys,
		Alerts: noAlerts{}, Notifier: r.mail(), Threshold: 10, Owed: r.hstore.AdminConsole.OwesStart})
}

// crash lets every app crash twenty times between two looks of a guard that just started.
func (r *mailRig) crash() {
	guard := r.guard()
	guard.Sweep(r.t.Context())
	r.pods.restarts += 20
	guard.Sweep(r.t.Context())
}

func (r *mailRig) wantMails(when string, notStarted, stopped int) {
	r.t.Helper()
	if a, b := r.mails.count("did not start"), r.mails.count("was stopped"); a != notStarted || b != stopped {
		r.t.Errorf("%s: %d mails of the release and %d of the guard, want %d and %d: %v", when, a, b, notStarted, stopped, r.mails.sent)
	}
}

func (r *mailRig) wantStatus(when, want string) {
	r.t.Helper()
	if got := r.app(suspendedApp).Status; got != want {
		r.t.Fatalf("%s: %s, want %s", when, got, want)
	}
}

// failsUntilTheLastTry releases the account with apps that cannot start; the next pass gives them up.
func (r *mailRig) failsUntilTheLastTry() {
	r.suspend()
	r.cluster.AppResumeErr = bootFails
	r.release()
	r.lastTry()
}

// The release gives two crashing apps up: one mail for each, the crash guard's stop afterwards none, and once the
// apps ran again the guard writes as ever. While the release still owes the start, the guard leaves them alone.
func TestOneMailWhenAnAppIsGivenUp(t *testing.T) {
	r := newMailRig(t)
	r.suspend()
	r.cluster.AppResumeErr = bootFails
	r.release()
	r.crash()
	r.wantStatus("while the release owes the start", apphost.StatusFailed)
	r.wantMails("while the release owes the start", 0, 0)
	r.lastTry()
	r.passOn(r.suspensions, 31)
	r.wantMails("given up", 2, 0)
	r.crash()
	r.wantStatus("the guard after it", apphost.StatusStopped)
	r.wantMails("the guard after it", 2, 0)
	r.cluster.AppResumeErr = nil
	r.release()
	r.passOn(r.suspensions, 9)
	r.wantStatus("staff's click after the guard's stop", apphost.StatusRunning)
	r.crash()
	r.wantStatus("a crash long after the release", apphost.StatusStopped)
	r.wantMails("a crash long after the release", 2, 2)
}

// Eight servers give the same app up at the same moment, each with a slow mail server.
func TestTwoServersTellTheOwnersOnce(t *testing.T) {
	r := newMailRig(t)
	r.mails.slow = 300 * time.Millisecond
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { r.notice.Tell(context.Background(), suspendedProject, suspendedApp, false) })
	}
	wg.Wait()
	r.wantMails("eight at once", 1, 0)
	r.notice.Tell(t.Context(), suspendedProject, suspendedApp, false)
	r.wantMails("again within the day", 1, 0)
}

// A server that dies while it tells the owners is made up for a minute later, not before: the mail may still go out.
func TestAServerThatDiesWhileTellingIsMadeUpFor(t *testing.T) {
	r := newMailRig(t)
	now := time.Now().UTC()
	if mine, err := r.apps.ClaimNotStarted(suspendedProject, suspendedApp, now, now, now); err != nil || !mine {
		t.Fatalf("claimed %v %v", mine, err)
	}
	r.notice.Tell(t.Context(), suspendedProject, suspendedApp, false)
	r.wantMails("at once", 0, 0)
	r.sql(`UPDATE apps SET doc = jsonb_set(doc, '{suspension,at}', to_jsonb(now() - interval '61 seconds')) WHERE id = $1`, suspendedApp)
	r.notice.Tell(t.Context(), suspendedProject, suspendedApp, false)
	r.wantMails("a minute later", 1, 0)
}

// The mail server is down when the app is given up. Nobody was told, so the guard's own mail goes out later.
func TestARefusedMailLeavesTheGuardsMail(t *testing.T) {
	r := newMailRig(t)
	r.failsUntilTheLastTry()
	r.mails.down = true
	r.passOn(r.suspensions, 31)
	if r.app(suspendedApp).Suspension != nil {
		t.Errorf("noted %+v", r.app(suspendedApp).Suspension)
	}
	r.mails.down = false
	r.crash()
	r.wantStatus("the guard after it", apphost.StatusStopped)
	r.wantMails("the guard after it", 0, 2)
}

// Nobody writes to an account that is being deleted, nor about a project that is. Another owner of the organisation is told.
func TestNoMailToADeletedAccount(t *testing.T) {
	for name, c := range map[string]struct {
		do    func(r *mailRig)
		mails int
	}{
		"control":             {func(*mailRig) {}, 2},
		"the account":         {func(r *mailRig) { r.sql(`UPDATE users SET active = false WHERE id = $1`, testAliceID) }, 0},
		"the project":         {func(r *mailRig) { r.projectStatus("PENDING_DELETION") }, 0},
		"suspended meanwhile": {func(r *mailRig) { r.suspend() }, 0},
		"the account, another owner stays": {func(r *mailRig) {
			r.sql(`INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope) SELECT org_id, $1, managed_policy, scope FROM iam_attachments WHERE user_id = $2 AND managed_policy = 'OwnerAccess'`, carolID, testAliceID)
			r.sql(`UPDATE users SET active = false WHERE id = $1`, testAliceID)
		}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMailRig(t)
			r.failsUntilTheLastTry()
			c.do(r)
			r.passOn(r.suspensions, 31)
			r.wantMails(name, c.mails, 0)
			alice := r.address(testAliceID)
			if name != "control" && r.mails.count(alice) != 0 {
				t.Errorf("written to %s: %v", alice, r.mails.sent)
			}
		})
	}
}

type tryStore struct{ *hookedStore }

func (tryStore) CountFailedStart(context.Context, string, string, string, bool) (bool, error) {
	return false, errors.New("the count cannot be written")
}

// The last try cannot be written down for a while: the owners are not written to at every pass.
func TestOneMailWhileTheLastTryCannotBeCounted(t *testing.T) {
	r := newMailRig(t)
	r.failsUntilTheLastTry()
	on := adminconsole.NewSuspensionService(tryStore{r.hstore}, r.deploys, r.store)
	on.SetNotStarted(r.notice.Tell)
	on.UseQueue(r.store, "broken")
	for range 6 {
		r.passOn(on, 31)
	}
	r.wantMails("six passes", 2, 0)
}

// An older server keeps the row of an app its release could not start, with nothing in the queue. The owner cured the
// app since: the guard watches it as any other.
func TestTheCrashGuardWatchesAnAppAnOlderReleaseLeftBehind(t *testing.T) {
	for name, left := range map[string]bool{"control, no row left": false, "a row left behind": true} {
		t.Run(name, func(t *testing.T) {
			r := newMailRig(t)
			if left {
				r.sql(`INSERT INTO abuse_suspension_apps (user_id, project_id, app_id, app_name, previous_replicas, container_id) SELECT $1, project_id, id, 'web', 1, container_id FROM apps WHERE id = $2`, testAliceID, suspendedApp)
			}
			r.crash()
			r.wantStatus("crashes", apphost.StatusStopped)
			r.wantMails("crashes", 0, 2)
		})
	}
}

// While one account's release owes starts, another customer's crashing app is stopped and only its owner is written to.
func TestTheGuardStopsAnotherCustomersAppDuringARelease(t *testing.T) {
	r := newMailRig(t)
	r.anotherCustomer()
	r.sql(`INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope) VALUES ('org-other', $1, 'OwnerAccess', '*') ON CONFLICT DO NOTHING`, carolID)
	r.failsUntilTheLastTry()
	r.crash()
	r.wantStatus("the released app", apphost.StatusFailed)
	other, err := r.apps.Get(bystanderProject, "other-runs")
	if err != nil || other.Status != apphost.StatusStopped || other.StoppedBy != apphost.StopByCrashGuard {
		t.Fatalf("the other customer's app: %+v, %v", other, err)
	}
	r.wantMails("during the release", 0, 1)
	r.passOn(r.suspensions, 31)
	r.wantMails("given up", 2, 1)
	carol, alice := r.address(carolID), r.address(testAliceID)
	want := []string{alice + `: Your app "api" did not start`, alice + `: Your app "web" did not start`, carol + `: Your app "other-runs" was stopped: it kept crashing`}
	slices.Sort(r.mails.sent)
	slices.Sort(want)
	if !slices.Equal(r.mails.sent, want) {
		t.Errorf("sent %q, want %q", r.mails.sent, want)
	}
}

func (r *mailRig) address(userID string) (address string) {
	r.t.Helper()
	r.must(r.store.DB().QueryRow(`SELECT email FROM users WHERE id = $1`, userID).Scan(&address))
	return address
}
