package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fakeReplicaAPI struct {
	created []string
	owner   string
	name    string
	err     error
	listed  []*domain.DatabaseInstance
	// promoted holds "source/replica" for every promotion asked; lagErr makes the lag unreadable.
	promoted []string
	lagErr   error
	lagMu    sync.Mutex
	lagReads []string
	lagGate  func()
	// onPromote runs inside the promotion, as a caller hanging up would.
	onPromote func()
}

func (f *fakeReplicaAPI) CreateReadReplica(_ context.Context, sourceID string, req service.ReplicaRequest) (*domain.DatabaseInstance, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.created, f.owner, f.name = append(f.created, sourceID), req.OwnerID, req.Name
	return &domain.DatabaseInstance{ProjectID: "proj-rep00001", ProjectName: req.Name, SourceProjectID: sourceID, Kind: domain.KindReadReplica,
		Status: "PROVISIONING", CreatedAt: &domain.FlexTime{Time: time.Unix(5, 0).UTC()}, OrgID: "org-secret", Infra: domain.NewInfraNames("proj-rep00001")}, nil
}

func (f *fakeReplicaAPI) ListReadReplicas(string) ([]*domain.DatabaseInstance, error) {
	return f.listed, f.err
}

func (f *fakeReplicaAPI) PromoteReadReplica(_ context.Context, sourceID, replicaID string) (*domain.DatabaseInstance, error) {
	f.promoted = append(f.promoted, sourceID+"/"+replicaID)
	if f.onPromote != nil {
		f.onPromote()
	}
	if f.err != nil {
		return nil, f.err
	}
	return &domain.DatabaseInstance{ProjectID: replicaID, ProjectName: "reports", Status: "ACTIVE", Kind: domain.KindPrimary, OrgID: "org-secret"}, nil
}

func (f *fakeReplicaAPI) ReplicaLag(_ context.Context, replica *domain.DatabaseInstance) (*domain.ReplicaLag, error) {
	f.lagMu.Lock()
	f.lagReads = append(f.lagReads, replica.ProjectID)
	f.lagMu.Unlock()
	if f.lagGate != nil {
		f.lagGate()
	}
	if f.lagErr != nil {
		return nil, f.lagErr
	}
	return &domain.ReplicaLag{Streaming: true, Bytes: 10, Seconds: 1.5}, nil
}

type replicaAudit struct{ entries []*domain.AuditEntry }

func (a *replicaAudit) LogAudit(_ context.Context, e *domain.AuditEntry) error {
	a.entries = append(a.entries, e)
	return nil
}

func replicaRouter(h *ReplicaHandler) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}/replicas", func(r chi.Router) {
		h.Routes(r, func(next http.Handler) http.Handler { return next })
	})
	return r
}

