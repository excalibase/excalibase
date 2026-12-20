package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// fkOrgStore refuses to delete an org while a project container of it exists, the way the
// foreign key of the real store does.
type fkOrgStore struct {
	*adminOrgStore
	containers *fakestore.Projects
	mu         sync.Mutex
}

// FindOrgByID does not find an org that was deleted, as the real store.
func (s *fkOrgStore) FindOrgByID(ctx context.Context, id string) (*domain.Org, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.adminOrgStore.deleted {
		return nil, nil
	}
	return s.adminOrgStore.FindOrgByID(ctx, id)
}

func (s *fkOrgStore) DeleteOrg(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil { // a database call on a cancelled context fails
		return err
	}
	held, err := s.containers.ProjectsOfOrg(ctx, id)
	if err != nil {
		return err
	}
	if len(held) > 0 {
		return storage.ErrOrgHasProjects
	}
	return s.adminOrgStore.DeleteOrg(ctx, id)
}

// deleteHooks make Delete of the in-memory store fail for chosen projects and tell what went through.
type deleteHooks struct {
	mu       sync.Mutex
	failFor  map[string]error
	onDelete func(id string)
	deletes  map[string]int
}

// Delete counts the attempt, fails it when asked, and otherwise removes the row.
func (s *inMemoryInstanceStore) Delete(id string) error {
	if s.hooks != nil {
		s.hooks.mu.Lock()
		defer s.hooks.mu.Unlock()
		s.hooks.deletes[id]++
		if err := s.hooks.failFor[id]; err != nil {
			return err
		}
		if s.hooks.onDelete != nil {
			s.hooks.onDelete(id)
		}
	}
	delete(s.insts, id)
	return nil
}

type containerRig struct {
	h          *AdminHandler
	router     http.Handler
	orgs       *fkOrgStore
	containers *fakestore.Projects
	store      *inMemoryInstanceStore
	sus        *fakeOwnerSuspender
	detached   []func()
}

func newContainerRig(t *testing.T, insts ...*domain.DatabaseInstance) *containerRig {
	t.Helper()
	byID := map[string]*domain.DatabaseInstance{}
	for _, inst := range insts {
		byID[inst.ProjectID] = inst
	}
	containers := fakestore.NewProjects()
	// Deleting a database row takes it out of its container, as in Postgres.
	store := &inMemoryInstanceStore{insts: byID, hooks: &deleteHooks{failFor: map[string]error{}, deletes: map[string]int{}, onDelete: containers.ForgetDatabase}}
	for _, inst := range insts {
		seedContainer(t, containers, inst)
	}
	provSvc := newDockerProvSvc(t, store)
	provSvc.SetContainerStore(containers)
	orgs := &fkOrgStore{adminOrgStore: &adminOrgStore{org: &domain.Org{ID: "org-9", Slug: "acme", OwnerID: "owner-1"}}, containers: containers}
	sus := &fakeOwnerSuspender{orgs: orgs.adminOrgStore}
	h := NewAdminHandler(provSvc, store, orgs, &captureAudit{}, nil, "", nil)
	h.SetOwnerSuspender(sus)
	rig := &containerRig{h: h, orgs: orgs, containers: containers, store: store, sus: sus}
	h.SetDetachedRunner(func(f func()) { rig.detached = append(rig.detached, f) })
	r := chi.NewRouter()
	r.Delete("/api/admin/orgs/{orgId}", h.RevokeOrg)
	rig.router = r
	return rig
}

func (rig *containerRig) revoke(async bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest("DELETE", "/api/admin/orgs/org-9?cascade=true", strings.NewReader(revokeReasonBody))
	if async {
		req.Header.Set("Prefer", "respond-async")
	}
	w := httptest.NewRecorder()
	rig.router.ServeHTTP(w, req)
	return w
}

func (rig *containerRig) runDetached() {
	pending := rig.detached
	rig.detached = nil
	for _, f := range pending {
		f()
	}
}

func (rig *containerRig) containerCount(t *testing.T) int {
	t.Helper()
	left, err := rig.containers.ProjectsOfOrg(context.Background(), "org-9")
	if err != nil {
		t.Fatal(err)
	}
	return len(left)
}

func pgDatabase(id string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: id, OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-" + id, Status: "ACTIVE"}
}

// Bug 62: the databases of a project made with POST /api/projects go, its container row stayed
// and the foreign key then kept the org for good.
func TestRevokeOrg_RemovesTheProjectContainersOfTheOrg(t *testing.T) {
	appOnly := pgDatabase("proj-apps")
	appOnly.NoDatabase = true
	rig := newContainerRig(t, pgDatabase("proj-pg"), appOnly)

	w := rig.revoke(false)

	if w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s, want the whole cascade done", w.Code, w.Body)
	}
	if n := rig.containerCount(t); n != 0 {
		t.Fatalf("%d project rows left behind", n)
	}
	if !rig.orgs.deleted {
		t.Fatal("the org row is still there")
	}
}

