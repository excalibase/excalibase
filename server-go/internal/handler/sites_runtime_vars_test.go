package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitestest"
)

func TestSites_RuntimeVariablesRoundTripAndStayOutOfTheDeployListing(t *testing.T) {
	h := newServerSitesHarness(t, true)
	created := h.do(t, http.MethodPost, "/", []byte(`{"name":"ssr","kind":"server"}`))
	var site sites.Site
	decodeSiteBody(t, created, &site)
	put := h.do(t, http.MethodPut, "/"+site.ID+"/env", []byte(`{"vars":{"EXCALIBASE_PUBLISHABLE_KEY":"pk_1","MODE":"a"}}`))
	if put.Code != http.StatusOK {
		t.Fatalf("put = %d %s", put.Code, put.Body)
	}
	got := h.do(t, http.MethodGet, "/"+site.ID+"/env", nil)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"MODE":"a"`) {
		t.Fatalf("get = %d %s", got.Code, got.Body)
	}
	if deployed := h.do(t, http.MethodPost, "/"+site.ID+"/deploy", sitestest.ServerDist(t, "export default 1")); deployed.Code != http.StatusCreated ||
		strings.Contains(deployed.Body.String(), "pk_1") {
		t.Fatalf("deploy = %d %s", deployed.Code, deployed.Body)
	}
	if listed := h.do(t, http.MethodGet, "/"+site.ID+"/deploys", nil); strings.Contains(listed.Body.String(), "pk_1") {
		t.Fatalf("the deploy listing carries the variables: %s", listed.Body)
	}
	if bad := h.do(t, http.MethodPut, "/"+site.ID+"/env", []byte(`{"vars":{"EXCALIBASE_URL":"x"}}`)); bad.Code != http.StatusBadRequest {
		t.Fatalf("reserved name = %d %s", bad.Code, bad.Body)
	}
	if bad := h.do(t, http.MethodPut, "/"+site.ID+"/env", []byte(`{}`)); bad.Code != http.StatusBadRequest {
		t.Fatalf("no vars = %d %s", bad.Code, bad.Body)
	}
}

func TestSites_RuntimeVariablesAnswerAsUnmountedWhileOff(t *testing.T) {
	h := newServerSitesHarness(t, false)
	response := h.do(t, http.MethodGet, "/some-site/env", nil)
	if response.Code != http.StatusNotFound || response.Body.String() != "404 page not found\n" {
		t.Fatalf("get = %d %q", response.Code, response.Body)
	}
}

func TestSites_RuntimeVariableBodyCapFollowsTheLimits(t *testing.T) {
	h := newServerSitesHarness(t, true)
	var site sites.Site
	decodeSiteBody(t, h.do(t, http.MethodPost, "/", []byte(`{"name":"ssr","kind":"server"}`)), &site)
	big := `{"vars":{"CERT":"` + strings.Repeat("x", 5*1024) + `"}}`
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env", []byte(big)); put.Code != http.StatusOK {
		t.Fatalf("a 5 KB value = %d %s, want the documented limit reachable", put.Code, put.Body)
	}
	over := `{"vars":{"CERT":"` + strings.Repeat("x", sites.MaxRuntimeVarsBodyBytes) + `"}}`
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env", []byte(over)); put.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a body past the cap = %d %s, want 413", put.Code, put.Body)
	}
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env", []byte(`{"vars":{"A":"`+strings.Repeat("x", 5*1024+1)+`"}}`)); put.Code != http.StatusBadRequest ||
		!strings.Contains(put.Body.String(), "larger than") {
		t.Fatalf("a value past 5 KB = %d %s, want the validator's reason", put.Code, put.Body)
	}
}

// The cap counts the bytes on the wire: a value of control characters is six bytes each once escaped.
func TestSites_RuntimeVariablesAtTheLimitsPassTheCapWhenHeavilyEscaped(t *testing.T) {
	h := newServerSitesHarness(t, true)
	var site sites.Site
	decodeSiteBody(t, h.do(t, http.MethodPost, "/", []byte(`{"name":"ssr","kind":"server"}`)), &site)
	vars := map[string]string{}
	for i := 0; i < 64; i++ {
		vars[strings.Repeat("N", 100)+strings.Repeat(string(rune('A'+i/26)), 1)+string(rune('a'+i%26))] = strings.Repeat("\x01", 5*1024)
	}
	body, err := json.Marshal(map[string]any{"vars": vars})
	if err != nil {
		t.Fatal(err)
	}
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env", body); put.Code != http.StatusOK {
		t.Fatalf("64 variables of 5 KB, escaped to %d bytes = %d %.200s", len(body), put.Code, put.Body)
	}
}

type envAudit struct{ entries []*domain.AuditEntry }

func (a *envAudit) LogAudit(_ context.Context, entry *domain.AuditEntry) error {
	a.entries = append(a.entries, entry)
	return nil
}

func newEnvHarness(t *testing.T) (*sitesHarness, *envAudit, sites.Site) {
	t.Helper()
	publisher, origins, store := sitestest.NewPublisher(), sitestest.NewOrigins(), sitestest.NewMemoryStore()
	service, err := sites.NewService(store, publisher, origins, sites.Options{BaseDomain: "excalibase.app", SpoolDir: t.TempDir(), Flags: features.NewStatic(features.SitesServer), Code: store,
		OutboundWorker: "excalibase-sites-outbound", Outbound: &sitestest.Outbound{Worker: "excalibase-sites-outbound"}})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	handler := NewSiteHandler(service)
	audit := &envAudit{}
	handler.SetAuditLog(audit)
	h := &sitesHarness{router: sitesRouter(handler), publisher: publisher, origins: origins}
	var site sites.Site
	decodeSiteBody(t, h.do(t, http.MethodPost, "/", []byte(`{"name":"ssr","kind":"server"}`)), &site)
	return h, audit, site
}

func readEnv(t *testing.T, h *sitesHarness, siteID string) map[string]string {
	t.Helper()
	var body siteEnvBody
	decodeSiteBody(t, h.do(t, http.MethodGet, "/"+siteID+"/env", nil), &body)
	return body.Vars
}

// One variable at a time: two editors on different names both keep their change.
func TestSites_PerVariableRoutesKeepTheOthers(t *testing.T) {
	h, _, site := newEnvHarness(t)
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env", []byte(`{"vars":{"KEEP":"1"}}`)); put.Code != http.StatusOK {
		t.Fatalf("seed = %d %s", put.Code, put.Body)
	}
	for _, name := range []string{"A", "B"} {
		if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/"+name, []byte(`{"value":"v-`+name+`"}`)); put.Code != http.StatusOK {
			t.Fatalf("put %s = %d %s", name, put.Code, put.Body)
		}
	}
	want := map[string]string{"KEEP": "1", "A": "v-A", "B": "v-B"}
	if got := readEnv(t, h, site.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("vars = %v, want %v", got, want)
	}
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/A", []byte(`{"value":"again"}`)); put.Code != http.StatusOK {
		t.Fatalf("replace = %d %s", put.Code, put.Body)
	}
	if del := h.do(t, http.MethodDelete, "/"+site.ID+"/env/B", nil); del.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", del.Code, del.Body)
	}
	if del := h.do(t, http.MethodDelete, "/"+site.ID+"/env/NOPE", nil); del.Code != http.StatusNoContent {
		t.Fatalf("delete of an absent name = %d, want 204", del.Code)
	}
	if got := readEnv(t, h, site.ID); !reflect.DeepEqual(got, map[string]string{"KEEP": "1", "A": "again"}) {
		t.Fatalf("vars = %v", got)
	}
}

func TestSites_PerVariableRoutesRefuseWhatTheWholeSetRefuses(t *testing.T) {
	h, _, site := newEnvHarness(t)
	for _, name := range []string{"EXCALIBASE_URL", "ASSETS", "1BAD", "NEXT_CACHE_X"} {
		if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/"+name, []byte(`{"value":"x"}`)); put.Code != http.StatusBadRequest {
			t.Errorf("put %s = %d, want 400", name, put.Code)
		}
		if del := h.do(t, http.MethodDelete, "/"+site.ID+"/env/"+name, nil); del.Code != http.StatusBadRequest {
			t.Errorf("delete %s = %d, want 400", name, del.Code)
		}
	}
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/BIG", []byte(`{"value":"`+strings.Repeat("x", 5*1024+1)+`"}`)); put.Code != http.StatusBadRequest {
		t.Errorf("a value past 5 KB = %d, want 400", put.Code)
	}
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/BIG", []byte(`{"value":"`+strings.Repeat("x", 40*1024)+`"}`)); put.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body past the cap = %d, want 413", put.Code)
	}
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/X", []byte(`{}`)); put.Code != http.StatusBadRequest {
		t.Errorf("no value = %d, want 400", put.Code)
	}
	if put := h.do(t, http.MethodPut, "/missing-site/env/X", []byte(`{"value":"x"}`)); put.Code != http.StatusNotFound {
		t.Errorf("unknown site = %d, want 404", put.Code)
	}
}

func TestSites_PerVariableRoutesRefuseAStaticSiteAndTheSixtyFifthName(t *testing.T) {
	h, _, site := newEnvHarness(t)
	static := h.createSite(t, "plain")
	if put := h.do(t, http.MethodPut, "/"+static.ID+"/env/A", []byte(`{"value":"x"}`)); put.Code != http.StatusBadRequest {
		t.Errorf("static site = %d, want 400", put.Code)
	}
	for i := 0; i < 64; i++ {
		if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/V"+strconv.Itoa(i), []byte(`{"value":"x"}`)); put.Code != http.StatusOK {
			t.Fatalf("variable %d = %d %s", i, put.Code, put.Body)
		}
	}
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/ONE_TOO_MANY", []byte(`{"value":"x"}`)); put.Code != http.StatusBadRequest {
		t.Errorf("65th = %d, want 400", put.Code)
	}
	if put := h.do(t, http.MethodPut, "/"+site.ID+"/env/V3", []byte(`{"value":"y"}`)); put.Code != http.StatusOK {
		t.Errorf("replacing one at the limit = %d, want 200", put.Code)
	}
}

// Every change is audited by name; a value never reaches the log.
func TestSites_VariableChangesAreAuditedByNameOnly(t *testing.T) {
	h, audit, site := newEnvHarness(t)
	h.do(t, http.MethodPut, "/"+site.ID+"/env", []byte(`{"vars":{"ONE":"top-secret-1","TWO":"top-secret-2"}}`))
	h.do(t, http.MethodPut, "/"+site.ID+"/env/THREE", []byte(`{"value":"top-secret-3"}`))
	h.do(t, http.MethodDelete, "/"+site.ID+"/env/ONE", nil)
	h.do(t, http.MethodPut, "/"+site.ID+"/env/EXCALIBASE_URL", []byte(`{"value":"x"}`))
	var actions []string
	for _, entry := range audit.entries {
		actions = append(actions, entry.Action)
		if entry.ProjectID != sitesTestProject || entry.ResourceID != site.ID || entry.Resource != "site" {
			t.Errorf("entry = %+v", entry)
		}
		if strings.Contains(entry.Details, "top-secret") {
			t.Errorf("a value reached the audit: %s", entry.Details)
		}
	}
	if want := []string{"site.env.replace", "site.env.set", "site.env.delete"}; !reflect.DeepEqual(actions, want) {
		t.Fatalf("actions = %v, want %v (a refused change is not audited)", actions, want)
	}
	if !strings.Contains(audit.entries[0].Details, "ONE") || !strings.Contains(audit.entries[0].Details, "TWO") ||
		!strings.Contains(audit.entries[1].Details, "THREE") || !strings.Contains(audit.entries[2].Details, "ONE") {
		t.Errorf("details do not name the variables: %+v %+v %+v", audit.entries[0].Details, audit.entries[1].Details, audit.entries[2].Details)
	}
}