func callReplicas(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "u-admin"}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestCreatingAReplicaAnswers202WithoutInternalsAndIsAudited(t *testing.T) {
	api, audit := &fakeReplicaAPI{}, &replicaAudit{}
	w := callReplicas(replicaRouter(NewReplicaHandler(api, audit)), http.MethodPost, "/api/provision/proj-src00001/replicas/", `{"name":"reports"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	for _, leaked := range []string{"org-secret", "cluster", "orgId", "infra"} {
		if strings.Contains(body, leaked) {
			t.Errorf("the answer leaks %q: %s", leaked, body)
		}
	}
	if !strings.Contains(body, `"projectId":"proj-rep00001"`) || !strings.Contains(body, `"sourceProjectId":"proj-src00001"`) {
		t.Errorf("body = %s", body)
	}
	if len(api.created) != 1 || api.created[0] != "proj-src00001" || api.owner != "u-admin" || api.name != "reports" {
		t.Errorf("service saw %v owner %q name %q", api.created, api.owner, api.name)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "read_replica.create" || audit.entries[0].ResourceID != "proj-rep00001" ||
		audit.entries[0].ProjectID != "proj-src00001" || audit.entries[0].UserID != "u-admin" {
		t.Errorf("audit = %+v", audit.entries)
	}
}

func TestAReplicaCreateMapsEachRefusalToItsStatus(t *testing.T) {
	cases := map[string]struct {
		err  error
		want int
	}{
		"no such source":       {service.ErrProjectNotFound, http.StatusNotFound},
		"unsuitable source":    {domain.ErrReplicaSourceUnsuitable, http.StatusConflict},
		"plan limit":           {service.ErrReplicaLimitReached, http.StatusConflict},
		"no builder":           {service.ErrReplicaBuilderUnavailable, http.StatusServiceUnavailable},
		"store cannot hold":    {service.ErrReplicaStoreUnsupported, http.StatusServiceUnavailable},
		"a blank name":         {service.ErrInvalidReplicaName, http.StatusBadRequest},
		"anything else is 500": {errors.New("pq: refused at 10.0.0.1"), http.StatusInternalServerError},
	}
	for name, c := range cases {
		audit := &replicaAudit{}
		w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{err: c.err}, audit)), http.MethodPost, "/api/provision/proj-src00001/replicas/", `{}`)
		if w.Code != c.want || strings.Contains(w.Body.String(), "10.0.0.1") {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, c.want)
		}
		if len(audit.entries) != 0 {
			t.Errorf("%s: a refused create was audited as made", name)
		}
	}
}

func TestAReplicaCreateRefusesABadBody(t *testing.T) {
	h := replicaRouter(NewReplicaHandler(&fakeReplicaAPI{}, nil))
	if w := callReplicas(h, http.MethodPost, "/api/provision/proj-src00001/replicas/", `{nope`); w.Code != http.StatusBadRequest {
		t.Errorf("bad json: %d", w.Code)
	}
	if w := callReplicas(h, http.MethodPost, "/api/provision/bad%20id/replicas/", `{}`); w.Code != http.StatusBadRequest {
		t.Errorf("bad project id: %d", w.Code)
	}
}

func TestListingReplicasShowsOnlyTheirPublicFields(t *testing.T) {
	api := &fakeReplicaAPI{listed: []*domain.DatabaseInstance{{ProjectID: "proj-r1", ProjectName: "r", SourceProjectID: "proj-src00001", Status: "ACTIVE", Namespace: "secret-ns"}}}
	w := callReplicas(replicaRouter(NewReplicaHandler(api, nil)), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"proj-r1"`) || strings.Contains(w.Body.String(), "secret-ns") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	empty := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{}, nil)), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	if !strings.Contains(empty.Body.String(), `"replicas":[]`) {
		t.Errorf("an empty list is [], got %s", empty.Body)
	}
}

func TestDeletingASourceWithReplicasAnswers409WithTheReasonNot500(t *testing.T) {
	w := httptest.NewRecorder()
	writeDeprovisionError(w, fmt.Errorf("%w (proj-src): read replica proj-r is scheduled for deletion", service.ErrSourceHasReplicas))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "read replica proj-r is scheduled for deletion") {
		t.Fatalf("%d %s, want 409 naming the replica", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	writeDeprovisionError(w, service.ErrReplicaStoreUnsupported)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a store that cannot say: %d, want 503", w.Code)
	}
}

type replicaAuditDown struct{ calls int }

func (a *replicaAuditDown) LogAudit(context.Context, *domain.AuditEntry) error {
	a.calls++
	return errors.New("audit store down")
}

func TestACreateStillAnswers202WhenItsAuditEntryCannotBeWritten(t *testing.T) {
	audit := &replicaAuditDown{}
	w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{}, audit)), http.MethodPost, "/api/provision/proj-src00001/replicas/", `{"name":"r"}`)
	if w.Code != http.StatusAccepted || audit.calls != 1 {
		t.Fatalf("%d after %d audit calls, want 202: the replica exists whether or not the note was kept", w.Code, audit.calls)
	}
}

