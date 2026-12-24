package main

import (
	"encoding/json"
	"net/http"
	"sort"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// admitted is a person the table lets in on a route that names a tenant: the cells where the decision reads the
// database, so an outage in it has to show.
func admitted(c matrixCell, p principal) bool {
	row := c.row
	tenant := row.Param == routepolicy.ParamProject || row.Param == routepolicy.ParamOrg
	_, known := knownEnforcedDifferences[c.key.String()]
	return !known && tenant && row.Auth == routepolicy.AuthSession && row.Permission == "" && len(p.Capabilities) == 0 &&
		!p.SiteDeployToken && !p.MetricsKey && routepolicy.Expect(row, c.key.Method, p.Principal) == routepolicy.Allow
}

func countAdmitted(t *testing.T, harness *policyHarness, principals []principal, want int) int {
	t.Helper()
	checked := 0
	for _, c := range matrixCells(t, principals) {
		if !admitted(c, principals[c.who]) {
			continue
		}
		checked++
		if code, body := harness.request(c.key.Method, c.path, principals[c.who].token); code != want {
			t.Errorf("%s: %d %q, want %d", c.name(principals), code, body, want)
		}
	}
	return checked
}

// A store that cannot answer is a 503 on every tenant route the table lets a person in on, never an allow:
// not when the attachments cannot be read, and not when the org that owns the resource cannot.
func TestIAMEnforcement_AStoreOutageIsA503NeverAnAllow(t *testing.T) {
	t.Parallel()
	silenceRecovererStacks(t)
	for name, break_ := range map[string]func(*enforceSource){
		"attachments": func(s *enforceSource) { s.failGrants.Store(true) },
		"directory":   func(s *enforceSource) { s.failDirectory.Store(true) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := newEnforceSource()
			harness, principals, _ := enforcedMatrix(t, source)
			break_(source)
			checked := countAdmitted(t, harness, principals, http.StatusServiceUnavailable)
			t.Logf("cells checked: %d with %s down", checked, name)
			if checked < 200 {
				t.Errorf("only %d cells checked", checked)
			}
		})
	}
}

// answeredProjectRead is a read of one project that the org's developer is answered 200 on without the gate,
// and the action of its row.
func answeredProjectRead(t *testing.T, plain *policyHarness, plainPrincipals []principal) (pickedRow, authz.Action) {
	t.Helper()
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]routepolicy.Key, 0, len(index))
	for key := range index {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	dev := principalNamed(t, plainPrincipals, "orgDeveloper")
	for _, key := range keys {
		row := index[key]
		if key.Method != http.MethodGet || row.Param != routepolicy.ParamProject || row.Action == "" || row.Permission != "" {
			continue
		}
		path := concreteRequestPath(key.Pattern)
		if code, _ := plain.request(key.Method, path, dev.token); code == http.StatusOK {
			return pickedRow{key: key, path: path}, row.Action
		}
	}
	t.Fatal("no read of a project answers 200 for the developer")
	return pickedRow{}, ""
}

