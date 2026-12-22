package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func (f *clusterChangeFixture) postTier(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, clusterChangeProject+"/tier", strings.NewReader(body)))
	return recorder
}

func (f *clusterChangeFixture) plannedChange(t *testing.T) *k8s.PlanChange {
	t.Helper()
	cluster, err := f.mock.GetCRD(t.Context(), k8s.CNPGClusterGVR, "org1-test-db", "test-db-postgres")
	if err != nil {
		t.Fatal(err)
	}
	change, _ := k8s.ReadPlanChange(cluster)
	return change
}

func TestChangeTierAsksBeforeRestartingAOneCopyDatabase(t *testing.T) {
	f := newClusterChangeFixture(t)
	f.orgs.AddOrg("org1", domain.Standard)
	got := f.postTier(t, `{"tier":"STANDARD"}`)
	if got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "acceptRestart") {
		t.Fatalf("status %d body %s", got.Code, got.Body)
	}
	for _, internal := range []string{"org1-test-db", "test-db-postgres", "roomy", "node", "cluster"} {
		if strings.Contains(got.Body.String(), internal) {
			t.Errorf("answer names %q: %s", internal, got.Body)
		}
	}
	if got := f.postTier(t, `{"tier":"STANDARD","acceptRestart":true}`); got.Code != http.StatusOK {
		t.Fatalf("accepted: %d %s", got.Code, got.Body)
	}
}

func TestChangeTierPlansAndCancelsAChangeForLater(t *testing.T) {
	f := newClusterChangeFixture(t)
	f.orgs.AddOrg("org1", domain.Standard)
	at := time.Now().UTC().Add(3 * time.Hour).Format(time.RFC3339)
	got := f.postTier(t, `{"tier":"STANDARD","at":"`+at+`"}`)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"scheduledPlanChange"`) || f.plannedChange(t) == nil {
		t.Fatalf("plan: %d %s", got.Code, got.Body)
	}
	got = f.postTier(t, `{"tier":"STANDARD","cancelScheduled":true}`)
	if got.Code != http.StatusOK || f.plannedChange(t) != nil {
		t.Fatalf("cancel: %d %s", got.Code, got.Body)
	}
}

func TestChangeTierRefusesBadTimesAndMixedChoices(t *testing.T) {
	f := newClusterChangeFixture(t)
	f.orgs.AddOrg("org1", domain.Standard)
	at := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	for _, body := range []string{
		`{"tier":"STANDARD","at":"tomorrow"}`,
		`{"tier":"STANDARD","at":"2020-01-01T00:00:00Z"}`,
		`{"tier":"STANDARD","at":"` + at + `","acceptRestart":true}`,
		`{"tier":"STANDARD","at":"` + at + `","cancelScheduled":true}`,
	} {
		if got := f.postTier(t, body); got.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d %s", body, got.Code, got.Body)
		}
	}
	if f.plannedChange(t) != nil {
		t.Error("a refused request planned a change")
	}
}
