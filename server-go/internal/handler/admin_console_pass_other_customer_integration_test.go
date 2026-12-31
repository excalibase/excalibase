//go:build integration

package handler

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const bystanderProject = "other-proj"

// anotherCustomer gives carol an org of her own with a running app and one she paused herself.
func (f *releaseFixture) anotherCustomer() {
	f.t.Helper()
	f.must(f.store.CreateOrg(credgen.Unchecked(context.Background()), &domain.Org{ID: "org-other", Name: "Other", Slug: "other", Tier: domain.Free, OwnerID: carolID}))
	f.must(f.store.Create(&domain.DatabaseInstance{ProjectID: bystanderProject, OrgID: "org-other", OwnerID: carolID,
		DBType: domain.PostgreSQL, Tier: domain.Free, Status: "ACTIVE", Namespace: "ns-other"}))
	for id, status := range map[string]string{"other-runs": apphost.StatusRunning, "other-paused": apphost.StatusStopped} {
		f.must(f.apps.Create(&apphost.App{ID: id, ProjectID: bystanderProject, Name: id, Image: "ghcr.io/acme/web:v1",
			Env: []apphost.EnvVar{}, Port: 8080, Replicas: 1, Tier: domain.Free, Status: apphost.StatusStopped}, 5))
		f.sql(`UPDATE apps SET status = $2, doc = jsonb_set(doc, '{status}', to_jsonb($2::text)) WHERE id = $1`, id, status)
	}
}

func (f *releaseFixture) otherCustomersState() (state string) {
	f.t.Helper()
	f.must(f.store.DB().QueryRow(`SELECT string_agg(id || '=' || status || '/' || version || '/' || COALESCE(doc->>'stoppedBy', '-'), ' ' ORDER BY id)
		|| ' noted=' || (SELECT count(*) FROM due_work WHERE project_id = $2)
		|| ' listed=' || (SELECT count(*) FROM abuse_suspension_apps WHERE user_id = $2)
		FROM apps WHERE project_id = $1`, bystanderProject, carolID).Scan(&state))
	return state
}

// A suspension and a release, each finished by the pass after its server died, change nothing of another customer.
func TestAnotherCustomerIsNotTouchedWhileAnAccountIsFinished(t *testing.T) {
	f := revFixture(t)
	f.anotherCustomer()
	before := f.otherCustomersState()
	_, _ = f.server(3).Suspend(context.Background(), revActor, testAliceID, adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonOther})
	next := f.server(-1)
	f.passOn(next, 3)
	f.passOn(next, 9)
	f.wantAllClosed()
	if got := f.otherCustomersState(); got != before {
		t.Errorf("after the suspension: %s, before: %s", got, before)
	}
	_, _ = f.server(3).Unsuspend(context.Background(), revActor, testAliceID, "ok")
	f.passOn(next, 3)
	f.passOn(next, 9)
	f.wantAllOpen()
	if got := f.otherCustomersState(); got != before {
		t.Errorf("after the release: %s, before: %s", got, before)
	}
}
