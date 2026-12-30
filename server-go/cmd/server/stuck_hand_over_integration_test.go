//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
	"github.com/excalibase/provisioning-poc/internal/handler"
)

// Staff hand a stuck deletion's organization to a colleague in it (EXC-1324). Everything goes through the
// console's HTTP routes, over the real store, project lifecycle and sweeps.

const (
	colleague = "u-colleague"
	viewer    = "u-viewer"
	outsider  = "u-outsider"
	staff     = "u-staff"
	staffTwo  = "u-staff-two"
)

type handOverMail struct {
	mu   sync.Mutex
	sent []email.Message
	fail error
}

func (m *handOverMail) Send(_ context.Context, msg email.Message) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return "", m.fail
	}
	m.sent = append(m.sent, msg)
	return "id", nil
}

// handedOverTo waits for the mails sent off the request.
func (m *handOverMail) handedOverTo() map[string]bool {
	to := map[string]bool{}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && len(to) < 2; time.Sleep(10 * time.Millisecond) {
		m.mu.Lock()
		for _, msg := range m.sent {
			if strings.Contains(msg.Subject, "was transferred") {
				to[msg.To[0]] = true
			}
		}
		m.mu.Unlock()
	}
	return to
}

type handOverWorld struct {
	*cancelWorld
	deps *handlerDeps
	mail *handOverMail
}

func (w *handOverWorld) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.pg.DB().Exec(query, args...); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
}

