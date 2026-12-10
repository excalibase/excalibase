package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// policyOnlySource is the store the enforcing gate reads when what a person may do is set by their attachments
// alone: a person's attachments in org A are whatever the test says, whatever member row they have.
type policyOnlySource struct {
	*matrixIAM
	attach map[string]string
	reads  atomic.Int64
	fail   atomic.Bool
}

func newPolicyOnlySource(attach map[string]string) *policyOnlySource {
	return &policyOnlySource{matrixIAM: &matrixIAM{}, attach: attach}
}

func (s *policyOnlySource) Attachments(_ context.Context, orgID, userID string) ([]iam.Attachment, error) {
	s.reads.Add(1)
	if s.fail.Load() {
		return nil, errors.New("the platform store is down")
	}
	managed := s.attach[userID]
	if orgID != matrixOrgA || managed == "" {
		return nil, nil
	}
	return []iam.Attachment{{Managed: managed, Scope: iam.ScopeAll}}, nil
}

func policyOnlyMatrix(t *testing.T, source *policyOnlySource, flags features.Flags) (*policyHarness, []principal) {
	t.Helper()
	harness, principals := policyRouterTweaked(t, func(*domain.DatabaseInstance) {}, func(deps *handlerDeps) {
		deps.iamEnforce = enforce.New(enforce.Options{Flags: flags, Directory: source, Grants: source})
	})
	source.matrixIAM.platform = harness.platform
	return harness, principals
}

// roleCases say whose answers a person gets when their attachments are a role's managed policy.
type policyCase struct {
	name         string
	callerID     string
	caller       string
	managed      string
	answersLike  string
	hasMemberRow bool
}

func policyOnlyCases() []policyCase {
	return []policyCase{
		{"viewer row, owner policy", policyViewerID, "orgViewer", "OwnerAccess", "orgOwner", true},
		{"owner row, viewer policy", policyOwnerID, "orgOwner", "ViewerAccess", "orgViewer", true},
		{"admin row, developer policy", policyAdminID, "orgAdmin", "DeveloperAccess", "orgDeveloper", true},
		{"developer row, admin policy", matrixDevID, "orgDeveloper", "AdminAccess", "orgAdmin", true},
		{"owner row, no policy", policyOwnerID, "orgOwner", "", "otherOrgMember", true},
		{"no row in the org, viewer policy", policyOtherOrgID, "otherOrgMember", "ViewerAccess", "orgViewer", false},
		{"no row in the org, developer policy", policyOtherOrgID, "otherOrgMember", "DeveloperAccess", "orgDeveloper", false},
		{"no row in the org, admin policy", policyOtherOrgID, "otherOrgMember", "AdminAccess", "orgAdmin", false},
		{"no row in the org, owner policy", policyOtherOrgID, "otherOrgMember", "OwnerAccess", "orgOwner", false},
	}
}

// membershipRoutes are the cells a person's role-free policy answer is held to: every route the role matrix
// asserts for the four org roles.
func orgRoleCells(t *testing.T, principals []principal) []matrixCell {
	t.Helper()
	var cells []matrixCell
	seen := map[string]bool{}
	for _, c := range matrixCells(t, principals) {
		switch principals[c.who].Name {
		case "orgViewer", "orgDeveloper", "orgAdmin", "orgOwner":
			if !seen[c.key.String()] {
				seen[c.key.String()] = true
				cells = append(cells, c)
			}
		}
	}
	return cells
}

func principalToken(t *testing.T, principals []principal, name string) string {
	t.Helper()
	return principalNamed(t, principals, name).token
}

// With FEATURE_IAMENFORCE on, a person is answered by what their policies allow and nothing else: a person whose
// role says yes and whose policy says no is refused, a person who holds a policy and no member row is let in, and
// each gets exactly the answer a person who really holds that role gets without the flag.
func TestIAMEnforcement_PoliciesAloneAnswerEveryRoute(t *testing.T) {
	silenceRecovererStacks(t)
	plain, plainPrincipals := policyRouter(t)
	cells := orgRoleCells(t, plainPrincipals)
	if len(cells) < 300 {
		t.Fatalf("only %d routes; the matrix did not load", len(cells))
	}
	want := map[string][2]string{}
	for _, tc := range policyOnlyCases() {
		for _, c := range cells {
			key := tc.answersLike + " " + c.key.String()
			if _, done := want[key]; !done {
				code, body := plain.request(c.key.Method, c.path, principalToken(t, plainPrincipals, tc.answersLike))
				want[key] = [2]string{fmt.Sprint(code), body}
			}
		}
	}
	for _, tc := range policyOnlyCases() {
		t.Run(tc.name, func(t *testing.T) {
			source := newPolicyOnlySource(map[string]string{tc.callerID: tc.managed})
			enforced, principals := policyOnlyMatrix(t, source, iamOn())
			for _, c := range cells {
				code, body := enforced.request(c.key.Method, c.path, principalToken(t, principals, tc.caller))
				expected := want[tc.answersLike+" "+c.key.String()]
				if c.answersDiffer(code, body, expected) {
					t.Errorf("%s as %s: %d %q; a person who holds %s gets %s %q", c.key, tc.name, code, body, tc.managed, expected[0], expected[1])
				}
			}
		})
	}
}

