package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	matrixContainerA = "prj-aaaaaaaaaaaa"
	matrixContainerB = "prj-bbbbbbbbbbbb"
)

// matrixIAM is the platform store the shadow check reads in the matrix: the two
// orgs and two projects the matrix seeds, and the members the fake platform holds.
// blind makes the check see nobody's attachments, which the matrix must notice.
type matrixIAM struct {
	platform *fakePlatform
	blind    bool
}

var matrixContainers = map[string]*domain.Project{
	matrixContainerA: {ID: matrixContainerA, OrgID: matrixOrgA, Status: domain.ProjectActive},
	matrixContainerB: {ID: matrixContainerB, OrgID: matrixOrgB, Status: domain.ProjectActive},
}

var matrixContainerOf = map[string]string{matrixProjectA: matrixContainerA, matrixProjectB: matrixContainerB}

func (m *matrixIAM) FindOrgByID(_ context.Context, id string) (*domain.Org, error) {
	if id != matrixOrgA && id != matrixOrgB {
		return nil, storage.ErrContainerNotFound
	}
	return &domain.Org{ID: id}, nil
}

func (m *matrixIAM) FindProject(_ context.Context, id string) (*domain.Project, error) {
	if project := matrixContainers[id]; project != nil {
		return project, nil
	}
	return nil, storage.ErrContainerNotFound
}

func (m *matrixIAM) ProjectForDatabase(ctx context.Context, key string) (*domain.Project, error) {
	return m.FindProject(ctx, matrixContainerOf[key])
}

func (m *matrixIAM) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	_, found := matrixContainerOf[alias]
	return alias, found, nil
}

func (m *matrixIAM) Attachments(ctx context.Context, orgID, userID string) ([]iam.Attachment, error) {
	member, err := m.platform.GetOrgMember(ctx, orgID, userID)
	if m.blind || err != nil || member == nil {
		return nil, err
	}
	policy, found := iam.ManagedForRole(member.Role)
	if !found {
		return nil, nil
	}
	return []iam.Attachment{{Managed: policy.ID(), Scope: iam.ScopeAll}}, nil
}

func (m *matrixIAM) PolicyDocument(context.Context, string, string, int) ([]byte, error) {
	return nil, fmt.Errorf("the matrix attaches managed policies only")
}

// shadowSink gathers what the shadow check reports, request by request.
type shadowSink struct {
	mu      sync.Mutex
	results []shadow.Result
}

func (s *shadowSink) add(result shadow.Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results = append(s.results, result)
}

func (s *shadowSink) take() []shadow.Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.results
	s.results = nil
	return taken
}

// shadowedMatrix is the policy matrix's router with the shadow check on.
func shadowedMatrix(t *testing.T, source *matrixIAM) (*policyHarness, []principal, *shadow.Shadow, *shadowSink) {
	t.Helper()
	sink := &shadowSink{}
	var check *shadow.Shadow
	harness, principals := policyRouterTweaked(t, func(*domain.DatabaseInstance) {}, func(deps *handlerDeps) {
		check = shadow.New(shadow.Options{Flags: features.NewStatic(features.IAMShadow), Directory: source, Grants: source, Observe: sink.add})
		deps.iamShadow = check
	})
	source.platform = harness.platform
	t.Cleanup(check.Close)
	return harness, principals, check, sink
}

// shadowFinding is one request the shadow check did not agree with.
type shadowFinding struct {
	cell   string
	result shadow.Result
}

func (f shadowFinding) String() string {
	return fmt.Sprintf("%s: %s %s real=%d decision=%d reason=%s routed=%q", f.cell, f.result.Kind, f.result.Direction, f.result.RealStatus, f.result.Decision, f.result.Reason, f.result.Routed)
}

// knownShadowMismatches are rows where the shadow check and the router honestly
// differ, each with why. They are not hidden: the test fails when one stops
// differing, so the entry cannot go stale, and any other row that differs fails.
var knownShadowMismatches = map[string]string{
	"POST /api/projects/{projectId}/databases": "the matrix names a database key, which the route refuses with 403 or 409 after its role check " +
		"because adding a database wants the container id; the decision answers 404 for a database id there, as it does for no id. " +
		"No client sends a database id to this route; one that did would be counted here.",
}

// knownShadowMismatchCount pins how many cells each known row explains, so a new one fails.
var knownShadowMismatchCount = map[string]int{"POST /api/projects/{projectId}/databases": 7}

// knownDirections is how the decision's refusal (404) shows against each live answer of a known row: a
// role refusal (403) is another status, a handler's conflict (409) reads as the route allowing.
var knownDirections = map[int]shadow.Direction{
	http.StatusForbidden: shadow.DirectionStatusDiffers,
	http.StatusConflict:  shadow.DirectionDecisionRefuses,
}

// knownRowOf is the row of a mismatch the table explains, and only in the way it explains it: the decision
// refusing what the route refuses with 403 or 409. A live 2xx there, or the decision allowing, is not known.
func knownRowOf(finding shadowFinding) (row string, known bool) {
	row, _, _ = strings.Cut(finding.cell, " as ")
	_, listed := knownShadowMismatches[row]
	direction, status := knownDirections[finding.result.RealStatus]
	return row, listed && status && finding.result.Direction == direction && finding.result.Decision != 0
}

// shadowRun drives rows x principals, the cells the table asserts, and sorts
// what the shadow check made of each.
type shadowRun struct {
	compared, handlerRefusals int
	skipped                   map[shadow.Kind]int
	known                     map[string]int
	mismatches, oddities      []shadowFinding
}

