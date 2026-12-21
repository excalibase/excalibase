package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/objectcreds"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1061: every way a project's backup login can still expire. Each test names the path.

// A project in the seven-day deletion grace still runs its database and archives its WAL, so its
// login keeps being renewed: skipping it filled a disk once the login ran out.
func TestRenewalKeepsRenewingAProjectInItsDeletionGrace(t *testing.T) {
	lab := newRenewalLab(t)
	lab.project(t, "grace", string(domain.StatusPendingDeletion), lab.now.Add(time.Hour))
	lab.project(t, "resuming", string(domain.StatusResuming), lab.now.Add(time.Hour))
	lab.project(t, "pausing", string(domain.StatusPausing), lab.now.Add(time.Hour))

	report := lab.renewer.RenewDue(context.Background())
	if len(report.Failed) != 0 || report.Renewed != 3 {
		t.Fatalf("report %+v, want the three renewed", report)
	}
}

// A read replica streams from its source and archives nothing: it holds no login, so a pass over it
// neither renews nor fails (a failure would be a standing false alert).
func TestRenewalLeavesAReadReplicaAlone(t *testing.T) {
	lab := newRenewalLab(t)
	if err := lab.store.Create(&domain.DatabaseInstance{
		ProjectID: "replica", OrgID: "org", Namespace: "org-replica", Status: "ACTIVE", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, Kind: domain.KindReadReplica, SourceProjectID: "src",
	}); err != nil {
		t.Fatal(err)
	}
	report := lab.renewer.RenewDue(context.Background())
	if len(report.Failed) != 0 || report.Renewed != 0 {
		t.Fatalf("report %+v, want the replica untouched", report)
	}
}