// With the flag off the attachments are not read and every answer is the role's, whatever they say.
func TestIAMEnforcement_FlagOffIgnoresAttachmentsAndAnswersTheRole(t *testing.T) {
	silenceRecovererStacks(t)
	plain, plainPrincipals := policyRouter(t)
	source := newPolicyOnlySource(map[string]string{policyOwnerID: "ViewerAccess", policyViewerID: "OwnerAccess", policyOtherOrgID: "OwnerAccess"})
	gated, principals := policyOnlyMatrix(t, source, iamOff())
	for _, c := range orgRoleCells(t, plainPrincipals) {
		for _, name := range []string{"orgViewer", "orgOwner", "otherOrgMember"} {
			wantCode, wantBody := plain.request(c.key.Method, c.path, principalToken(t, plainPrincipals, name))
			code, body := gated.request(c.key.Method, c.path, principalToken(t, principals, name))
			if code != wantCode || (!differsPerRouter[c.path] && stable(body) != stable(wantBody)) {
				t.Errorf("%s as %s: %d %q with the flag off, %d %q without the gate", c.key, name, code, body, wantCode, wantBody)
			}
		}
	}
	if reads := source.reads.Load(); reads != 0 {
		t.Errorf("the attachments were read %d times with the flag off", reads)
	}
}

// A store that cannot be read is a 503 for a person who holds a policy and no member row, never a 404 that says
// the project is not there and never an allow.
func TestIAMEnforcement_AnUnreadableStoreIs503ForAPolicyOnlyMember(t *testing.T) {
	silenceRecovererStacks(t)
	source := newPolicyOnlySource(map[string]string{policyOtherOrgID: "OwnerAccess"})
	enforced, principals := policyOnlyMatrix(t, source, iamOn())
	source.fail.Store(true)
	checked := 0
	for _, c := range orgRoleCells(t, principals) {
		if !c.isTenantCell() {
			continue
		}
		checked++
		if code, body := enforced.request(c.key.Method, c.path, principalToken(t, principals, "otherOrgMember")); code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d %q, want 503", c.key, code, body)
		}
	}
	if checked < 200 {
		t.Errorf("only %d tenant routes checked", checked)
	}
}

// isTenantCell is a route that names a project or org of a tenant and is answered to a signed-in person.
func (c matrixCell) isTenantCell() bool {
	tenant := c.row.Param == routepolicy.ParamProject || c.row.Param == routepolicy.ParamOrg
	_, known := knownEnforcedDifferences[c.key.String()]
	return tenant && !known && c.row.Auth == routepolicy.AuthSession && c.row.Permission == ""
}

// answersDiffer is whether two answers to a route differ in what they say: the words of a refusal are the gate's
// own while the flag is on, so only an answer the route itself gave is compared by its body.
func (c matrixCell) answersDiffer(code int, body string, want [2]string) bool {
	if _, known := knownEnforcedDifferences[c.key.String()]; known {
		return isAnswer(code)
	}
	if statefulRoutes[c.key.Pattern] {
		return false
	}
	if fmt.Sprint(code) != want[0] {
		return true
	}
	return c.isTenantCell() && isAnswer(code) && !differsPerRouter[c.path] && stable(withoutCounters(body)) != stable(withoutCounters(want[1]))
}

// statefulRoutes answer by what an earlier request left behind (a rate limit, a metrics history, a credential's
// generation), so two requests to the same route differ by the order of the run and not by who asked; the matrix
// holds them to the status of the first request in the run, which every other answer here would also have to be.
var statefulRoutes = map[string]bool{
	"/api/email/verify/resend":                                           true,
	"/api/email/reset/send":                                              true,
	"/api/provision/{projectId}/metrics/history":                         true,
	"/api/projects/{projectId}/internal-registry/pull-credential/rotate": true,
}

var counter = regexp.MustCompile(`"version":\d+`)

// withoutCounters masks the version counters a store bumps on every reseed, which two routers never agree on.
func withoutCounters(body string) string { return counter.ReplaceAllString(body, `"version":0`) }