func (w *handOverWorld) count(query string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.pg.DB().QueryRow(query, args...).Scan(&n); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (w *handOverWorld) person(id, platformRole string) {
	w.t.Helper()
	if err := w.pg.CreateUser(context.Background(), &domain.User{ID: id, Username: id, Email: id + "@example.test",
		PasswordHash: "x", Role: platformRole, Active: true}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *handOverWorld) member(userID, role string) {
	w.t.Helper()
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, $3)`, leaverOrg, userID, role)
}

// newHandOverWorld is the leaver asking to delete the account while alone, with the project scheduled by the
// deletion and nobody else there yet.
func newHandOverWorld(t *testing.T) *handOverWorld {
	t.Helper()
	cw := newCancelWorld(t)
	w := &handOverWorld{cancelWorld: cw, mail: &handOverMail{}}
	parts := newAccountDelete(accountDeleteArgs{cfg: config.AppConfig{StudioURL: "https://studio.example.test", EmailProductName: "Excalibase"}, sqlStore: cw.pg, store: cw.pg, provSvc: cw.prov, mail: w.mail, admin: &handler.AuthHandler{}})
	// The sweeps run through the service as the server wires it.
	cw.accounts = parts.service
	w.deps = &handlerDeps{accountDelete: parts, adminAttentionHandler: handler.NewAdminAttentionHandler(adminconsole.NewAttention(nil))}
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, leaverOrg, leaver)
	for _, id := range []string{colleague, viewer, outsider} {
		w.person(id, "user")
	}
	w.person(staff, "platform_admin")
	w.person(staffTwo, "platform_admin")
	w.exec(`UPDATE database_instances SET project_name = 'billing' WHERE project_id = $1`, leaverDB)
	w.askToLeave()
	w.accounts.RunDue(context.Background())
	w.finish()
	return w
}

// stuck is the colleague getting access, and the cancel link's end passing.
func (w *handOverWorld) stuck() {
	w.t.Helper()
	w.member(colleague, "admin")
	w.member(viewer, "viewer")
	w.pastDue()
}

func (w *handOverWorld) pastDue() {
	w.t.Helper()
	w.exec(`UPDATE account_deletions SET requested_at = requested_at - interval '10 days', due_at = now() - interval '3 days',
		restore_due = restore_due WHERE user_id = $1`, leaver)
}

func (w *handOverWorld) call(actor, role, scopes, method, path, body string) *httptest.ResponseRecorder {
	w.t.Helper()
	user, err := w.pg.FindUserByID(context.Background(), actor)
	if err != nil || user == nil {
		w.t.Fatalf("read %s: %v", actor, err)
	}
	user.Role = role
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), user)
			next.ServeHTTP(rw, req.WithContext(auth.SetToken(ctx, &domain.AccessToken{Scopes: scopes})))
		})
	})
	r.Route("/api/admin/attention", func(r chi.Router) { mountAttention(r, w.deps) })
	res := httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(method, path, strings.NewReader(body)))
	return res
}

func handOverPath(userID, orgID string) string {
	return "/api/admin/attention/stuck-account-deletions/" + userID + "/orgs/" + orgID + "/hand-over"
}

func (w *handOverWorld) handOver(actor, to string) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.call(actor, "platform_admin", auth.ScopeSession, http.MethodPost, handOverPath(leaver, leaverOrg), `{"toUserId":"`+to+`"}`)
}

func (w *handOverWorld) owner() string {
	w.t.Helper()
	var owner string
	if err := w.pg.DB().QueryRow(`SELECT owner_id FROM orgs WHERE id = $1`, leaverOrg).Scan(&owner); err != nil {
		w.t.Fatal(err)
	}
	return owner
}

func (w *handOverWorld) unchanged() {
	w.t.Helper()
	if owner := w.owner(); owner != leaver {
		w.t.Fatalf("the organization moved to %s", owner)
	}
	if w.count(`SELECT count(*) FROM audit_log WHERE action = 'org.ownership_transferred'`) != 0 {
		w.t.Fatal("a refused hand over was written as done")
	}
}

// kept is the project still there with no deletion on it: running, or paused as after a cancel (EXC-1311).
func (w *handOverWorld) kept() {
	w.t.Helper()
	inst := w.row()
	if (inst.Status != string(domain.StatusActive) && inst.Status != string(domain.StatusPaused)) || inst.DeletionScheduledAt != nil || inst.DeletionDueAt != nil {
		w.t.Fatalf("status %s, scheduled %v, due %v, says %q", inst.Status, inst.DeletionScheduledAt, inst.DeletionDueAt, inst.FailureReason)
	}
}

// handedOverAndDeleted is the whole promise: the colleague owns it, the project stays, the leaver goes.
func (w *handOverWorld) handedOverAndDeleted() {
	w.t.Helper()
	if owner := w.owner(); owner != colleague {
		w.t.Fatalf("owner %s", owner)
	}
	w.finish()
	w.later()
	w.kept()
	if w.count(`SELECT count(*) FROM users WHERE id = $1`, leaver) != 0 {
		w.t.Fatal("the leaving person is still there")
	}
}

func TestStaffHandOver_KeepsTheColleaguesWorkAndDeletesTheLeaver(t *testing.T) {
	w := newHandOverWorld(t)
	if w.row().Status != string(domain.StatusPendingDeletion) && w.row().Status != string(domain.StatusPausing) {
		t.Fatalf("setup: the deletion scheduled nothing: %s", w.row().Status)
	}
	w.stuck()
	w.exec(`UPDATE orgs SET tier = 'STANDARD' WHERE id = $1`, leaverOrg)

	list := w.call(staff, "platform_admin", auth.ScopeSession, http.MethodGet, handOverPath(leaver, leaverOrg), "")
	var choice struct {
		OrgName, Plan string
		People        []struct{ UserID, Email, Role string }
	}
	if err := json.Unmarshal(list.Body.Bytes(), &choice); err != nil || list.Code != http.StatusOK {
		t.Fatalf("who can take it: %d %s", list.Code, list.Body.String())
	}
	if choice.Plan != "STANDARD" || len(choice.People) != 1 || choice.People[0].UserID != colleague || choice.People[0].Role != "admin" {
		t.Fatalf("choice %+v", choice)
	}

	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("hand over: %d %s", res.Code, res.Body.String())
	}
	if w.count(`SELECT count(*) FROM org_members WHERE org_id = $1 AND user_id = $2 AND role = 'owner'`, leaverOrg, colleague) != 1 {
		t.Fatal("the colleague is not an Owner")
	}
	if w.count(`SELECT count(*) FROM audit_log WHERE action = 'org.ownership_transferred' AND user_id = $1 AND resource_id = $2 AND details::jsonb->>'to' = $3 AND details::jsonb->>'from' = $4`, staff, leaverOrg, colleague, leaver) != 1 {
		t.Fatal("not in the audit log with who did it")
	}
	to := w.mail.handedOverTo()
	if !to[leaver+"@example.test"] || !to[colleague+"@example.test"] {
		t.Fatalf("mailed %v", to)
	}
	if w.count(`SELECT count(*) FROM orgs WHERE id = $1 AND tier = 'STANDARD'`, leaverOrg) != 1 {
		t.Fatal("the plan changed")
	}
	w.handedOverAndDeleted()
}

// Access given before the deletion scheduled anything: nothing to bring back.
func TestStaffHandOver_AccessGivenBeforeTheSchedule(t *testing.T) {
	w := newHandOverWorld(t)
	w.cancel()
	w.finish()
	w.later()
	w.member(colleague, "owner")
	w.exec(`INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at, cancel_hash) VALUES ($1, 'pending', 'self', now() - interval '10 days', now() - interval '3 days', 'h')
		ON CONFLICT (user_id) DO UPDATE SET status = 'pending', requested_at = EXCLUDED.requested_at, due_at = EXCLUDED.due_at, cancel_hash = 'h', queued_projects = '{}'`, leaver)
	w.exec(`UPDATE users SET active = false WHERE id = $1`, leaver)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("hand over: %d %s", res.Code, res.Body.String())
	}
	w.handedOverAndDeleted()
}

func TestStaffHandOver_Refusals(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.person("u-suspended", "user")
	w.member("u-suspended", "admin")
	w.exec(`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ('u-suspended', 's@example.test', 'abuse')`)
	w.person("u-developer", "user")
	w.member("u-developer", "developer")
	w.person("u-off", "user")
	w.member("u-off", "owner")
	w.exec(`UPDATE users SET active = false WHERE id = 'u-off'`)

	for name, to := range map[string]string{"a viewer": viewer, "not a member": outsider, "a suspended admin": "u-suspended",
		"a developer":          "u-developer",
		"a switched-off owner": "u-off", "the leaving person": leaver, "nobody": "u-none"} {
		if res := w.handOver(staff, to); res.Code != http.StatusConflict {
			t.Errorf("%s: %d %s", name, res.Code, res.Body.String())
		}
		w.unchanged()
	}
	for name, path := range map[string]string{"no such organization": handOverPath(leaver, "org-none"),
		"an account that asked nothing": handOverPath(outsider, leaverOrg)} {
		res := w.call(staff, "platform_admin", auth.ScopeSession, http.MethodPost, path, `{"toUserId":"u-colleague"}`)
		if res.Code != http.StatusNotFound && res.Code != http.StatusConflict {
			t.Errorf("%s: %d %s", name, res.Code, res.Body.String())
		}
		w.unchanged()
	}
}

// Odd and huge bodies, and everyone who is not a platform admin with a signed-in session.
func TestStaffHandOver_BadRequestsAndRights(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	for name, body := range map[string]string{"empty": "", "no name": `{}`, "not JSON": `x`, "huge": `{"toUserId":"` + strings.Repeat("a", 1<<20) + `"}`} {
		res := w.call(staff, "platform_admin", auth.ScopeSession, http.MethodPost, handOverPath(leaver, leaverOrg), body)
		if res.Code != http.StatusBadRequest && res.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s body: %d", name, res.Code)
		}
	}
	for _, role := range []string{"platform_operator", "platform_viewer", "user"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if res := w.call(colleague, role, auth.ScopeSession, method, handOverPath(leaver, leaverOrg), `{"toUserId":"u-colleague"}`); res.Code != http.StatusForbidden {
				t.Errorf("%s as %s: %d", method, role, res.Code)
			}
		}
	}
	if res := w.call(staff, "platform_admin", auth.ScopeRead, http.MethodPost, handOverPath(leaver, leaverOrg), `{"toUserId":"u-colleague"}`); res.Code != http.StatusForbidden {
		t.Errorf("an access token: %d", res.Code)
	}
	w.unchanged()
}

// Not yet stuck: the person can still cancel, or a suspension or a recent sign-in change holds the organization.
func TestStaffHandOver_NotWhileThePersonCanStillKeepIt(t *testing.T) {
	for name, hold := range map[string]string{
		"the cancel link works":   `UPDATE account_deletions SET due_at = now() + interval '1 day' WHERE user_id = $1`,
		"due less than a day ago": `UPDATE account_deletions SET due_at = now() - interval '1 hour' WHERE user_id = $1`,
		"a new link is owed":      `UPDATE account_deletions SET link_owed = true WHERE user_id = $1`,
		"the leaver is suspended": `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, 'l@example.test', 'abuse')`,
		"the sign-in changed":     `UPDATE users SET security_changed_at = now() WHERE id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newHandOverWorld(t)
			w.stuck()
			w.exec(hold, leaver)
			status := w.row().Status
			if res := w.handOver(staff, colleague); res.Code != http.StatusConflict {
				t.Fatalf("%d %s", res.Code, res.Body.String())
			}
			w.unchanged()
			if w.row().Status != status {
				t.Fatalf("a refused hand over changed the project: %s to %s", status, w.row().Status)
			}
		})
	}
}