// An org the old cascade already left stuck (databases gone, container row kept, owner suspended)
// is finished by deleting it again.
func TestRevokeOrg_AgainFinishesAnOrgWithOnlyAContainerLeft(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-pg"))
	_ = rig.store.Delete("proj-pg") // what the old cascade left: no database row, the container stays

	w := rig.revoke(false)

	if w.Code != http.StatusOK || rig.containerCount(t) != 0 || !rig.orgs.deleted {
		t.Fatalf("revoke again: %d %s; containers left %d; org deleted %v", w.Code, w.Body, rig.containerCount(t), rig.orgs.deleted)
	}
	if len(rig.sus.closures) != 1 {
		t.Fatalf("closure mails %v, want one", rig.sus.closures)
	}
}

// Order: the projects (databases and their containers) are gone before the mail, the org row goes last.
func TestRevokeOrg_ClosureMailComesAfterTheContainersAndBeforeTheOrgRow(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-pg"))
	var leftAtMail []int
	rig.sus.onClosure = func() { leftAtMail = append(leftAtMail, rig.containerCount(t)) }

	rig.revoke(false)

	if len(leftAtMail) != 1 || leftAtMail[0] != 0 {
		t.Fatalf("containers left when the mail was sent: %v, want [0]", leftAtMail)
	}
	if len(rig.sus.deletedAtClosure) != 1 || rig.sus.deletedAtClosure[0] {
		t.Fatalf("org already deleted at the mail: %v", rig.sus.deletedAtClosure)
	}
}

// A project whose teardown cannot finish keeps its container, the org and the mail; the one that
// went is not kept for it, and a second delete finishes the job with one mail.
func TestRevokeOrg_HalfFailedCascadeKeepsOnlyWhatFailedAndTheNextRunFinishes(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-good"), pgDatabase("proj-bad"))
	rig.store.hooks.failFor["proj-bad"] = errors.New("record store down")

	w := rig.revoke(false)

	if w.Code != http.StatusMultiStatus {
		t.Fatalf("half failed: %d %s, want 207", w.Code, w.Body)
	}
	if rig.orgs.deleted || len(rig.sus.closures) != 0 {
		t.Fatalf("org deleted %v, mails %v: both wait for the projects", rig.orgs.deleted, rig.sus.closures)
	}
	if n := rig.containerCount(t); n != 1 {
		t.Fatalf("%d containers left, want only the one of the failed project", n)
	}
	if strings.Count(w.Body.String(), "proj-bad") != 1 || strings.Contains(w.Body.String(), "prj-") {
		t.Fatalf("response %s must name the failed project once, not its container as a second failure", w.Body)
	}

	delete(rig.store.hooks.failFor, "proj-bad")
	w = rig.revoke(false)
	if w.Code != http.StatusOK || !rig.orgs.deleted || rig.containerCount(t) != 0 {
		t.Fatalf("second run: %d %s; org deleted %v; containers %d", w.Code, w.Body, rig.orgs.deleted, rig.containerCount(t))
	}
	if len(rig.sus.closures) != 1 {
		t.Fatalf("closure mails %v, want exactly one over both runs", rig.sus.closures)
	}
}

// With Prefer: respond-async the call answers once the owner is suspended and the work runs
// detached from the request.
func TestRevokeOrg_AsyncAnswersAtOnceAndFinishesDetached(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-pg"))

	w := rig.revoke(true)

	if w.Code != http.StatusAccepted {
		t.Fatalf("async revoke: %d %s, want 202", w.Code, w.Body)
	}
	if rig.sus.calls != 1 || rig.orgs.deleted || rig.containerCount(t) != 1 {
		t.Fatalf("at the answer: suspended %d, org deleted %v, containers %d; the teardown must still be to come", rig.sus.calls, rig.orgs.deleted, rig.containerCount(t))
	}
	rig.runDetached()
	if !rig.orgs.deleted || rig.containerCount(t) != 0 || len(rig.sus.closures) != 1 {
		t.Fatalf("after the detached run: org deleted %v, containers %d, mails %v", rig.orgs.deleted, rig.containerCount(t), rig.sus.closures)
	}
}

// A restart before the detached run starts loses it: the owner stays suspended and nothing else
// changed, so deleting again does the whole job.
func TestRevokeOrg_ARestartBeforeTheDetachedRunLeavesAnOrgTheNextDeleteFinishes(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-pg"))
	if w := rig.revoke(true); w.Code != http.StatusAccepted {
		t.Fatalf("async revoke: %d %s", w.Code, w.Body)
	}
	rig.detached = nil // the process ended, and its memory of the run with it
	rig.h.orgCascades.Delete("org-9")

	w := rig.revoke(false)

	if w.Code != http.StatusOK || !rig.orgs.deleted || rig.containerCount(t) != 0 || len(rig.sus.closures) != 1 {
		t.Fatalf("after the restart: %d %s; org deleted %v; containers %d; mails %v", w.Code, w.Body, rig.orgs.deleted, rig.containerCount(t), rig.sus.closures)
	}
}

