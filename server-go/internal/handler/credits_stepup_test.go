package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/totp"
)

// bulkStub is the bulk side of the credit store the handler tests stand on.
type bulkStub struct {
	*stubLedger
	audience   credits.BulkAudience
	campaigns  []credits.BulkCampaignTotals
	started    []credits.BulkCampaign
	grantedOrg []string
}

func (b *bulkStub) BulkAudience(_ context.Context, _ credits.BulkFilter, _, after string, limit int) (credits.BulkAudience, error) {
	out := credits.BulkAudience{Count: b.audience.Count}
	for _, row := range b.audience.Rows {
		if row.OrgID > after && len(out.Rows) < limit {
			out.Rows = append(out.Rows, row)
		}
	}
	return out, nil
}

func (b *bulkStub) BulkStartCampaign(_ context.Context, campaign credits.BulkCampaign, _ credits.AuditRecord, _ time.Time) (credits.BulkCampaign, bool, error) {
	b.started = append(b.started, campaign)
	return campaign, true, nil
}

func (b *bulkStub) BulkGrantOrg(_ context.Context, grant credits.BulkGrant, _ string, _ time.Time) (credits.BulkOutcome, error) {
	b.grantedOrg = append(b.grantedOrg, grant.OrgID)
	return credits.BulkApplied, nil
}

func (b *bulkStub) BulkCampaigns(context.Context) ([]credits.BulkCampaignTotals, error) {
	return b.campaigns, nil
}

// stepUpFixture is a real two-step handler with an enrolled admin, in front of the credit routes.
type stepUpFixture struct {
	mfa    *mfaFixture
	secret string
	store  *bulkStub
	router http.Handler
	admin  *domain.User
}

func newStepUpFixture(t *testing.T) *stepUpFixture {
	t.Helper()
	mfa := newMFAFixture(t)
	secret, _ := mfa.enrol(t)
	store := &bulkStub{stubLedger: &stubLedger{orgs: map[string]bool{"o1": true}}}
	store.audience = credits.BulkAudience{Count: 2, Rows: []credits.BulkRow{{OrgID: "o-a", OwnerID: "u-a", OwnerEmail: "a@x.test"}, {OrgID: "o-b", OwnerID: "u-b", OwnerEmail: "b@x.test"}}}
	handler := NewCreditsHandler(credits.NewService(store, unitRules, nil), unitMembers{"o1", "u1"}, "https://example.test/terms")
	handler.SetStepUp(mfa.h)
	// A fresh window: the enrolment used the clock's own step.
	mfa.clock = mfa.clock.Add(2 * time.Minute)
	return &stepUpFixture{mfa: mfa, secret: secret, store: store, router: unitRouter(handler), admin: adminOf(mfa.us.users[mfaUserID])}
}

// adminOf is the enrolled account with the platform admin role.
func adminOf(user *domain.User) *domain.User {
	admin := *user
	admin.Role = "platform_admin"
	return &admin
}

