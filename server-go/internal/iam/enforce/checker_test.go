package enforce

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

func checkerOf(w *world) *Gate {
	return New(Options{Flags: features.NewStatic(features.IAM), Directory: w, Grants: w, Timeout: 200 * time.Millisecond})
}

func TestChecker_FollowsTheAttachmentsOfThePersonOnTheProject(t *testing.T) {
	gate := checkerOf(&world{attachments: viewer()})
	policy := gate.ForProject(context.Background(), testUser, testContainer)
	if !policy(authz.ProjectGet) {
		t.Error("a viewer may get the project")
	}
	if policy(authz.ProjectDelete) {
		t.Error("a viewer may not delete it")
	}
	org := gate.ForOrg(context.Background(), testUser, testOrg, "org")
	if !org(authz.OrgGet) || org(authz.OrgDelete) {
		t.Errorf("a viewer's org rights: get %v, delete %v", org(authz.OrgGet), org(authz.OrgDelete))
	}
}

func TestChecker_AnythingItCannotReadIsNo(t *testing.T) {
	cases := map[string]*world{
		"not a member":      {notAMember: true},
		"unreadable grants": {failGrants: errors.New("down")},
		"a read that hangs": {blockOnRead: true},
	}
	for name, w := range cases {
		t.Run(name, func(t *testing.T) {
			gate := checkerOf(w)
			project := gate.ForProject(context.Background(), testUser, testContainer)
			org := gate.ForOrg(context.Background(), testUser, testOrg, "org")
			for _, action := range []authz.Action{authz.ProjectGet, authz.OrgGet, authz.ProjectDelete} {
				if project(action) || org(action) {
					t.Errorf("%s: %s was allowed", name, action)
				}
			}
		})
	}
	gate := checkerOf(&world{attachments: viewer()})
	if gate.ForProject(context.Background(), testUser, "not-a-project-id")(authz.ProjectGet) {
		t.Error("an id that is no project was allowed")
	}
	if gate.ForOrg(context.Background(), "", testOrg, "org")(authz.OrgGet) {
		t.Error("no person was allowed")
	}
	unwired := New(Options{Flags: features.NewStatic(features.IAM)})
	if unwired.ForProject(context.Background(), testUser, testContainer)(authz.ProjectGet) || unwired.ForOrg(context.Background(), testUser, testOrg, "org")(authz.OrgGet) {
		t.Error("a gate with no store allowed")
	}
}

func TestChecker_IsReadOnceAndStaysTheSameAnswer(t *testing.T) {
	w := &world{attachments: viewer()}
	policy := checkerOf(w).ForProject(context.Background(), testUser, testContainer)
	policy(authz.ProjectGet)
	reads := w.reads.Load()
	for range 50 {
		policy(authz.ProjectGet)
		policy(authz.ProjectDelete)
	}
	if w.reads.Load() != reads {
		t.Errorf("each question read the store: %d reads after the first answer, %d now", reads, w.reads.Load())
	}
}

// A request that passes the gate carries it, so the handlers below follow the policies; with the flag off
// it carries nothing and the policies have no say.
func TestGate_PutsItselfOnTheContextOnlyWhileTheFlagIsOn(t *testing.T) {
	var seen policyctx.Checker
	probe := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = policyctx.From(r.Context()) })
	on, off := checkerOf(&world{attachments: viewer()}), New(Options{Flags: features.NewStatic()})
	for name, mount := range map[string]func(http.Handler) http.Handler{"Middleware": on.Middleware} {
		seen = nil
		request, _ := http.NewRequest(http.MethodGet, "/healthz", nil)
		mount(probe).ServeHTTP(&discard{}, request)
		if seen != on {
			t.Errorf("%s: with the flag on the context carries %v", name, seen)
		}
	}
	for name, mount := range map[string]func(http.Handler) http.Handler{"Middleware": off.Middleware} {
		seen = nil
		request, _ := http.NewRequest(http.MethodGet, "/healthz", nil)
		mount(probe).ServeHTTP(&discard{}, request)
		if seen != nil {
			t.Errorf("%s: with the flag off the context carries %v", name, seen)
		}
	}
}

type discard struct{ header http.Header }

func (d *discard) Header() http.Header {
	if d.header == nil {
		d.header = http.Header{}
	}
	return d.header
}
func (d *discard) Write(b []byte) (int, error) { return len(b), nil }
func (d *discard) WriteHeader(int)             {}

func TestGate_ProjectAllowsHasNoSayWhileTheFlagIsOff(t *testing.T) {
	w := &world{attachments: viewer()}
	off := New(Options{Flags: features.NewStatic(), Directory: w, Grants: w})
	if allowed, err := off.ProjectAllows(context.Background(), testUser, testContainer, authz.ProjectDelete); !allowed || err != nil {
		t.Errorf("with the flag off the policies have a say: %v %v", allowed, err)
	}
	if w.reads.Load() != 0 {
		t.Errorf("the store was read %d times with the flag off", w.reads.Load())
	}
}