// A second delete of an org whose cascade is running does not start another: one run, one mail.
func TestRevokeOrg_ASecondDeleteWhileOneRunsDoesNotRunTheCascadeTwice(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-pg"))
	if w := rig.revoke(true); w.Code != http.StatusAccepted {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	second := rig.revoke(true)
	if second.Code != http.StatusAccepted {
		t.Fatalf("second while the first is pending: %d %s, want 202", second.Code, second.Body)
	}
	rig.runDetached()
	if rig.store.hooks.deletes["proj-pg"] != 1 || len(rig.sus.closures) != 1 {
		t.Fatalf("teardowns %d, mails %v: want one of each", rig.store.hooks.deletes["proj-pg"], rig.sus.closures)
	}
	if third := rig.revoke(false); third.Code != http.StatusOK && third.Code != http.StatusNotFound {
		t.Fatalf("a delete after the run ended: %d %s", third.Code, third.Body)
	}
}

// Two deletes truly at the same time (run under -race): nothing is torn down or mailed twice.
func TestRevokeOrg_TwoDeletesAtTheSameTimeTearDownAndMailOnce(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-a"), pgDatabase("proj-b"))
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func() { defer wg.Done(); codes[i] = rig.revoke(false).Code }()
	}
	wg.Wait()
	if !rig.orgs.deleted || rig.containerCount(t) != 0 {
		t.Fatalf("codes %v: org deleted %v, containers %d", codes, rig.orgs.deleted, rig.containerCount(t))
	}
	if len(rig.sus.closures) != 1 {
		t.Fatalf("closure mails %v, want one", rig.sus.closures)
	}
}

// Missing org: the same 404 as always.
func TestRevokeOrg_AMissingOrgIsA404(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-pg"))
	req := httptest.NewRequest("DELETE", "/api/admin/orgs/org-nope?cascade=true", strings.NewReader(revokeReasonBody))
	w := httptest.NewRecorder()
	rig.router.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing org: %d %s", w.Code, w.Body)
	}
}

// The caller hanging up once the owner is suspended (the edge gives up after 50 s) stops nothing:
// the cascade runs on a context the request cannot cancel.
func TestRevokeOrg_TheCallerHangingUpDoesNotStopTheCascade(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-a"), pgDatabase("proj-b"))
	ctx, hangUp := context.WithCancel(context.Background())
	rig.sus.onSuspend = hangUp
	req := httptest.NewRequest("DELETE", "/api/admin/orgs/org-9?cascade=true", strings.NewReader(revokeReasonBody)).WithContext(ctx)

	rig.router.ServeHTTP(httptest.NewRecorder(), req)

	if !rig.orgs.deleted || rig.containerCount(t) != 0 || len(rig.store.insts) != 0 {
		t.Fatalf("after the hang-up: org deleted %v, containers %d, databases %d", rig.orgs.deleted, rig.containerCount(t), len(rig.store.insts))
	}
}

// Service backups a container holds are kept for the retention period, never dropped with the row.
func TestRevokeOrg_KeepsTheServiceBackupsOfARemovedContainer(t *testing.T) {
	rig := newContainerRig(t, pgDatabase("proj-pg"))
	held, err := rig.containers.ProjectsOfOrg(context.Background(), "org-9")
	if err != nil || len(held) != 1 {
		t.Fatalf("seed: %v %v", held, err)
	}
	rig.containers.HoldBackups(held[0].ID)

	if w := rig.revoke(false); w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if choice, ok := rig.containers.RetainedChoice(held[0].ID); !ok || choice != storage.KeepBackups {
		t.Fatalf("retained choice %v (held: %v), want the backups kept", choice, ok)
	}
}

// unlistedContainers fails the listing of an org's containers.
type unlistedContainers struct{ storage.ProjectWriteStore }

func (unlistedContainers) ProjectsOfOrg(context.Context, string) ([]domain.Project, error) {
	return nil, errors.New("connection lost")
}

// The databases are gone by the time the containers are listed, so the answer must not say nothing was deleted.
func TestAdmin_RevokeOrg_ContainerListFailureDoesNotClaimNothingWasDeleted(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "proj-a", OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-a"}
	rig := newContainerRig(t, inst)
	rig.h.provSvc.SetContainerStore(unlistedContainers{rig.containers})

	w := rig.revoke(false)

	if w.Code != http.StatusInternalServerError || len(rig.store.insts) != 0 {
		t.Fatalf("revoke: %d %s, databases left %d; want 500 with the database gone", w.Code, w.Body, len(rig.store.insts))
	}
	if body := w.Body.String(); strings.Contains(body, "nothing was deleted") || !strings.Contains(body, "delete again") {
		t.Fatalf("answer %s must say to delete again and not that nothing was deleted", body)
	}
	if rig.orgs.adminOrgStore.deleted || len(rig.sus.closures) != 0 {
		t.Fatal("the org row and the closure mail must wait")
	}
}