func enforceDenyDocument(t *testing.T, action authz.Action, resource string) []byte {
	t.Helper()
	encoded, err := iam.Document{Version: iam.DocumentVersion, Statements: []iam.Statement{
		{Effect: iam.Deny, Actions: []string{string(action)}, Resources: []string{resource}},
	}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// A deny on one action of one project wins over the org-wide allow of the caller's role: the developer is
// refused that one read there and still answered as today everywhere else.
func TestIAMEnforcement_ADenyWinsOverAnOrgWideAllow(t *testing.T) {
	silenceRecovererStacks(t)
	plain, plainPrincipals := policyRouter(t)
	read, action := answeredProjectRead(t, plain, plainPrincipals)
	source := newEnforceSource()
	source.extra = func(orgID, userID string) []iam.Attachment {
		if orgID != matrixOrgA || userID != matrixDevID {
			return nil
		}
		return []iam.Attachment{{CustomID: "no-project-read", Version: 1, DenyBearing: true, Scope: iam.ScopeAll}}
	}
	source.documents = map[string][]byte{"no-project-read": enforceDenyDocument(t, action, "project/"+matrixContainerA+"/*")}
	enforced, principals, _ := enforcedMatrix(t, source)
	for who, p := range principals {
		plainCode, _ := plain.request(read.key.Method, read.path, plainPrincipals[who].token)
		code, _ := enforced.request(read.key.Method, read.path, p.token)
		switch {
		case p.Name == "orgDeveloper" && code != http.StatusForbidden:
			t.Errorf("the developer with a deny on %s still got %d (%d without the deny)", action, code, plainCode)
		case p.Name != "orgDeveloper" && code != plainCode:
			t.Errorf("%s as %s: %d, %d without the deny", read.key, p.Name, code, plainCode)
		}
	}
	if code, _ := enforced.request(read.key.Method, read.path, principalNamed(t, principals, "orgAdmin").token); code != http.StatusOK {
		t.Errorf("a deny held by the developer refused the admin: %d", code)
	}
}

type pickedRow struct {
	key  routepolicy.Key
	path string
}

// A policy never widens a credential's own limits: with an allow on every action and resource attached to every
// member, a narrowed credential (a read-only token, one bound to another project, a legacy token) is answered
// nowhere the gates refuse it without the gate (a write, another project, a session-only route, a secret). What
// the policies grant a person beyond their role is the person's, and a row only an owner holds is the one place
// an allow-everything policy rightly widens an admin's credential, so those cells are left out.
func TestIAMEnforcement_AnAllowEverythingPolicyWidensNothing(t *testing.T) {
	t.Parallel()
	silenceRecovererStacks(t)
	plain, plainPrincipals := policyRouter(t)
	encoded, err := iam.Document{Version: iam.DocumentVersion, Statements: []iam.Statement{
		{Effect: iam.Allow, Actions: []string{"*"}, Resources: []string{"*"}},
	}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	// Which routes only an owner holds is the same for every caller, so each is asked once.
	ownerHeld := map[string]bool{}
	narrowedCells := map[string][]matrixCell{}
	for _, c := range matrixCells(t, plainPrincipals) {
		if p := plainPrincipals[c.who]; !p.ReadOnly && !p.Restricted && !p.NonSession {
			continue
		}
		if _, asked := ownerHeld[c.key.String()]; !asked {
			ownerHeld[c.key.String()] = ownerOnly(t, plain, plainPrincipals, c)
		}
		if !ownerHeld[c.key.String()] {
			narrowedCells[plainPrincipals[c.who].Name] = append(narrowedCells[plainPrincipals[c.who].Name], c)
		}
	}
	var compared, narrowed atomic.Int64
	t.Run("callers", func(t *testing.T) {
		for name, cells := range narrowedCells {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				plain, plainPrincipals := policyRouter(t)
				source := newEnforceSource()
				source.extra = func(string, string) []iam.Attachment {
					return []iam.Attachment{{CustomID: "everything", Version: 1, Scope: iam.ScopeAll}}
				}
				source.documents = map[string][]byte{"everything": encoded}
				enforced, principals, _ := enforcedMatrix(t, source)
				for _, c := range cells {
					plainCode, _ := plain.request(c.key.Method, c.path, plainPrincipals[c.who].token)
					code, body := enforced.request(c.key.Method, c.path, principals[c.who].token)
					compared.Add(1)
					if !isAnswer(plainCode) && isAnswer(code) {
						t.Errorf("%s: refused %d without the gate, %d %q with an allow-everything policy", c.name(principals), plainCode, code, body)
					}
					if !isAnswer(plainCode) {
						narrowed.Add(1)
					}
				}
			})
		}
	})
	t.Logf("cells checked: %d compared, %d of them refusals", compared.Load(), narrowed.Load())
	if narrowed.Load() < 300 {
		t.Errorf("only %d refusals of narrowed credentials were checked", narrowed.Load())
	}
}

// ownerOnly is a cell the org's owner is answered on and its admin is not: a role rung no narrowing explains.
func ownerOnly(t *testing.T, plain *policyHarness, principals []principal, c matrixCell) bool {
	t.Helper()
	owner, _ := plain.request(c.key.Method, c.path, principalNamed(t, principals, "orgOwner").token)
	admin, _ := plain.request(c.key.Method, c.path, principalNamed(t, principals, "orgAdmin").token)
	return isAnswer(owner) && !isAnswer(admin)
}

// A path with no row is refused as one that does not exist, whatever it is written like: a path the router and
// the table would read differently matches no row either. The sink shows the gate refused it, so no handler ran.
func TestIAMEnforcement_NoRowPathsAreNotFound(t *testing.T) {
	silenceRecovererStacks(t)
	harness, principals, sink := enforcedMatrix(t, newEnforceSource())
	dev := principalNamed(t, principals, "orgDeveloper").token
	for name, path := range map[string]string{
		"no row":                        "/api/no-such-route",
		"no containers list":            "/api/projects/" + matrixContainerA + "/containers",
		"no per-app metrics":            "/api/projects/" + matrixContainerA + "/apps/x/metrics",
		"no row, a project of nobody's": "/api/projects/proj-nobody/containers",
		"escaped slash":                 "/api/provision/proj-a%2Fx/status",
		"dot segments":                  "/api/provision/proj-a/../proj-b/status",
		"escaped dot-dot":               "/api/provision/proj-a/%2e%2e/status",
	} {
		if code, body := harness.request(http.MethodGet, path, dev); code != http.StatusNotFound {
			t.Errorf("%s: %d %q, want 404", name, code, body)
		}
		if outcomes := sink.take(); len(outcomes) != 1 || outcomes[0].Verdict != enforce.Refused {
			t.Errorf("%s: outcomes %+v", name, outcomes)
		}
	}
}

// The refusal is a plain JSON body that names nothing of the request.
func TestIAMEnforcement_RefusalBodiesNameNothing(t *testing.T) {
	silenceRecovererStacks(t)
	harness, principals, _ := enforcedMatrix(t, newEnforceSource())
	code, body := harness.request(http.MethodGet, "/api/no-such-route", principalNamed(t, principals, "orgDeveloper").token)
	var parsed map[string]string
	if err := json.Unmarshal([]byte(body), &parsed); err != nil || code != http.StatusNotFound || parsed["error"] != "not found" || len(parsed) != 1 {
		t.Errorf("%d %q", code, body)
	}
}

// A custom deny of project:UpdateSharedVariables refuses a Developer's write to the shared variables of that
// project, whatever the role allows, and leaves an admin through to the same route.
func TestIAMEnforcement_ADenyOfUpdateSharedVariablesRefusesADeveloper(t *testing.T) {
	silenceRecovererStacks(t)
	source := newEnforceSource()
	source.extra = func(orgID, userID string) []iam.Attachment {
		if orgID != matrixOrgA || userID != matrixDevID {
			return nil
		}
		return []iam.Attachment{{CustomID: "no-shared-writes", Version: 1, DenyBearing: true, Scope: iam.ScopeAll}}
	}
	source.documents = map[string][]byte{"no-shared-writes": enforceDenyDocument(t, authz.ProjectUpdateSharedVariables, "project/"+matrixContainerA+"/*")}
	enforced, principals, _ := enforcedMatrix(t, source)
	path := concreteRequestPath("/api/projects/{projectId}/shared-variables/{name}")
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if code, body := enforced.request(method, path, principalNamed(t, principals, "orgDeveloper").token); code != http.StatusForbidden {
			t.Errorf("%s as the denied developer: %d %q, want 403", method, code, body)
		}
		if code, _ := enforced.request(method, path, principalNamed(t, principals, "orgAdmin").token); code == http.StatusForbidden {
			t.Errorf("%s as the admin: a deny held by the developer refused them", method)
		}
	}
}
