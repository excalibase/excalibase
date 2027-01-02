//go:build integration

package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

type cutAt struct {
	name    string
	prepare func(w *service.DeleteWorld) suspender
}

// orgCuts are the places where the server of a delete of three projects stops; each is the count of the questions
// about the project's lease, which a run asks before every step and write.
func orgCuts(each int) []cutAt {
	question := func(k int) func(w *service.DeleteWorld) suspender {
		return func(w *service.DeleteWorld) suspender { w.CutAt = k; return suspender{} }
	}
	var cuts []cutAt
	for k := range each {
		cuts = append(cuts, cutAt{fmt.Sprintf("project 1, question %d", k), question(k)})
	}
	return append(cuts,
		cutAt{"project 1 gone, before project 2", question(each)},
		cutAt{"project 2, before its second step", question(each + 2)},
		cutAt{"project 2 gone, before project 3", question(2 * each)},
		cutAt{"project 3, before its row goes", question(3*each - 1)},
		cutAt{"all projects gone, before their containers", func(w *service.DeleteWorld) suspender { w.CutRelease = 3; return suspender{} }},
		cutAt{"before the mail to the owner", func(w *service.DeleteWorld) suspender { return suspender{before: w.Cut} }},
		cutAt{"after the mail, before the organisation goes", func(w *service.DeleteWorld) suspender { return suspender{after: w.Cut} }})
}

func TestAnOrgDeleteCutAnywhereIsFinished(t *testing.T) {
	probe, ids := service.NewDeleteWorld(t, 3)
	ended := make(chan struct{}, 1)
	ask(staff(probe.First, probe.FirstPG, suspender{}, ended), "DELETE", orgPath, orgWhy, true)
	<-ended
	each := probe.Asked() / 3
	if !gone(probe, ids) || each < 2 {
		t.Fatalf("the delete without a cut: %s, %d questions a project", probe.State(ids), each)
	}
	for _, cut := range orgCuts(each) {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			w, ids := service.NewDeleteWorld(t, 3)
			hooks := cut.prepare(w)
			secondPass(w)
			ended := make(chan struct{}, 1)
			ask(staff(w.First, w.FirstPG, hooks, ended), "DELETE", orgPath, orgWhy, true)
			<-ended
			if !w.Dead() {
				t.Fatal("was not cut")
			}
			w.Pass()
			if !gone(w, ids) {
				t.Errorf("not finished: %s, organisation rows %d", w.State(ids), orgRows(w, service.DeleteOrgID))
			}
		})
	}
}

func another(t *testing.T, w *service.DeleteWorld) (*service.ProvisioningService, *pgstore.Store) {
	t.Helper()
	pg, err := pgstore.New(w.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Close() })
	return w.ServerOn(pg), pg
}

func TestTwoPassesAndTwoClicksDeleteOnce(t *testing.T) {
	w, ids := cutBetween(t)
	third, other := another(t, w)
	done := make(chan string, 4)
	for _, run := range []func() string{
		func() string { w.OrgDeletes(context.Background()); return "pass" },
		func() string {
			admin(third, other, suspender{}).FinishOrgDeletes(context.Background())
			return "pass"
		},
		func() string {
			return ask(staff(w.Second, w.SecondPG, suspender{}, nil), "DELETE", orgPath, orgWhy, false)
		},
		func() string { return ask(staff(third, other, suspender{}, nil), "DELETE", orgPath, orgWhy, false) },
	} {
		go func() { done <- run() }()
	}
	for range 4 {
		t.Log(<-done)
	}
	w.OrgDeletes(context.Background())
	if !gone(w, ids) {
		t.Fatal(w.State(ids))
	}
	audits := func() int { return w.Count(`SELECT count(*) FROM audit_log WHERE action = 'admin.revoke_org'`) }
	for end := time.Now().Add(5 * time.Second); audits() == 0 && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // a second entry would be written beside
	if got := audits(); got != 1 {
		t.Errorf("audited %d times", got)
	}
}

func secondOrg(t *testing.T, w *service.DeleteWorld, id string) {
	t.Helper()
	org := &domain.Org{ID: id, Name: id, Slug: id, Tier: "ENTERPRISE", OwnerID: service.DeleteOwnerID}
	if err := w.SecondPG.CreateOrg(context.Background(), org); err != nil {
		t.Fatal(err)
	}
}

func TestAHangingOrgDeleteKeepsNoOtherWaiting(t *testing.T) {
	w, ids := cutBetween(t)
	secondOrg(t, w, "org-b")
	hangs, end := make(chan struct{}), make(chan struct{})
	w.Apps.First = nil
	w.Second.SetOperationClaimer(service.OnClaim(w.SecondPG, 1, func() { close(hangs); <-end }))
	over := make(chan struct{})
	go func() { w.OrgDeletes(context.Background()); close(over) }()
	select {
	case <-hangs:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass did not begin the delete")
	}
	third, other := another(t, w)
	click := ask(staff(third, other, suspender{}, nil), "DELETE", orgPath, orgWhy, false)
	if !strings.Contains(click, "already running") {
		t.Error("a click on the one that hangs:", click)
	}
	ask(staff(third, other, suspender{}, nil), "DELETE", "/orgs/org-b?cascade=true", orgWhy, false)
	if orgRows(w, "org-b") != 0 {
		t.Error("the other organisation waits")
	}
	close(end)
	<-over
	if !gone(w, ids) {
		t.Error(w.State(ids))
	}
}

// More deletes at once than a server has lease connections.
func TestTwelveOrgDeletesAtOnceAllEnd(t *testing.T) {
	w, _ := service.NewDeleteWorld(t, 1)
	h := routes(admin(w.Second, w.SecondPG, suspender{}))
	done := make(chan string, 12)
	for i := range 12 {
		org := fmt.Sprintf("org-%d", i)
		secondOrg(t, w, org)
		if _, err := w.Second.Provision(context.Background(), domain.ProvisioningRequest{ProjectName: "x" + org, OrgID: org,
			OwnerID: service.DeleteOwnerID, DBType: domain.PostgreSQL, PostgresVersion: "17"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 {
		go func() { done <- ask(h, "DELETE", fmt.Sprintf("/orgs/org-%d?cascade=true", i), orgWhy, false) }()
	}
	for range 12 {
		if got := <-done; !strings.HasPrefix(got, "200") {
			t.Error(got)
		}
	}
	if left := w.Count(`SELECT count(*) FROM orgs`); left != 1 {
		t.Error("organisations left:", left)
	}
}

// A mail that failed may have gone out: the pass rests before it sends it again.
func TestAFailedClosureMailRestsThePass(t *testing.T) {
	w, _ := cutBetween(t)
	mails := 0
	pass := admin(w.Second, w.SecondPG, suspender{before: func() { mails++ }, mailFails: errors.New("mail server away")})
	pass.FinishOrgDeletes(context.Background())
	pass.FinishOrgDeletes(context.Background())
	if mails != 1 || orgRows(w, service.DeleteOrgID) != 1 {
		t.Errorf("%d mails, organisation rows %d", mails, orgRows(w, service.DeleteOrgID))
	}
}
