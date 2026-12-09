package decision

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam"
)

type fakeSource struct {
	byOrg map[string][]iam.Attachment
	docs  map[string]string
	err   error
	reads []string
}

func (f *fakeSource) Attachments(_ context.Context, orgID, userID string) ([]iam.Attachment, error) {
	f.reads = append(f.reads, orgID+"/"+userID)
	return f.byOrg[orgID], f.err
}

func (f *fakeSource) PolicyDocument(_ context.Context, _, id string, _ int) ([]byte, error) {
	doc, found := f.docs[id]
	if !found {
		return nil, errors.New("no such policy")
	}
	return []byte(doc), nil
}

const denyDeploys = `{"version":1,"statements":[{"effect":"deny","actions":["app:Deploy"],"resources":["*"]}]}`

func memberOf(org, managed string) map[string][]iam.Attachment {
	return map[string][]iam.Attachment{org: {{Managed: managed, Scope: iam.ScopeAll}}}
}

func evaluate(t *testing.T, dir *fakeDirectory, source *fakeSource, caller Caller, method, path string) Decision {
	t.Helper()
	decider := &Decider{Directory: dir, Grants: source, Cache: iam.NewCache(0)}
	return decider.Decide(context.Background(), Request{Match: matchOf(t, method, path), Method: method, Caller: caller})
}

var (
	deployPath = "/api/projects/" + testProject + "/apps/app-1/deploys/d-1/redeploy"
	userCaller = Caller{UserID: "usr-1"}
)

func TestEvaluateAllowsAMemberWhosePoliciesAllow(t *testing.T) {
	source := &fakeSource{byOrg: memberOf(testOrg, "DeveloperAccess")}
	got := evaluate(t, newDirectory(), source, userCaller, http.MethodPost, deployPath)
	if !got.Allowed || got.Resource != "project/"+testProject+"/app/app-1" || got.Action != "app:Deploy" {
		t.Errorf("got %+v", got)
	}
}

func TestEvaluateRefusesAMemberWhosePoliciesDoNotAllow(t *testing.T) {
	source := &fakeSource{byOrg: memberOf(testOrg, "ViewerAccess")}
	got := evaluate(t, newDirectory(), source, userCaller, http.MethodPost, deployPath)
	if got.Allowed || got.Status != http.StatusForbidden || got.Reason != ReasonNoAllow {
		t.Errorf("got %+v", got)
	}
}

func TestEvaluateMakesAnOutsiderOfADifferentOrgsMember(t *testing.T) {
	dir := newDirectory()
	source := &fakeSource{byOrg: memberOf("org-b", "OwnerAccess")}
	got := evaluate(t, dir, source, userCaller, http.MethodGet, "/api/projects/"+testProject+"/services")
	if got.Allowed || got.Status != http.StatusNotFound || got.Reason != ReasonNotAMember {
		t.Errorf("got %+v", got)
	}
	if len(source.reads) != 1 || source.reads[0] != testOrg+"/usr-1" {
		t.Errorf("attachments were read for %v, want only the org the database says owns the project", source.reads)
	}
}

func TestEvaluateTakesTheOrgFromTheProjectNotFromTheCaller(t *testing.T) {
	source := &fakeSource{byOrg: memberOf(testOrg, "OwnerAccess")}
	got := evaluate(t, newDirectory(), source, userCaller, http.MethodGet, "/api/orgs/org-b/projects/"+testProject+"/members/")
	if got.Allowed || got.Status != http.StatusNotFound {
		t.Errorf("a project under another org's path was allowed: %+v", got)
	}
}

func TestDenyHoldsUnderEachIdSpelling(t *testing.T) {
	source := &fakeSource{
		byOrg: map[string][]iam.Attachment{testOrg: {
			{Managed: "OwnerAccess", Scope: iam.ScopeAll},
			{CustomID: "pol-nodeploy", Version: 1, Scope: iam.ScopeAll, DenyBearing: true},
		}},
		docs: map[string]string{"pol-nodeploy": `{"version":1,"statements":[{"effect":"deny","actions":["database:GetCredentials"],"resources":["project/` + testProject + `/database/proj-key0000001"]}]}`},
	}
	for _, id := range []string{"proj-key0000001", "db-public0001"} {
		got := evaluate(t, newDirectory(), source, userCaller, http.MethodGet, "/api/provision/"+id+"/credentials")
		if got.Allowed || got.Reason != ReasonExplicitDeny {
			t.Errorf("%s: got %+v", id, got)
		}
	}
	through := evaluate(t, newDirectory(), source, userCaller, http.MethodGet, "/api/provision/"+testProject+"/credentials")
	if !through.Allowed {
		t.Errorf("a deny on one database reached the whole project: %+v", through)
	}
}

