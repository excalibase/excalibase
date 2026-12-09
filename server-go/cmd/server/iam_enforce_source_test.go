package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
)

var errStoreDown = errors.New("the platform store is down")

// enforceSource is what the enforcing gate reads in the matrix: the same orgs, projects and managed
// attachments the shadow matrix has, with a read counter, switchable outages, and attachments added on top.
type enforceSource struct {
	*matrixIAM
	reads         atomic.Int64
	failDirectory atomic.Bool
	failGrants    atomic.Bool
	// extra is the attachments a caller holds besides their role's managed policy.
	extra func(orgID, userID string) []iam.Attachment
	// documents are the stored documents of the custom policies extra names, by policy id.
	documents map[string][]byte
}

func newEnforceSource() *enforceSource { return &enforceSource{matrixIAM: &matrixIAM{}} }

func (s *enforceSource) directoryRead() error {
	s.reads.Add(1)
	if s.failDirectory.Load() {
		return errStoreDown
	}
	return nil
}

func (s *enforceSource) FindOrgByID(ctx context.Context, id string) (*domain.Org, error) {
	if err := s.directoryRead(); err != nil {
		return nil, err
	}
	return s.matrixIAM.FindOrgByID(ctx, id)
}

func (s *enforceSource) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	if err := s.directoryRead(); err != nil {
		return nil, err
	}
	return s.matrixIAM.FindProject(ctx, id)
}

func (s *enforceSource) ProjectForDatabase(ctx context.Context, key string) (*domain.Project, error) {
	if err := s.directoryRead(); err != nil {
		return nil, err
	}
	return s.matrixIAM.ProjectForDatabase(ctx, key)
}

func (s *enforceSource) DatabaseKey(ctx context.Context, alias string) (string, bool, error) {
	if err := s.directoryRead(); err != nil {
		return "", false, err
	}
	return s.matrixIAM.DatabaseKey(ctx, alias)
}

func (s *enforceSource) Attachments(ctx context.Context, orgID, userID string) ([]iam.Attachment, error) {
	s.reads.Add(1)
	if s.failGrants.Load() {
		return nil, errStoreDown
	}
	attachments, err := s.matrixIAM.Attachments(ctx, orgID, userID)
	if err != nil || len(attachments) == 0 || s.extra == nil {
		return attachments, err
	}
	return append(attachments, s.extra(orgID, userID)...), nil
}

func (s *enforceSource) PolicyDocument(_ context.Context, _, policyID string, _ int) ([]byte, error) {
	s.reads.Add(1)
	if document, found := s.documents[policyID]; found {
		return document, nil
	}
	return nil, errors.New("no such policy")
}

// outcomeSink gathers what the gate reports, request by request.
type outcomeSink struct {
	mu       sync.Mutex
	outcomes []enforce.Outcome
}

func (s *outcomeSink) add(outcome enforce.Outcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outcomes = append(s.outcomes, outcome)
}

func (s *outcomeSink) take() []enforce.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.outcomes
	s.outcomes = nil
	return taken
}

// enforcedMatrix is the policy matrix's router with the enforcing gate mounted over source.
func enforcedMatrix(t *testing.T, source *enforceSource, flags features.Flags) (*policyHarness, []principal, *outcomeSink) {
	t.Helper()
	sink := &outcomeSink{}
	harness, principals := policyRouterTweaked(t, func(*domain.DatabaseInstance) {}, func(deps *handlerDeps) {
		deps.iamEnforce = enforce.New(enforce.Options{Flags: flags, Directory: source, Grants: source, Observe: sink.add})
	})
	source.matrixIAM.platform = harness.platform
	return harness, principals, sink
}

func iamOn() features.Flags  { return features.NewStatic(features.IAMEnforce) }
func iamOff() features.Flags { return features.NewStatic() }

// The gate main builds comes from the store: one that can read orgs and attachments decides, and one that cannot
// refuses everything while the flag is on, because a flag that is on never runs without the decision.
func TestNewIAMEnforce_AStoreThatCannotDecideRefusesWhileTheFlagIsOn(t *testing.T) {
	passed := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	recorder := httptest.NewRecorder()
	newIAMEnforce(struct{}{}, iamOn()).Middleware(passed).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("a store that cannot decide: %d, want 503", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	newIAMEnforce(newEnforceSource(), iamOn()).Middleware(passed).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Errorf("a store that decides, on a public route: %d, want it to pass", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	newIAMEnforce(struct{}{}, iamOff()).Middleware(passed).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Errorf("with the flag off: %d, want next", recorder.Code)
	}
}