// judge sorts one request's results. A refusal whose body is not a gate's own
// words is a handler answering after the gate allowed, which is not a mismatch.
func (run *shadowRun) judge(cell, body string, results []shadow.Result) {
	for _, result := range results {
		finding := shadowFinding{cell: cell, result: result}
		switch {
		case result.Kind == shadow.KindCompared && !result.Direction.Mismatch():
			run.compared++
		case result.Kind == shadow.KindCompared && result.Direction == shadow.DirectionDecisionAllows && !isGateRefusal(body):
			run.handlerRefusals++
		case result.Kind == shadow.KindCompared:
			run.record(finding)
		case strings.HasPrefix(string(result.Kind), "skipped_") && result.Kind != shadow.KindSkippedGrants, result.Kind == shadow.KindUnrouted:
			run.skipped[result.Kind]++
		default:
			run.oddities = append(run.oddities, finding)
		}
	}
}

func (run *shadowRun) record(finding shadowFinding) {
	if row, known := knownRowOf(finding); known {
		run.known[row]++
		return
	}
	run.mismatches = append(run.mismatches, finding)
}

func driveShadowMatrix(t *testing.T, harness *policyHarness, principals []principal, check *shadow.Shadow, sink *shadowSink, keep func(routepolicy.Key) bool) *shadowRun {
	t.Helper()
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	run := &shadowRun{skipped: map[shadow.Kind]int{}, known: map[string]int{}}
	keys := make([]routepolicy.Key, 0, len(index))
	for key := range index {
		if keep(key) {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	for _, key := range keys {
		for _, p := range principals {
			if routepolicy.Expect(index[key], key.Method, p.Principal) == routepolicy.Unasserted {
				continue
			}
			_, body := harness.request(key.Method, concreteRequestPath(key.Pattern), p.token)
			check.Idle()
			run.judge(key.String()+" as "+p.Name, body, sink.take())
		}
	}
	return run
}

func everyKey(routepolicy.Key) bool { return true }

func TestRoutePolicyMatrixHasNoShadowMismatch(t *testing.T) {
	silenceRecovererStacks(t)
	harness, principals, check, sink := shadowedMatrix(t, &matrixIAM{})
	run := driveShadowMatrix(t, harness, principals, check, sink, everyKey)
	t.Logf("%d requests agreed, %d handler refusals after an allowed gate, skipped %v", run.compared, run.handlerRefusals, run.skipped)
	for _, finding := range append(run.mismatches, run.oddities...) {
		t.Errorf("%s", finding)
	}
	for row := range knownShadowMismatches {
		if run.known[row] != knownShadowMismatchCount[row] {
			t.Errorf("%s differs in %d cells, want %d; a new one is not known", row, run.known[row], knownShadowMismatchCount[row])
		}
	}
	if run.compared < 1000 {
		t.Errorf("only %d requests were compared; the matrix did not drive the shadow check", run.compared)
	}
	if skipped := run.skipped[shadow.KindSkippedBodyOrg]; skipped != 0 {
		t.Errorf("%d requests that name their org in the body were skipped; the handler reports it (orgreport)", skipped)
	}
}

// The matrix must be able to fail: a shadow check that sees nobody's
// attachments refuses what the routes allow, and has to be reported.
func TestShadowMatrixSeesADecisionThatDisagrees(t *testing.T) {
	silenceRecovererStacks(t)
	harness, principals, check, sink := shadowedMatrix(t, &matrixIAM{blind: true})
	run := driveShadowMatrix(t, harness, principals, check, sink, func(key routepolicy.Key) bool {
		return key.Method == http.MethodGet && strings.HasPrefix(key.Pattern, "/api/provision/{projectId}/")
	})
	refusing := 0
	for _, finding := range run.mismatches {
		if finding.result.Direction == shadow.DirectionDecisionRefuses {
			refusing++
		}
	}
	if refusing == 0 {
		t.Fatalf("a blind decision went unnoticed: %d agreed, %d mismatches", run.compared, len(run.mismatches))
	}
}

var timestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)

// differsPerRouter are the answers each router builds on its own: the process metrics, and a
// signing key made when the router is, so two routers never give the same bytes.
var differsPerRouter = map[string]bool{"/metrics": true, "/api/vault/pki/public-key": true}

// stable masks the clock in a body, which is what two answers to the same request differ by.
// A list some handlers build from a map comes in any order, so the bytes are compared as a set.
func stable(body string) string {
	masked := []byte(timestamp.ReplaceAllString(body, "<time>"))
	slices.Sort(masked)
	return string(masked)
}

// The real router answers every cell of the matrix the same with the shadow
// check on as with it off.
func TestShadowOnChangesNoAnswerOfTheRoutePolicyMatrix(t *testing.T) {
	silenceRecovererStacks(t)
	plain, plainPrincipals := policyRouter(t)
	shadowed, principals, check, sink := shadowedMatrix(t, &matrixIAM{})
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	cells := 0
	for key := range index {
		for i, p := range principals {
			if routepolicy.Expect(index[key], key.Method, p.Principal) == routepolicy.Unasserted {
				continue
			}
			path := concreteRequestPath(key.Pattern)
			wantCode, wantBody := plain.request(key.Method, path, plainPrincipals[i].token)
			code, body := shadowed.request(key.Method, path, p.token)
			check.Idle()
			sink.take()
			cells++
			if code != wantCode || (!differsPerRouter[path] && stable(body) != stable(wantBody)) {
				t.Errorf("%s as %s: with shadow %d %q, without %d %q", key, p.Name, code, body, wantCode, wantBody)
			}
		}
	}
	if cells < 1000 {
		t.Fatalf("only %d cells compared", cells)
	}
}