func TestGate_ProjectAllowsAnswersNoOnlyWhenThePoliciesSayNo(t *testing.T) {
	gate := checkerOf(&world{attachments: viewer()})
	for action, want := range map[authz.Action]bool{authz.ProjectGet: true, authz.ProjectDelete: false} {
		if allowed, err := gate.ProjectAllows(context.Background(), testUser, testContainer, action); allowed != want || err != nil {
			t.Errorf("%s: %v %v, want %v", action, allowed, err, want)
		}
	}
	for name, tc := range map[string]struct {
		w       *world
		project string
	}{"not a member": {&world{notAMember: true}, testContainer}, "a project that is not there": {&world{attachments: viewer()}, "not-a-project-id"}} {
		if allowed, err := checkerOf(tc.w).ProjectAllows(context.Background(), testUser, tc.project, authz.ProjectGet); allowed || err != nil {
			t.Errorf("%s: %v %v, want a plain no", name, allowed, err)
		}
	}
}

// A policy that could not be read is not a no: whoever acts for good on a no must stop and retry.
func TestGate_ProjectAllowsReportsWhatItCannotRead(t *testing.T) {
	cases := map[string]*world{
		"unreadable grants":          {failGrants: errors.New("down")},
		"the project cannot be read": {failReads: errors.New("down")},
		"a read that hangs":          {blockOnRead: true},
	}
	for name, w := range cases {
		t.Run(name, func(t *testing.T) {
			allowed, err := checkerOf(w).ProjectAllows(context.Background(), testUser, testContainer, authz.ProjectGet)
			if allowed || !errors.Is(err, policyctx.ErrUnreadable) {
				t.Fatalf("%v %v, want ErrUnreadable", allowed, err)
			}
		})
	}
	unwired := New(Options{Flags: features.NewStatic(features.IAM)})
	if _, err := unwired.ProjectAllows(context.Background(), testUser, testContainer, authz.ProjectGet); !errors.Is(err, policyctx.ErrUnreadable) {
		t.Errorf("a gate with no store: %v", err)
	}
}

func TestGate_AListReadsTheGrantsOncePerOrgWhateverItsLength(t *testing.T) {
	w := &world{attachments: viewer()}
	list, err := checkerOf(w).ForList(context.Background(), testUser, []string{testOrg})
	if err != nil {
		t.Fatal(err)
	}
	reads := w.reads.Load()
	if reads != 1 {
		t.Fatalf("the list read the store %d times for one org", reads)
	}
	for i := range 200 {
		list.Allows(testOrg, "prj-"+strconv.Itoa(i), "", authz.ProjectGet)
	}
	if w.reads.Load() != reads {
		t.Fatalf("deciding 200 projects read the store %d more times", w.reads.Load()-reads)
	}
	if !list.Allows(testOrg, testContainer, "", authz.ProjectGet) || list.Allows(testOrg, testContainer, "", authz.ProjectDelete) {
		t.Error("the list does not follow a viewer's policy")
	}
	if list.Allows("org-not-asked", testContainer, "", authz.ProjectGet) {
		t.Error("an org the list did not read was allowed")
	}
}

func TestGate_AListWhoseGrantsCannotBeReadIsAnError(t *testing.T) {
	for name, w := range map[string]*world{"down": {failGrants: errors.New("down")}} {
		if _, err := checkerOf(w).ForList(context.Background(), testUser, []string{testOrg}); !errors.Is(err, policyctx.ErrUnreadable) {
			t.Errorf("%s: %v, want ErrUnreadable", name, err)
		}
	}
	off := New(Options{Flags: features.NewStatic(), Directory: &world{}, Grants: &world{}})
	if list, err := off.ForList(context.Background(), testUser, []string{testOrg}); list != nil || err != nil {
		t.Errorf("flag off: %v %v", list, err)
	}
}

func TestGate_AListNamesTheDatabaseForAnActionAboutADatabase(t *testing.T) {
	list, err := checkerOf(&world{attachments: viewer()}).ForList(context.Background(), testUser, []string{testOrg})
	if err != nil {
		t.Fatal(err)
	}
	if !list.Allows(testOrg, testContainer, "app-db", authz.MonitoringGetAlerts) {
		t.Error("a viewer cannot read the alerts of a database in the list")
	}
	if list.Allows(testOrg, testContainer, "", authz.MonitoringGetAlerts) {
		t.Error("an action about a database was decided with no database named")
	}
}