// A login whose time has already run out (the renewer was down longer than its life, or the store
// was) is replaced on the first pass that runs, whatever the reason it lapsed.
func TestRenewalReplacesALoginThatAlreadyLapsedAndMintsWithoutTheNetwork(t *testing.T) {
	lab := newRenewalLab(t)
	lab.project(t, "lapsed", "ACTIVE", lab.now.Add(-30*time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // minting must not depend on reaching the object store: an R2 outage cannot stop a renewal
	if report := lab.renewer.RenewDue(context.Background()); report.Renewed != 1 || len(report.Failed) != 0 {
		t.Fatalf("report %+v", report)
	}
	if _, err := (objectcreds.R2Signer{}).Mint(ctx, objectcreds.Parent{
		AccessKeyID: "k", SecretAccessKey: "s", Endpoint: "https://acct.r2.cloudflarestorage.com", Bucket: "b",
	}, objectcreds.Scope{Prefix: "p/", Access: objectcreds.ReadWrite, TTL: time.Hour}); err != nil {
		t.Fatalf("the R2 signer needs no network: %v", err)
	}
}

// EXC-1061 (owner): a new login arrives while the old one still has days left, so a renewer that is
// down for a day or two, or a rotation done by hand, never meets an expired login. With the
// defaults the old login has five days left when its replacement is minted, and a renewer outage of
// that long is ridden out.
func TestDefaultLoginsOverlapByDaysAndTheAlertFiresLongBeforeExpiry(t *testing.T) {
	cfg := config.Load()
	if cfg.BackupCredentialsTTL != objectcreds.MaxTTL {
		t.Errorf("login lifetime %s, want the longest the stores grant (%s)", cfg.BackupCredentialsTTL, objectcreds.MaxTTL)
	}
	within := cfg.BackupRenewWithin()
	if within < 2*24*time.Hour {
		t.Errorf("the old login has %s left when the new one arrives, want at least two days", within)
	}
	if tolerated := within - cfg.BackupCredentialsRenewInterval; tolerated < 24*time.Hour {
		t.Errorf("a renewer outage of %s already leaves a login expired", tolerated)
	}
	if cfg.WALArchiveAlertAfter+cfg.BackupCredentialsRenewInterval > within/2 {
		t.Errorf("the failing-renewal alert (%s) fires too late for a login renewed at %s left", cfg.WALArchiveAlertAfter, within)
	}
	if err := objectcreds.ValidateRenewWindow(cfg.BackupCredentialsTTL, within, cfg.BackupCredentialsRenewInterval); err != nil {
		t.Errorf("the defaults refuse themselves: %v", err)
	}
}

func TestRenewWindowMustLeaveTimeToRenewBeforeExpiry(t *testing.T) {
	day := 24 * time.Hour
	for name, c := range map[string]struct{ ttl, within, every time.Duration }{
		"window beyond the lifetime": {7 * day, 8 * day, time.Hour},
		"no window":                  {7 * day, 0, time.Hour},
		"pass slower than window":    {7 * day, time.Hour, time.Hour},
	} {
		if err := objectcreds.ValidateRenewWindow(c.ttl, c.within, c.every); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := objectcreds.ValidateRenewWindow(7*day, 5*day, 10*time.Minute); err != nil {
		t.Errorf("the owner's setting refused: %v", err)
	}
}

// The renewer follows the issuer's own window, not half the lifetime.
func TestRenewalFollowsTheConfiguredWindow(t *testing.T) {
	lab := newRenewalLab(t)
	lab.renewer.cfg.Issuer.cfg.TTL = 7 * 24 * time.Hour
	lab.renewer.cfg.Issuer.cfg.RenewWithin = 5 * 24 * time.Hour
	lab.project(t, "fresh", "ACTIVE", lab.now.Add(6*24*time.Hour))
	lab.project(t, "due", "ACTIVE", lab.now.Add(4*24*time.Hour))
	if report := lab.renewer.RenewDue(context.Background()); report.Renewed != 1 || lab.token("due") == "old-due" || lab.token("fresh") != "old-fresh" {
		t.Fatalf("report %+v, want only the login with under five days left renewed", report)
	}
}

// panicKube is a Kubernetes client whose secret read panics for one namespace.
type panicKube struct {
	k8s.KubeClient
	namespace string
}

func (p panicKube) GetSecret(ctx context.Context, namespace, name string) (map[string][]byte, error) {
	if namespace == p.namespace {
		panic("nil dereference reading a project the renewer had never seen")
	}
	return p.KubeClient.GetSecret(ctx, namespace, name)
}

// A panic while renewing one project must not end the process: it would crash-loop the platform,
// and every login would run out while it restarted.
func TestRenewalOnePanickingProjectDoesNotStopTheOthersOrTheProcess(t *testing.T) {
	lab := newRenewalLab(t)
	lab.project(t, "aaa-boom", "ACTIVE", lab.now.Add(time.Hour))
	lab.project(t, "bbb-fine", "ACTIVE", lab.now.Add(time.Hour))
	lab.renewer.cfg.Kube = panicKube{KubeClient: lab.mock, namespace: "org-aaa-boom"}

	report := lab.renewer.RenewDue(context.Background())
	if got := lab.token("bbb-fine"); got == "old-bbb-fine" {
		t.Fatalf("the project after the panicking one was not renewed (report %+v)", report)
	}
	if len(report.Failed) != 1 || !strings.Contains(report.Failed[0].Error(), "aaa-boom") {
		t.Fatalf("failures %v, want the panicking project reported", report.Failed)
	}
}

// blockedLeader never answers until its context ends.
type blockedLeader struct{}

func (blockedLeader) IsLeader(ctx context.Context) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

// A leadership check or a project list that hangs (the platform database pool was exhausted in
// November) must end with the pass, not hold the renewer for good.
func TestRenewalAHungLeadershipCheckEndsWithThePass(t *testing.T) {
	lab := newRenewalLab(t)
	lab.renewer.passTimeout = 50 * time.Millisecond
	done := make(chan struct{})
	go func() {
		lab.renewer.renewIfLeader(context.Background(), blockedLeader{})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the pass is still waiting on a leadership check that never answers")
	}
}

type hungStore struct {
	storage.InstanceStore
	release chan struct{}
}

func (h hungStore) FindAll() ([]*domain.DatabaseInstance, error) {
	<-h.release
	return nil, nil
}

func TestRenewalAHungProjectListEndsWithThePassAndIsReported(t *testing.T) {
	lab := newRenewalLab(t)
	release := make(chan struct{})
	defer close(release)
	lab.renewer.cfg.Instances = hungStore{InstanceStore: lab.store, release: release}
	lab.renewer.passTimeout = 50 * time.Millisecond
	done := make(chan RenewalReport, 1)
	go func() { done <- lab.renewer.RenewDue(context.Background()) }()
	select {
	case report := <-done:
		if len(report.Failed) != 1 {
			t.Fatalf("report %+v, want the hung list reported as a failure", report)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the pass is still waiting on a project list that never answers")
	}
}