func TestACreateWithNoAuditWriterStillWorks(t *testing.T) {
	w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{}, nil)), http.MethodPost, "/api/provision/proj-src00001/replicas/", `{}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d", w.Code)
	}
}

func TestListingReplicasMapsItsFailures(t *testing.T) {
	cases := map[string]struct {
		err  error
		want int
	}{
		"no such project":  {service.ErrProjectNotFound, http.StatusNotFound},
		"store cannot say": {service.ErrReplicaStoreUnsupported, http.StatusServiceUnavailable},
		"anything else":    {errors.New("pq: refused at 10.0.0.1"), http.StatusInternalServerError},
	}
	for name, c := range cases {
		w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{err: c.err}, nil)), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
		if w.Code != c.want || strings.Contains(w.Body.String(), "10.0.0.1") {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, c.want)
		}
	}
	if w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{}, nil)), http.MethodGet, "/api/provision/bad%20id/replicas/", ""); w.Code != http.StatusBadRequest {
		t.Errorf("a malformed project id: %d", w.Code)
	}
}

func TestAReplicaRefusalIsAConflictOnTheSharedMappersNeverAServerFault(t *testing.T) {
	for _, refusal := range []error{service.ErrReplicaReadOnly, service.ErrReplicaNeedsReaderLogin, service.ErrReplicaNotPublic, service.ErrSourceStreams} {
		rec := httptest.NewRecorder()
		if !writeProjectCreationError(rec, fmt.Errorf("claim: %w", refusal)) || rec.Code != http.StatusConflict {
			t.Errorf("%v: shared mapper %d", refusal, rec.Code)
		}
		rec = httptest.NewRecorder()
		writeDBEndpointError(rec, refusal)
		if rec.Code != http.StatusConflict {
			t.Errorf("%v: endpoint mapper %d", refusal, rec.Code)
		}
		if got := unsettledOr(fmt.Errorf("x: %w", refusal), http.StatusBadRequest); got != http.StatusConflict {
			t.Errorf("%v: unsettledOr %d", refusal, got)
		}
	}
}

// EXC-956 review L5: a plan budget refusal at admission is a 409 with the caller's numbers, not a 503.
func TestACreateRefusedByThePlanBudgetIsAConflictWithItsNumbers(t *testing.T) {
	refusal := &planbudget.Refusal{Dimension: "memory", Need: planbudget.Size{MemoryBytes: 2 << 30}}
	w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{err: refusal}, nil)), http.MethodPost, "/api/provision/proj-src00001/replicas/", `{}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "memory") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestPromotingAReplicaAnswers200WithoutInternalsAndIsAudited(t *testing.T) {
	api, audit := &fakeReplicaAPI{}, &replicaAudit{}
	w := callReplicas(replicaRouter(NewReplicaHandler(api, audit)), http.MethodPost, "/api/provision/proj-src00001/replicas/proj-rep00001/promote", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if body := w.Body.String(); strings.Contains(body, "org-secret") || !strings.Contains(body, `"promoted":true`) || !strings.Contains(body, `"projectId":"proj-rep00001"`) {
		t.Errorf("body = %s", body)
	}
	if len(api.promoted) != 1 || api.promoted[0] != "proj-src00001/proj-rep00001" {
		t.Errorf("service saw %v", api.promoted)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "read_replica.promote" || audit.entries[0].ResourceID != "proj-rep00001" ||
		audit.entries[0].ProjectID != "proj-src00001" || audit.entries[0].UserID != "u-admin" {
		t.Errorf("audit = %+v", audit.entries)
	}
}

func TestAPromotionMapsEachRefusalToItsStatus(t *testing.T) {
	cases := map[string]struct {
		err  error
		want int
	}{
		"no such replica":      {service.ErrProjectNotFound, http.StatusNotFound},
		"not ready":            {service.ErrReplicaNotReady, http.StatusConflict},
		"still being built":    {fmt.Errorf("project p is PROVISIONING; %w", service.ErrProjectNotActive), http.StatusConflict},
		"already promoted":     {storage.ErrNotAReplica, http.StatusConflict},
		"not running":          {storage.ErrReplicaNotRunning, http.StatusConflict},
		"busy":                 {service.ErrProjectOperationRunning, http.StatusConflict},
		"no project slot left": {&service.OrgProjectLimitError{Limit: 1, Tier: domain.Free}, http.StatusConflict},
		"half way":             {fmt.Errorf("%w: source unreachable at 10.0.0.1", service.ErrPromotionUnfinished), http.StatusBadGateway},
		"unavailable":          {service.ErrReplicaPromoteUnavailable, http.StatusServiceUnavailable},
		"no backup store":      {service.ErrPromotionNoBackupStore, http.StatusServiceUnavailable},
		"anything else is 500": {errors.New("pq: refused at 10.0.0.1"), http.StatusInternalServerError},
	}
	for name, c := range cases {
		audit := &replicaAudit{}
		w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{err: c.err}, audit)), http.MethodPost, "/api/provision/proj-src00001/replicas/proj-rep00001/promote", "")
		if w.Code != c.want || strings.Contains(w.Body.String(), "10.0.0.1") {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, c.want)
		}
		for _, entry := range audit.entries {
			if entry.Action == "read_replica.promote" {
				t.Errorf("%s: a refused promotion was audited as done", name)
			}
		}
	}
}