// Two staff members at the same moment, and one again afterwards: one hand over.
func TestStaffHandOver_TwiceAndAtOnce(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i, actor := range []string{staff, staffTwo} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = w.handOver(actor, colleague).Code
		}()
	}
	wg.Wait()
	if codes[0]+codes[1] != http.StatusOK+http.StatusConflict && codes[0]+codes[1] != http.StatusOK+http.StatusNotFound {
		t.Fatalf("answers %v", codes)
	}
	if res := w.handOver(staff, colleague); res.Code == http.StatusOK {
		t.Fatal("handed over a second time")
	}
	if n := w.count(`SELECT count(*) FROM audit_log WHERE action = 'org.ownership_transferred'`); n != 1 {
		t.Fatalf("%d audit entries", n)
	}
	w.handedOverAndDeleted()
}

// While the sweep holds the deletion, staff are told to try again and nothing changes.
func TestStaffHandOver_WhileTheDeletionRuns(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	claim, err := w.store.ClaimScheduling(context.Background(), leaver)
	if err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	if res := w.handOver(staff, colleague); res.Code != http.StatusConflict {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.unchanged()
	if _, err := w.store.ReleaseScheduling(context.Background(), claim, accountdelete.Queued{}); err != nil {
		t.Fatal(err)
	}
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("afterwards: %d %s", res.Code, res.Body.String())
	}
}

