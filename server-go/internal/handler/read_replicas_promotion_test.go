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
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	promotePath = "/api/provision/proj-src00001/replicas/proj-rep00001/promote"
	statusPath  = "/api/provision/proj-src00001/replicas/proj-rep00001/promotion"
)

func TestPromotingAReplicaAnswers202WithAStatusUrlAndIsAudited(t *testing.T) {
	api, audit := &fakeReplicaAPI{}, &replicaAudit{}
	w := callReplicas(replicaRouter(NewReplicaHandler(api, audit)), http.MethodPost, promotePath, "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var view PromotionView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.ReplicaID != "proj-rep00001" || view.State != "running" || view.StatusURL != statusPath {
		t.Errorf("view = %+v", view)
	}
	if len(api.promoted) != 1 || api.promoted[0] != "proj-src00001/proj-rep00001" {
		t.Errorf("service saw %v", api.promoted)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "read_replica.promote_requested" || audit.entries[0].ResourceID != "proj-rep00001" ||
		audit.entries[0].ProjectID != "proj-src00001" || audit.entries[0].UserID != "u-admin" {
		t.Errorf("audit = %+v", audit.entries)
	}
}

func TestAPromotionIsAuditedWhenItEndsAsDoneOrUnfinished(t *testing.T) {
	var unfinished error = fmt.Errorf("%w: source unreachable at 10.0.0.1", service.ErrPromotionUnfinished)
	var done error
	for name, c := range map[string]struct {
		outcome *error
		action  string
	}{"done": {&done, "read_replica.promote"}, "unfinished": {&unfinished, "read_replica.promote_unfinished"}} {
		audit := &replicaAudit{}
		callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{finish: c.outcome}, audit)), http.MethodPost, promotePath, "")
		var outcome *domain.AuditEntry
		for _, entry := range audit.entries {
			if entry.Action == c.action {
				outcome = entry
			}
		}
		if len(audit.entries) != 2 || outcome == nil || outcome.ResourceID != "proj-rep00001" || outcome.UserID != "u-admin" || strings.Contains(outcome.Details, "10.0.0.1") {
			t.Errorf("%s: audit = %+v", name, audit.entries)
		}
	}
}

func TestAPromotionRefusalIsNotAudited(t *testing.T) {
	audit := &replicaAudit{}
	callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{err: service.ErrReplicaNotReady}, audit)), http.MethodPost, promotePath, "")
	if len(audit.entries) != 0 {
		t.Fatalf("audit = %+v", audit.entries)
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
		"unavailable":          {service.ErrReplicaPromoteUnavailable, http.StatusServiceUnavailable},
		"no backup store":      {service.ErrPromotionNoBackupStore, http.StatusServiceUnavailable},
		"anything else is 500": {errors.New("pq: refused at 10.0.0.1"), http.StatusInternalServerError},
	}
	for name, c := range cases {
		w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{err: c.err}, nil)), http.MethodPost, promotePath, "")
		if w.Code != c.want || strings.Contains(w.Body.String(), "10.0.0.1") {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, c.want)
		}
	}
}

func TestAPromotionRefusesABadIdBeforeAskingTheService(t *testing.T) {
	api := &fakeReplicaAPI{}
	for _, path := range []string{"/api/provision/proj-src00001/replicas/bad%20id/promote", "/api/provision/proj-src00001/replicas/bad%20id/promotion"} {
		method := http.MethodPost
		if strings.HasSuffix(path, "promotion") {
			method = http.MethodGet
		}
		if w := callReplicas(replicaRouter(NewReplicaHandler(api, nil)), method, path, ""); w.Code != http.StatusBadRequest || len(api.promoted) != 0 {
			t.Fatalf("%s: %d, asked %v", path, w.Code, api.promoted)
		}
	}
}

// The run ends long after the caller has gone, so its audit must not be written under the request's context.
func TestAPromotionIsAuditedEvenWhenTheCallerHungUp(t *testing.T) {
	audit := &contextAudit{}
	ctx, cancel := context.WithCancel(context.Background())
	var done error
	api := &fakeReplicaAPI{finish: &done, onPromote: cancel}
	req := httptest.NewRequest(http.MethodPost, promotePath, nil).WithContext(auth.SetUser(ctx, &domain.User{ID: "u-admin"}))
	replicaRouter(NewReplicaHandler(api, audit)).ServeHTTP(httptest.NewRecorder(), req)
	if audit.cancelled {
		t.Fatal("the audit was written under a cancelled context")
	}
	if audit.entries != 2 {
		t.Fatalf("%d audit entries", audit.entries)
	}
}

