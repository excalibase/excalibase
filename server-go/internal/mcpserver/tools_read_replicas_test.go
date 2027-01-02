package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// replicaSource answers the replica routes' service calls with two replicas and a lag, so the real handler writes
// what a consumer is given.
type replicaSource struct{}

func (replicaSource) CreateReadReplica(context.Context, string, service.ReplicaRequest) (*domain.DatabaseInstance, error) {
	return nil, nil
}

func (replicaSource) ListReadReplicas(string) ([]*domain.DatabaseInstance, error) {
	return []*domain.DatabaseInstance{
		{ProjectID: "proj-rep00001", ProjectName: "reports", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj-a"},
		{ProjectID: "proj-rep00002", ProjectName: "analytics", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj-a"},
	}, nil
}

func (replicaSource) StartReadReplicaPromotion(_ context.Context, _, replicaID string, _ func(error)) (*service.ReplicaPromotion, error) {
	return &service.ReplicaPromotion{ReplicaID: replicaID, State: service.PromotionRunning}, nil
}

func (replicaSource) ReadReplicaPromotion(_ context.Context, _, replicaID string) (*service.ReplicaPromotion, error) {
	return &service.ReplicaPromotion{ReplicaID: replicaID, State: service.PromotionDone}, nil
}

func (replicaSource) SetPromotionObserver(func(context.Context, string, string, error)) {}

func (replicaSource) ReplicaLag(_ context.Context, replica *domain.DatabaseInstance) (*domain.ReplicaLag, error) {
	if replica.ProjectID == "proj-rep00001" {
		return &domain.ReplicaLag{Streaming: true, Bytes: ptr[int64](2048), Seconds: ptr(1.5)}, nil
	}
	return &domain.ReplicaLag{Streaming: true, Bytes: ptr[int64](0), Seconds: ptr(0.0)}, nil
}

// realReplicaList is what the replica list route answers, written by the route's own handler.
func realReplicaList() string {
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/replicas", func(r chi.Router) {
		handler.NewReplicaHandler(replicaSource{}, nil).Routes(r)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/provision/proj-a/replicas/", nil)
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "u"}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Body.String()
}

// realPromotionAnswer is what a route answers for the replica, written by the route's own handler: the 202 of the
// promotion when poll is false, the status when it is true.
func realPromotionAnswer(replicaID string, poll bool) string {
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/replicas", func(r chi.Router) {
		handler.NewReplicaHandler(replicaSource{}, nil).Routes(r)
	})
	method, suffix := http.MethodPost, "/promote"
	if poll {
		method, suffix = http.MethodGet, "/promotion"
	}
	req := httptest.NewRequest(method, "/api/provision/proj-a/replicas/"+replicaID+suffix, nil)
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "u"}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Body.String()
}

// The preview reads the list the handler really writes, and says what it measured.
func TestPromotePreviewDescribesTheReplicaTheRealListRouteGives(t *testing.T) {
	c := destructiveCases()[3]
	for _, candidate := range destructiveCases() {
		if candidate.tool == "promote_read_replica" {
			c = candidate
		}
	}
	h := newHarness(t, c)
	out := structured(t, callTool(t, h.connect(writeCaller()), c.tool, c.args))
	text := realJSON(out, nil)
	for _, want := range []string{"reports", "2048 bytes", "1.5 seconds", "behind what it received"} {
		if !strings.Contains(text, want) {
			t.Errorf("the preview lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "applied everything") {
		t.Errorf("a replica with a lag claims to be caught up: %s", text)
	}
}

func TestLagSentenceSaysOnlyWhatWasMeasured(t *testing.T) {
	cases := map[string]struct {
		lag  *replicaLagView
		want string
	}{
		"unread":        {nil, "unknown"},
		"not receiving": {&replicaLagView{}, "not receiving"},
		"caught up":     {&replicaLagView{Streaming: true, Bytes: ptr[int64](0), Seconds: ptr(0.0)}, "applied everything it received"},
		"behind":        {&replicaLagView{Streaming: true, Bytes: ptr[int64](10), Seconds: ptr(2.0)}, "10 bytes and 2.0 seconds"},
	}
	for name, c := range cases {
		if got := lagSentence(c.lag); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q lacks %q", name, got, c.want)
		}
	}
	if got := lagSentence(&replicaLagView{}); strings.Contains(got, "applied everything") || strings.Contains(got, "0 bytes") {
		t.Errorf("a replica that is not receiving is described as caught up: %q", got)
	}
}

// EXC-1604: the sentence names what is known of a replica that stopped receiving, and no number that is not.
func TestLagSentenceSaysWhatACutOffReplicaLacks(t *testing.T) {
	until := time.Date(2027, 1, 2, 14, 5, 0, 0, time.UTC)
	cases := map[domain.ReplicaState]struct {
		bytes *int64
		want  string
	}{
		domain.ReplicaNotReceiving:  {ptr[int64](285054664), "about 285054664 bytes"},
		domain.ReplicaLost:          {ptr[int64](637376200), "can no longer catch up"},
		domain.ReplicaSourceStopped: {nil, "the distance is unknown"},
		domain.ReplicaUnknown:       {nil, "the distance is unknown"},
	}
	for state, c := range cases {
		got := lagSentence(&replicaLagView{State: string(state), Bytes: c.bytes, DataUntil: &until})
		if !strings.Contains(got, c.want) || !strings.Contains(got, "2027-01-02T14:05:00Z") {
			t.Errorf("%s: %q lacks %q or the time", state, got, c.want)
		}
	}
}

func TestPollHintSurvivesAnAnswerWithNoBody(t *testing.T) {
	for _, answer := range []map[string]any{nil, {}, {"state": "running"}} {
		got := withPollHint(answer)
		if !strings.Contains(got["poll"].(string), "get_read_replica_promotion") {
			t.Errorf("%v: %v", answer, got)
		}
	}
}