// It dies between bringing the projects back and moving the owner: nothing is lost, and a retry finishes it.
func TestStaffHandOver_DiesHalfwayThenIsRetried(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.exec(`CREATE FUNCTION refuse_move() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'disk full'; END $$`)
	w.exec(`CREATE TRIGGER refuse_move BEFORE UPDATE OF owner_id ON orgs FOR EACH ROW EXECUTE FUNCTION refuse_move()`)
	res := w.handOver(staff, colleague)
	if res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), "disk full") {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.unchanged()
	w.later()
	w.kept()
	w.exec(`DROP TRIGGER refuse_move ON orgs`)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", res.Code, res.Body.String())
	}
	w.handedOverAndDeleted()
}

func TestStaffHandOver_TheMailFails(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.mail.fail = context.DeadlineExceeded
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.handedOverAndDeleted()
}

func TestStaffHandOver_TheDatabaseIsAway(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	user, err := w.pg.FindUserByID(context.Background(), staff)
	if err != nil || user == nil {
		t.Fatal(err)
	}
	if err := w.pg.DB().Close(); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), user)
			next.ServeHTTP(rw, req.WithContext(auth.SetToken(ctx, &domain.AccessToken{Scopes: auth.ScopeSession})))
		})
	})
	r.Route("/api/admin/attention", func(r chi.Router) { mountAttention(r, w.deps) })
	res := httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodPost, handOverPath(leaver, leaverOrg), strings.NewReader(`{"toUserId":"u-colleague"}`)))
	if res.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
}