func TestUnresolvableIdIsRefused(t *testing.T) {
	source := &fakeSource{byOrg: memberOf(testOrg, "OwnerAccess")}
	for _, path := range []string{"/api/projects/prj-qqqqqqqqqqqq/services", "/api/projects/prj-dddddddddddd/services", "/api/provision/db-nothere/credentials"} {
		got := evaluate(t, newDirectory(), source, userCaller, http.MethodGet, path)
		if got.Allowed || got.Status != http.StatusNotFound || got.Reason != ReasonUnresolved {
			t.Errorf("%s: %+v", path, got)
		}
	}
}

func TestAnUnavailableLookupIsADenyNeverAnAllow(t *testing.T) {
	dir := newDirectory()
	dir.failWith = errors.New("pool exhausted")
	got := evaluate(t, dir, &fakeSource{byOrg: memberOf(testOrg, "OwnerAccess")}, userCaller, http.MethodGet, "/api/projects/"+testProject+"/services")
	if got.Allowed || got.Status != http.StatusServiceUnavailable || got.Reason != ReasonLookupUnavailable {
		t.Errorf("got %+v", got)
	}
}

func TestAnUnreadableAttachmentIsADenyNeverASmallerList(t *testing.T) {
	for name, source := range map[string]*fakeSource{
		"read failed":    {err: errors.New("connection refused")},
		"unknown policy": {byOrg: memberOf(testOrg, "RootAccess")},
		"missing custom": {byOrg: map[string][]iam.Attachment{testOrg: {{Managed: "OwnerAccess", Scope: iam.ScopeAll}, {CustomID: "pol-gone", Version: 1, Scope: iam.ScopeAll}}}},
	} {
		got := evaluate(t, newDirectory(), source, userCaller, http.MethodGet, "/api/projects/"+testProject+"/services")
		if got.Allowed || got.Status != http.StatusServiceUnavailable || got.Reason != ReasonGrantsUnavailable {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestAProjectScopedMemberSeesAnotherProjectAsAnOutsiderWould(t *testing.T) {
	dir := newDirectory()
	moved := *dir.containers[testProject]
	moved.ID = "prj-cccccccccccc"
	dir.containers["prj-cccccccccccc"] = &moved
	source := &fakeSource{byOrg: map[string][]iam.Attachment{testOrg: {{Managed: "DeveloperAccess", Scope: iam.ProjectScope(testProject)}}}}

	own := evaluate(t, dir, source, userCaller, http.MethodPost, deployPath)
	other := evaluate(t, dir, source, userCaller, http.MethodGet, "/api/projects/prj-cccccccccccc/services")
	orgLevel := evaluate(t, dir, source, userCaller, http.MethodGet, "/api/orgs/"+testOrg+"/members/")
	if !own.Allowed {
		t.Errorf("own project: %+v", own)
	}
	if other.Allowed || other.Status != http.StatusNotFound {
		t.Errorf("another project of the same org: %+v", other)
	}
	if orgLevel.Allowed || orgLevel.Status != http.StatusForbidden {
		t.Errorf("an org-level read with nothing org-wide: %+v", orgLevel)
	}
}

func TestEvaluateReadsNothingForACallerWhoHoldsNoCredential(t *testing.T) {
	dir, source := newDirectory(), &fakeSource{byOrg: memberOf(testOrg, "OwnerAccess")}
	for name, caller := range map[string]Caller{
		"anonymous":  {Anonymous: true},
		"capability": {UserID: "svc-auth", Capabilities: []string{"vault:read"}, PlatformAdmin: true},
	} {
		evaluate(t, dir, source, caller, http.MethodGet, "/api/projects/"+testProject+"/services")
		if dir.lookups != 0 || len(source.reads) != 0 {
			t.Errorf("%s: %d lookups, %d attachment reads", name, dir.lookups, len(source.reads))
		}
	}
}

func TestEvaluateOfABodyOrgRowChecksTheNamedOrg(t *testing.T) {
	decide := func(role, bodyOrg string) Decision {
		decider := &Decider{Directory: newDirectory(), Grants: &fakeSource{byOrg: memberOf(testOrg, role)}, Cache: iam.NewCache(0)}
		return decider.Decide(context.Background(), Request{Match: matchOf(t, http.MethodPost, "/api/projects"), Method: http.MethodPost, Caller: userCaller, BodyOrgID: bodyOrg})
	}
	if got := decide("AdminAccess", testOrg); !got.Allowed || got.Action != "project:Create" || got.Resource != "org" {
		t.Errorf("admin: %+v", got)
	}
	if got := decide("DeveloperAccess", testOrg); got.Allowed || got.Status != http.StatusForbidden {
		t.Errorf("developer: %+v", got)
	}
	if got := decide("OwnerAccess", "org-b"); got.Allowed || got.Status != http.StatusNotFound {
		t.Errorf("an org the caller is not in: %+v", got)
	}
	if got := decide("OwnerAccess", "org-nope"); got.Allowed || got.Reason != ReasonUnresolved {
		t.Errorf("an org that does not exist: %+v", got)
	}
}
