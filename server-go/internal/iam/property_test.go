package iam

import (
	"math/rand"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

var (
	propActions   = []string{"app:Get", "app:Deploy", "app:Delete", "app:*", "site:Get", "site:*", "database:GetCredentials", "iam:ListMembers", "org:Get", "*"}
	propPatterns  = []string{"*", "org", "project/*", "project/prj-a", "project/prj-a/*", "project/prj-b/*", "project/prj-a/app/*", "project/prj-ab/*", "project/prj-a/app/x"}
	propResources = []string{"org", "project/prj-a", "project/prj-ab", "project/prj-b", "project/prj-a/app/x", "project/prj-a/app/y", "project/prj-b/site/s", "project/prj-ab/app/x"}
	propScopes    = []string{ScopeAll, ProjectScope("prj-a"), ProjectScope("prj-b"), ProjectScope("prj-ab")}
	propRequests  = []authz.Action{"app:Get", "app:Deploy", "app:Delete", "site:Get", "database:GetCredentials", "iam:ListMembers", "org:Get"}
)

func pick(random *rand.Rand, from []string, count int) []string {
	out := make([]string, count)
	for i := range out {
		out[i] = from[random.Intn(len(from))]
	}
	return out
}

func randomStatement(random *rand.Rand, effect Effect) Statement {
	return Statement{Effect: effect, Actions: pick(random, propActions, 1+random.Intn(3)), Resources: pick(random, propPatterns, 1+random.Intn(3))}
}

func randomStatements(random *rand.Rand) []Statement {
	out := make([]Statement, 1+random.Intn(4))
	for i := range out {
		effect := Allow
		if random.Intn(3) == 0 {
			effect = Deny
		}
		out[i] = randomStatement(random, effect)
	}
	return out
}

type spec struct {
	id         string
	statements []Statement
	scope      string
}

func build(t *testing.T, specs []spec) []Grant {
	t.Helper()
	grants := make([]Grant, len(specs))
	for i, one := range specs {
		policy, err := Compile(one.id, 1, Document{Version: 1, Statements: one.statements})
		if err != nil {
			t.Fatalf("compile %+v: %v", one, err)
		}
		grants[i] = Grant{Policy: policy, Scope: one.scope}
	}
	return grants
}

func randomSpecs(random *rand.Rand) []spec {
	specs := make([]spec, 1+random.Intn(4))
	for i := range specs {
		specs[i] = spec{id: "pol-" + string(rune('a'+i)), statements: randomStatements(random), scope: propScopes[random.Intn(len(propScopes))]}
	}
	return specs
}

func shuffled(random *rand.Rand, specs []spec) []spec {
	out := make([]spec, len(specs))
	for i, one := range specs {
		statements := append([]Statement(nil), one.statements...)
		random.Shuffle(len(statements), func(a, b int) { statements[a], statements[b] = statements[b], statements[a] })
		out[i] = spec{id: one.id, statements: statements, scope: one.scope}
	}
	random.Shuffle(len(out), func(a, b int) { out[a], out[b] = out[b], out[a] })
	return out
}

func TestAddingADenyNeverAllowsMore(t *testing.T) {
	random := rand.New(rand.NewSource(20261209))
	covered := 0
	for round := 0; round < 4000; round++ {
		specs := randomSpecs(random)
		extra := spec{id: "pol-z", statements: []Statement{randomStatement(random, Deny)}, scope: propScopes[random.Intn(len(propScopes))]}
		inside := specs[0]
		inside.statements = append(append([]Statement(nil), inside.statements...), randomStatement(random, Deny))
		before := build(t, specs)
		after := build(t, append(append([]spec(nil), specs...), extra))
		grown := build(t, append([]spec{inside}, specs[1:]...))
		covered += checkDenyRound(t, round, [3][]Grant{before, after, grown}, extra)
	}
	if covered < 2000 {
		t.Errorf("only %d random cases hit an added deny that covers the request; the inputs are too thin", covered)
	}
}

// checkDenyRound returns how many requests the added deny covered.
func checkDenyRound(t *testing.T, round int, grants [3][]Grant, extra spec) int {
	t.Helper()
	before, after, grown := grants[0], grants[1], grants[2]
	covered := 0
	for _, action := range propRequests {
		for _, resource := range propResources {
			if !allowed(before, action, resource) && (allowed(after, action, resource) || allowed(grown, action, resource)) {
				t.Fatalf("round %d: a deny turned %s on %s from denied to allowed", round, action, resource)
			}
			if oracleDenies(extra, action, resource) {
				covered++
				requireExplicitDeny(t, round, after, action, resource)
			}
		}
	}
	return covered
}

func requireExplicitDeny(t *testing.T, round int, grants []Grant, action authz.Action, resource string) {
	t.Helper()
	if got := Decide(grants, action, resource); got.Allowed || got.Outcome != OutcomeExplicitDeny {
		t.Fatalf("round %d: a deny that covers %s on %s did not decide it: %+v", round, action, resource, got)
	}
}

func TestAddingAnAllowNeverDeniesAnything(t *testing.T) {
	random := rand.New(rand.NewSource(7))
	for round := 0; round < 2000; round++ {
		specs := randomSpecs(random)
		extra := spec{id: "pol-z", statements: []Statement{randomStatement(random, Allow)}, scope: propScopes[random.Intn(len(propScopes))]}
		before, after := build(t, specs), build(t, append(append([]spec(nil), specs...), extra))
		for _, action := range propRequests {
			for _, resource := range propResources {
				if allowed(before, action, resource) && !allowed(after, action, resource) {
					t.Fatalf("round %d: an allow removed access to %s on %s: %+v", round, action, resource, specs)
				}
			}
		}
	}
}

func TestOrderOfPoliciesAndStatementsNeverChangesTheAnswer(t *testing.T) {
	random := rand.New(rand.NewSource(99))
	for round := 0; round < 4000; round++ {
		specs := randomSpecs(random)
		statementsOnly := make([]spec, len(specs))
		for i, one := range specs {
			statementsOnly[i] = shuffled(random, []spec{one})[0]
		}
		original, reordered, inPlace := build(t, specs), build(t, shuffled(random, specs)), build(t, statementsOnly)
		for _, action := range propRequests {
			for _, resource := range propResources {
				a, b, c := Decide(original, action, resource), Decide(reordered, action, resource), Decide(inPlace, action, resource)
				requireSameAnswer(t, round, a, b)
				requireSameAnswer(t, round, a, c)
			}
		}
	}
}

// Grant order may not change even which policy is named; statement order
// changes only the index within a policy.
func requireSameAnswer(t *testing.T, round int, a, b Decision) {
	t.Helper()
	if a.Allowed != b.Allowed || a.Outcome != b.Outcome || a.PolicyID != b.PolicyID || (a.Statement < 0) != (b.Statement < 0) {
		t.Fatalf("round %d: order changed the answer: %+v vs %+v", round, a, b)
	}
}