// A copy the deletion had cut to day 20 gets the organization's own retention back.
func TestStaffHandOver_KeptBackupsKeepTheirOwnDate(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.exec(`INSERT INTO retained_backups (project_id, org_id, deployment_mode, deleted_at, purge_after)
		SELECT 'prj-gone', $1, 'k8s', now() - interval '1 day', requested_at + interval '20 days' FROM account_deletions WHERE user_id = $2`, leaverOrg, leaver)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	if w.count(`SELECT count(*) FROM retained_backups WHERE project_id = 'prj-gone' AND purge_after > deleted_at + interval '12 days'`) != 1 {
		t.Fatal("the copy still ends with the deletion that no longer reaches it")
	}
}

// Nine days after the request the leaving address is hashed (email_retention.go): only the new owner can be mailed.
func TestStaffHandOver_AHashedAddressIsNotMailed(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	hashed := emailhash.Prefix + "0123abcd"
	w.exec(`UPDATE users SET email = $2 WHERE id = $1`, leaver, hashed)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	to := w.mail.handedOverTo()
	if !to[colleague+"@example.test"] || to[hashed] {
		t.Fatalf("mailed %v", to)
	}
}

// Two organizations somebody else uses: one hand over leaves the other where it was, its projects held, and the
// account waits until both have moved. An organization of the account alone is deleted with it.
func TestStaffHandOver_OneOrganizationAtATime(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	ctx := context.Background()
	for _, org := range []string{"org-second", "org-alone"} {
		if err := w.pg.CreateOrg(ctx, &domain.Org{ID: org, Name: org, Slug: org, Tier: "FREE", OwnerID: leaver}); err != nil {
			t.Fatal(err)
		}
		w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, org, leaver)
	}
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ('org-second', $1, 'owner')`, colleague)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.later()
	if w.count(`SELECT count(*) FROM users WHERE id = $1`, leaver) != 1 || w.count(`SELECT count(*) FROM orgs WHERE id = 'org-second' AND owner_id = $1`, leaver) != 1 {
		t.Fatal("the account went while it still owns a shared organization")
	}
	if res := w.call(staff, "platform_admin", auth.ScopeSession, http.MethodPost, handOverPath(leaver, "org-second"), `{"toUserId":"u-colleague"}`); res.Code != http.StatusOK {
		t.Fatalf("the second: %d %s", res.Code, res.Body.String())
	}
	w.handedOverAndDeleted()
	if w.count(`SELECT count(*) FROM orgs WHERE id = 'org-alone'`) != 0 {
		t.Fatal("the organization of the account alone stayed")
	}
}

// Delete now, stopped because somebody got access before anything was torn down.
func TestStaffHandOver_ADeleteNow(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.exec(`UPDATE account_deletions SET delete_now = true, cancel_hash = NULL, scheduled_projects = ARRAY[$2], queued_projects = ARRAY[$2] WHERE user_id = $1`, leaver, leaverDB)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.handedOverAndDeleted()
}

// A project that cannot be brought back holds the organization where it is: moved, its deletion would run.
func TestStaffHandOver_AProjectThatCannotComeBack(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	before := w.row().Status
	w.exec(`UPDATE orgs SET tier = 'NO-SUCH-PLAN' WHERE id = $1`, leaverOrg)
	if res := w.handOver(staff, colleague); res.Code != http.StatusConflict {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.unchanged()
	w.later()
	if w.row().Status != before {
		t.Fatalf("the held project moved on: %s to %s", before, w.row().Status)
	}
	w.exec(`UPDATE orgs SET tier = 'FREE' WHERE id = $1`, leaverOrg)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", res.Code, res.Body.String())
	}
	w.handedOverAndDeleted()
}

// The role is judged again with the organization locked: here it is lowered while the projects come back.
func TestStaffHandOver_TheTakerIsLoweredMeanwhile(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.exec(`CREATE FUNCTION lower_taker() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN UPDATE org_members SET role = 'viewer' WHERE user_id = 'u-colleague'; RETURN NEW; END $$`)
	w.exec(`CREATE TRIGGER lower_taker AFTER UPDATE ON database_instances FOR EACH ROW EXECUTE FUNCTION lower_taker()`)
	if res := w.handOver(staff, colleague); res.Code != http.StatusConflict {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.unchanged()
	if w.count(`SELECT count(*) FROM org_members WHERE user_id = $1 AND role = 'viewer'`, colleague) != 1 {
		t.Fatal("setup: nobody lowered the taker while the hand over ran")
	}
}

// The deletion freed the plan's only slot and somebody filled it: staff are told why, and what frees it.
func TestStaffHandOver_APlanWithNoFreeSlot(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	if err := w.pg.Create(&domain.DatabaseInstance{ProjectID: "p-new", ProjectName: "reports", OrgID: leaverOrg, Status: string(domain.StatusActive),
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Namespace: "ns-new"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		res := w.handOver(staff, colleague)
		if res.Code != http.StatusConflict {
			t.Fatalf("%d %s", res.Code, res.Body.String())
		}
		for _, want := range []string{"plan allows 1 project", "reports", "delete one", "larger plan"} {
			if !strings.Contains(res.Body.String(), want) {
				t.Fatalf("the answer does not say %q: %s", want, res.Body.String())
			}
		}
		for _, wrong := range []string{"try again in a few minutes", "cancel the deletion", leaverDB, leaverOrg} {
			if strings.Contains(res.Body.String(), wrong) {
				t.Fatalf("the answer says %q: %s", wrong, res.Body.String())
			}
		}
		w.unchanged()
	}
	w.exec(`UPDATE orgs SET tier = 'STANDARD' WHERE id = $1`, leaverOrg)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("with a larger plan: %d %s", res.Code, res.Body.String())
	}
	w.handedOverAndDeleted()
}

// The projects came back, the move failed, and the colleague left: the deletion takes the organization again.
func TestStaffHandOver_HalfwayThenTheColleagueLeaves(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.exec(`CREATE FUNCTION refuse_move() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'disk full'; END $$`)
	w.exec(`CREATE TRIGGER refuse_move BEFORE UPDATE OF owner_id ON orgs FOR EACH ROW EXECUTE FUNCTION refuse_move()`)
	if res := w.handOver(staff, colleague); res.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.exec(`DELETE FROM org_members WHERE user_id IN ($1, $2)`, colleague, viewer)
	w.later()
	if inst := w.row(); inst.DeletionDueAt == nil {
		t.Fatalf("the project of an organization that is the account's alone again is not being deleted: %s %q", inst.Status, inst.FailureReason)
	}
}

// Once handed over, the colleague's project is protected from deletion, as after a cancel.
func TestStaffHandOver_TheProjectIsProtectedOnceMoved(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	if w.count(`SELECT count(*) FROM database_instances WHERE project_id = $1 AND deletion_protection`, leaverDB) != 1 {
		t.Fatal("the handed over project is not protected")
	}
}

// Staff who are in the organization cannot give it to themselves; another member of staff can.
func TestStaffHandOver_NotToOneself(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.member(staff, "admin")
	before := w.row().Status
	res := w.handOver(staff, staff)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "another member of staff") {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.unchanged()
	if w.row().Status != before {
		t.Fatalf("a refused hand over changed the project: %s to %s", before, w.row().Status)
	}
	if res := w.handOver(staffTwo, staff); res.Code != http.StatusOK {
		t.Fatalf("by another member of staff: %d %s", res.Code, res.Body.String())
	}
}