func TestAPromotionRefusesABadIdBeforeAskingTheService(t *testing.T) {
	api := &fakeReplicaAPI{}
	if w := callReplicas(replicaRouter(NewReplicaHandler(api, nil)), http.MethodPost, "/api/provision/proj-src00001/replicas/bad%20id/promote", ""); w.Code != http.StatusBadRequest || len(api.promoted) != 0 {
		t.Fatalf("%d, asked %v", w.Code, api.promoted)
	}
}

func TestTheReplicaListCarriesEachRunningReplicasLagAndSurvivesOneThatCannotBeRead(t *testing.T) {
	running := &domain.DatabaseInstance{ProjectID: "proj-rep00001", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj-src00001"}
	building := &domain.DatabaseInstance{ProjectID: "proj-rep00002", Status: "PROVISIONING", Kind: domain.KindReadReplica, SourceProjectID: "proj-src00001"}
	w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{listed: []*domain.DatabaseInstance{running, building}}, nil)), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	body := w.Body.String()
	if w.Code != http.StatusOK || strings.Count(body, `"lag"`) != 1 || !strings.Contains(body, `"bytes":10`) || !strings.Contains(body, `"seconds":1.5`) || !strings.Contains(body, `"streaming":true`) {
		t.Fatalf("%d %s: only the running replica has a lag", w.Code, body)
	}
	w = callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{listed: []*domain.DatabaseInstance{running}, lagErr: errors.New("exec refused at 10.0.0.1")}, nil)), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"lag"`) || strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Fatalf("%d %s: a replica that cannot be asked is listed without a lag", w.Code, w.Body)
	}
}

func TestAnUnfinishedPromotionIsAuditedAsUnfinishedAndAnotherRefusalIsNot(t *testing.T) {
	audit := &replicaAudit{}
	unfinished := fmt.Errorf("%w: source unreachable", service.ErrPromotionUnfinished)
	w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{err: unfinished}, audit)), http.MethodPost, "/api/provision/proj-src00001/replicas/proj-rep00001/promote", "")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("%d", w.Code)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "read_replica.promote_unfinished" || audit.entries[0].ResourceID != "proj-rep00001" ||
		audit.entries[0].ProjectID != "proj-src00001" || strings.Contains(audit.entries[0].Details, "unreachable") {
		t.Errorf("audit = %+v", audit.entries)
	}
}

// The promotion has run to its end by the time the caller is told, so a caller that hung up must not lose the audit.
func TestAPromotionIsAuditedEvenWhenTheCallerHungUp(t *testing.T) {
	audit := &contextAudit{}
	ctx, cancel := context.WithCancel(context.Background())
	api := &fakeReplicaAPI{onPromote: cancel}
	req := httptest.NewRequest(http.MethodPost, "/api/provision/proj-src00001/replicas/proj-rep00001/promote", nil).WithContext(auth.SetUser(ctx, &domain.User{ID: "u-admin"}))
	replicaRouter(NewReplicaHandler(api, audit)).ServeHTTP(httptest.NewRecorder(), req)
	if audit.cancelled {
		t.Fatal("the audit was written under a cancelled context")
	}
	if audit.entries != 1 {
		t.Fatalf("%d audit entries", audit.entries)
	}
}

type contextAudit struct {
	entries   int
	cancelled bool
}

func (a *contextAudit) LogAudit(ctx context.Context, _ *domain.AuditEntry) error {
	a.entries++
	a.cancelled = ctx.Err() != nil
	return ctx.Err()
}

func twoRunningReplicas() []*domain.DatabaseInstance {
	return []*domain.DatabaseInstance{
		{ProjectID: "proj-rep00001", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj-src00001"},
		{ProjectID: "proj-rep00002", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj-src00001"},
	}
}

// Each replica is asked on its own, at the same time: one slow database does not make the list wait for each.
func TestTheLagsOfAListAreReadAtTheSameTime(t *testing.T) {
	var inflight, most atomic.Int32
	api := &fakeReplicaAPI{listed: twoRunningReplicas()}
	api.lagGate = func() {
		now := inflight.Add(1)
		for {
			seen := most.Load()
			if now <= seen || most.CompareAndSwap(seen, now) {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
		inflight.Add(-1)
	}
	w := callReplicas(replicaRouter(NewReplicaHandler(api, nil)), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	if w.Code != http.StatusOK || strings.Count(w.Body.String(), `"lag"`) != 2 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if most.Load() != 2 {
		t.Fatalf("%d replicas were asked at once, want 2", most.Load())
	}
}

func TestALagReadIsKeptForAWhileAndThenReadAgain(t *testing.T) {
	api := &fakeReplicaAPI{listed: twoRunningReplicas()[:1]}
	h := NewReplicaHandler(api, nil)
	clock := time.Unix(1000, 0)
	h.lags.now = func() time.Time { return clock }
	list := func() { callReplicas(replicaRouter(h), http.MethodGet, "/api/provision/proj-src00001/replicas/", "") }
	list()
	list()
	if len(api.lagReads) != 1 {
		t.Fatalf("%d reads for two lists inside the window", len(api.lagReads))
	}
	clock = clock.Add(lagKeptFor + time.Second)
	list()
	if len(api.lagReads) != 2 {
		t.Fatalf("%d reads once the window passed", len(api.lagReads))
	}
}

func TestAFailedLagReadIsNotKept(t *testing.T) {
	api := &fakeReplicaAPI{listed: twoRunningReplicas()[:1], lagErr: errors.New("exec refused")}
	h := NewReplicaHandler(api, nil)
	for range 2 {
		callReplicas(replicaRouter(h), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	}
	if len(api.lagReads) != 2 {
		t.Fatalf("%d reads: a replica that could not be asked is asked again", len(api.lagReads))
	}
}

// The list answer is a contract with Studio, which reads the same file in its own tests.
func TestTheReplicaListMatchesTheFixtureStudioReads(t *testing.T) {
	created := &domain.FlexTime{Time: time.Unix(1700000000, 0).UTC()}
	running := &domain.DatabaseInstance{ProjectID: "proj-rep00001", ProjectName: "reports", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj-src00001", CreatedAt: created}
	building := &domain.DatabaseInstance{ProjectID: "proj-rep00002", ProjectName: "analytics", Status: "PROVISIONING", Kind: domain.KindReadReplica, SourceProjectID: "proj-src00001", CreatedAt: created}
	w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{listed: []*domain.DatabaseInstance{running, building}}, nil)), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	var got any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../frontend/src/test/fixtures/replica-list.json")
	if err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the route answers\n%s\nthe fixture Studio reads holds\n%s", w.Body, raw)
	}
}

// A replica that was deleted is never asked about again, so nothing else would ever clear its entry.
func TestTheLagCacheForgetsReplicasNoLongerRead(t *testing.T) {
	api := &fakeReplicaAPI{listed: twoRunningReplicas()[:1]}
	h := NewReplicaHandler(api, nil)
	clock := time.Unix(1000, 0)
	h.lags.now = func() time.Time { return clock }
	callReplicas(replicaRouter(h), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	clock = clock.Add(lagKeptFor + time.Second)
	api.listed = twoRunningReplicas()[1:]
	callReplicas(replicaRouter(h), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	if len(h.lags.kept) != 1 {
		t.Fatalf("%d entries kept, want only the replica read last", len(h.lags.kept))
	}
	if _, stale := h.lags.kept["proj-rep00001"]; stale {
		t.Error("the deleted replica is still kept")
	}
}