func TestThePromotionStatusAnswersEachStateAndRefusesWhatIsNotThere(t *testing.T) {
	for state, message := range map[service.PromotionState]string{service.PromotionPending: "", service.PromotionRunning: "", service.PromotionDone: "", service.PromotionFailed: "promote it again"} {
		api := &fakeReplicaAPI{status: service.ReplicaPromotion{State: state, Message: message}}
		w := callReplicas(replicaRouter(NewReplicaHandler(api, nil)), http.MethodGet, statusPath, "")
		var view PromotionView
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || w.Code != http.StatusOK || view.State != string(state) || view.Message != message || view.StatusURL != statusPath {
			t.Errorf("%s: %d %s", state, w.Code, w.Body)
		}
	}
	for name, c := range map[string]struct {
		err  error
		want int
	}{"never asked": {service.ErrNoPromotion, http.StatusNotFound}, "no such replica": {service.ErrProjectNotFound, http.StatusNotFound}, "anything else": {errors.New("pq: down at 10.0.0.1"), http.StatusInternalServerError}} {
		w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{err: c.err}, nil)), http.MethodGet, statusPath, "")
		if w.Code != c.want || strings.Contains(w.Body.String(), "10.0.0.1") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

// The promotion answers are a contract with Studio, which reads the same file in its own tests.
func TestThePromotionAnswersMatchTheFixtureStudioReads(t *testing.T) {
	got := map[string]any{}
	record := func(name string, w *httptest.ResponseRecorder) {
		var body any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		got[name] = body
	}
	record("accepted", callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{}, nil)), http.MethodPost, promotePath, ""))
	for name, status := range map[string]service.ReplicaPromotion{
		"pending": {State: service.PromotionPending}, "running": {State: service.PromotionRunning}, "done": {State: service.PromotionDone},
		"failed": {State: service.PromotionFailed, Message: service.ErrPromotionUnfinished.Error()},
	} {
		record(name, callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{status: status}, nil)), http.MethodGet, statusPath, ""))
	}
	raw, err := os.ReadFile("../../../frontend/src/test/fixtures/replica-promotion.json")
	if err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		encoded, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("the routes answer\n%s\nthe fixture Studio reads holds\n%s", encoded, raw)
	}
}

func TestJoiningARunningPromotionIsNotAuditedAsANewRequest(t *testing.T) {
	audit := &replicaAudit{}
	w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{joined: true}, audit)), http.MethodPost, promotePath, "")
	if w.Code != http.StatusAccepted || len(audit.entries) != 0 {
		t.Fatalf("%d, audit = %+v", w.Code, audit.entries)
	}
}

func TestAResumedPromotionIsAuditedByTheSystem(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		action string
	}{"done": {nil, "read_replica.promote"}, "unfinished": {service.ErrPromotionUnfinished, "read_replica.promote_unfinished"}} {
		api, audit := &fakeReplicaAPI{}, &replicaAudit{}
		NewReplicaHandler(api, audit)
		if api.observer == nil {
			t.Fatal("the handler did not ask to be told how a resumed promotion ended")
		}
		api.observer(context.Background(), "proj-src00001", "proj-rep00001", c.err)
		if len(audit.entries) != 1 || audit.entries[0].Action != c.action || audit.entries[0].UserID != "system" ||
			audit.entries[0].ResourceID != "proj-rep00001" || audit.entries[0].ProjectID != "proj-src00001" {
			t.Errorf("%s: audit = %+v", name, audit.entries)
		}
	}
}

func TestTheListSaysWhichReplicasArePromoting(t *testing.T) {
	promoting := &domain.DatabaseInstance{ProjectID: "proj-rep00001", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj-src00001", CurrentStage: domain.StagePromoting}
	idle := &domain.DatabaseInstance{ProjectID: "proj-rep00002", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj-src00001"}
	w := callReplicas(replicaRouter(NewReplicaHandler(&fakeReplicaAPI{listed: []*domain.DatabaseInstance{promoting, idle}}, nil)), http.MethodGet, "/api/provision/proj-src00001/replicas/", "")
	var body struct {
		Replicas []ReplicaView `json:"replicas"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Replicas) != 2 || !body.Replicas[0].Promoting || body.Replicas[1].Promoting {
		t.Fatalf("%s", w.Body)
	}
}