func (f *stepUpFixture) code(t *testing.T) string {
	t.Helper()
	code, err := totp.Code(f.secret, f.mfa.clock)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func (f *stepUpFixture) next() { f.mfa.clock = f.mfa.clock.Add(time.Minute) }

func (f *stepUpFixture) single(code string) *httptest.ResponseRecorder {
	body := `{"amountMicros":200000000,"reason":"King goodwill credit"`
	if code != "" {
		body += `,"stepUpCode":"` + code + `"`
	}
	headers := map[string]string{"Idempotency-Key": fmt.Sprintf("key-%d", f.mfa.clock.Unix())}
	return serve(f.router, http.MethodPost, "/admin/console/orgs/o1/credits", body+"}", f.admin, session(), headers)
}

func (f *stepUpFixture) bulk(code string) *httptest.ResponseRecorder {
	body := `{"filter":{"createdBefore":"2026-12-18T00:00:00Z"},"amountCents":10000,"reason":"December goodwill credit","campaign":"dec-2026-goodwill"`
	if code != "" {
		body += `,"stepUpCode":"` + code + `"`
	}
	return serve(f.router, http.MethodPost, "/admin/console/credits/bulk-grants", body+"}", f.admin, session(), nil)
}

func TestSingleGrantNeedsACurrentTwoStepCode(t *testing.T) {
	f := newStepUpFixture(t)
	if w := f.single(""); w.Code != http.StatusForbidden || len(f.store.adjusted) != 0 {
		t.Fatalf("no code: %d %s adjusted=%d", w.Code, w.Body, len(f.store.adjusted))
	}
	if w := f.single("000000"); w.Code != http.StatusForbidden || len(f.store.adjusted) != 0 {
		t.Fatalf("wrong code: %d %s adjusted=%d", w.Code, w.Body, len(f.store.adjusted))
	}
	code := f.code(t)
	if w := f.single(code); w.Code != http.StatusOK || len(f.store.adjusted) != 1 {
		t.Fatalf("valid code: %d %s adjusted=%d", w.Code, w.Body, len(f.store.adjusted))
	}
	f.next()
	f.mfa.clock = f.mfa.clock.Add(-time.Minute) // the same window again
	if w := f.single(code); w.Code != http.StatusForbidden || len(f.store.adjusted) != 1 {
		t.Fatalf("replayed code: %d %s adjusted=%d", w.Code, w.Body, len(f.store.adjusted))
	}
}

func TestBulkCreateNeedsACurrentTwoStepCode(t *testing.T) {
	f := newStepUpFixture(t)
	if w := f.bulk(""); w.Code != http.StatusForbidden || len(f.store.started) != 0 {
		t.Fatalf("no code: %d %s", w.Code, w.Body)
	}
	if w := f.bulk("000000"); w.Code != http.StatusForbidden || len(f.store.started) != 0 {
		t.Fatalf("wrong code: %d %s", w.Code, w.Body)
	}
	code := f.code(t)
	w := f.bulk(code)
	if w.Code != http.StatusOK || len(f.store.grantedOrg) != 2 || !strings.Contains(w.Body.String(), `"granted":2`) {
		t.Fatalf("valid code: %d %s granted=%v", w.Code, w.Body, f.store.grantedOrg)
	}
	f.store.grantedOrg, f.store.started = nil, nil
	if w := f.bulk(code); w.Code != http.StatusForbidden || len(f.store.started) != 0 || len(f.store.grantedOrg) != 0 {
		t.Fatalf("replayed code: %d %s", w.Code, w.Body)
	}
}

func TestARefusedRequestDoesNotSpendTheCode(t *testing.T) {
	f := newStepUpFixture(t)
	code := f.code(t)
	body := `{"filter":{"createdBefore":"2026-12-18T00:00:00Z"},"amountCents":0,"reason":"December goodwill credit","campaign":"dec-2026-goodwill","stepUpCode":"` + code + `"}`
	if w := serve(f.router, http.MethodPost, "/admin/console/credits/bulk-grants", body, f.admin, session(), nil); w.Code != http.StatusBadRequest {
		t.Fatalf("a zero amount: %d %s", w.Code, w.Body)
	}
	if w := f.bulk(code); w.Code != http.StatusOK {
		t.Fatalf("the code must still work after a refused request: %d %s", w.Code, w.Body)
	}
}

func TestAnAdminWithoutTwoStepOrWithARecoveryCodeIsRefused(t *testing.T) {
	f := newStepUpFixture(t)
	if _, err := f.mfa.store.RemoveStudioMFA(context.Background(), mfaUserID), error(nil); err != nil {
		t.Fatal(err)
	}
	if w := f.bulk(f.code(t)); w.Code != http.StatusForbidden || len(f.store.started) != 0 {
		t.Fatalf("not enrolled: %d %s", w.Code, w.Body)
	}
}

func TestWithNoVerifierWiredTheGrantsAreRefused(t *testing.T) {
	store := &bulkStub{stubLedger: &stubLedger{orgs: map[string]bool{"o1": true}}}
	h := unitRouter(NewCreditsHandler(credits.NewService(store, unitRules, nil), unitMembers{"o1", "u1"}, ""))
	admin := &domain.User{ID: "admin-1", Role: "platform_admin"}
	w := serve(h, http.MethodPost, "/admin/console/orgs/o1/credits", `{"amountMicros":5000000,"reason":"goodwill after the outage","stepUpCode":"123456"}`, admin, session(), map[string]string{"Idempotency-Key": "grant-case-one"})
	if w.Code != http.StatusForbidden || len(store.adjusted) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestPreviewAndListNeedNoCode(t *testing.T) {
	f := newStepUpFixture(t)
	f.store.campaigns = []credits.BulkCampaignTotals{{BulkCampaign: credits.BulkCampaign{Campaign: "c-1"}, Orgs: 3, Applied: 2, Pending: 1}}
	w := serve(f.router, http.MethodPost, "/admin/console/credits/bulk-grants/preview", `{"filter":{"createdBefore":"2026-12-18T00:00:00Z"}}`, f.admin, session(), nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"count":2`) || !strings.Contains(w.Body.String(), "a@x.test") {
		t.Fatalf("preview: %d %s", w.Code, w.Body)
	}
	w = serve(f.router, http.MethodGet, "/admin/console/credits/bulk-grants", "", f.admin, session(), nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"pending":1`) {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if w := serve(f.router, http.MethodPost, "/admin/console/credits/bulk-grants/preview", `{"filter":{}}`, f.admin, session(), nil); w.Code != http.StatusBadRequest {
		t.Fatalf("a preview with no cutoff: %d", w.Code)
	}
}

func TestBulkRoutesRefuseAnAccessToken(t *testing.T) {
	f := newStepUpFixture(t)
	token := &domain.AccessToken{Scopes: "read"}
	for _, call := range []struct{ method, path string }{
		{http.MethodPost, "/admin/console/credits/bulk-grants/preview"}, {http.MethodPost, "/admin/console/credits/bulk-grants"}, {http.MethodGet, "/admin/console/credits/bulk-grants"},
	} {
		if w := serve(f.router, call.method, call.path, `{}`, f.admin, token, nil); w.Code != http.StatusForbidden {
			t.Errorf("%s %s with an access token: %d", call.method, call.path, w.Code)
		}
	}
}
