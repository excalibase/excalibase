package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

var spellingsOfA = []string{matrixProjectA, worldPublicA, worldContainerA}

func (c markedCall) action() string { return string(c.row.Action) }

// every runs one check for each marked route that names a project.
func everyTenantRoute(t *testing.T, check func(t *testing.T, w *accountWorld, c markedCall)) {
	t.Helper()
	world := newAccountWorld(t)
	for _, c := range markedCalls(t) {
		if !c.tenant() {
			continue
		}
		t.Run(c.method+" "+c.pattern, func(t *testing.T) { check(t, world, c) })
	}
}

func TestMarkedRoutePassesWhenAPolicyAllowsItAndReachesTheHandler(t *testing.T) {
	everyTenantRoute(t, func(t *testing.T, w *accountWorld, c markedCall) {
		w.allowing(c.action())
		spelling := matrixProjectA
		if c.row.Action == "project:Get" {
			spelling = worldContainerA
		}
		code, body := w.call(c.method, c.names(spelling))
		if decided(code, body) {
			t.Fatalf("an allowing policy was refused: %d %s", code, strings.TrimSpace(body))
		}
		if person := w.personStatus(c, spelling); code != person {
			t.Errorf("the account got %d where a person on the route's rung gets %d", code, person)
		}
	})
}

// personStatus is what a person of the lowest rung the route names is answered on the same request.
func (w *accountWorld) personStatus(c markedCall, spelling string) int {
	who := "orgViewer"
	if c.row.MinRole == domain.OrgRoleDeveloper {
		who = "orgDeveloper"
	}
	code, _ := w.request(c.method, c.names(spelling), testutil.FixtureToken(who))
	return code
}

func TestMarkedRouteIsRefusedWithoutAnyPolicy(t *testing.T) {
	everyTenantRoute(t, func(t *testing.T, w *accountWorld, c markedCall) {
		w.platform.accounts.hold(matrixOrgA, serviceAccountID)
		for _, spelling := range spellingsOfA {
			code, body := w.call(c.method, c.names(spelling))
			if code != http.StatusNotFound || strings.TrimSpace(body) != bodyNoSuchProject {
				t.Errorf("%s: %d %s", spelling, code, strings.TrimSpace(body))
			}
		}
	})
}

// An account that still sees the project (project:Get allowed, not denied) is told 403: it knows the project exists.
func TestMarkedRouteIsRefusedByADenyThatMeetsAnAllow(t *testing.T) {
	everyTenantRoute(t, func(t *testing.T, w *accountWorld, c markedCall) {
		if c.row.Action == authz.ProjectGet {
			t.Skip("a deny on project:Get hides the project; the hidden case below covers it")
		}
		w.allowingButDenying(c.action(), string(authz.ProjectGet))
		code, body := w.call(c.method, c.names(matrixProjectA))
		if code != http.StatusForbidden || strings.TrimSpace(body) != bodyNotPermitted {
			t.Errorf("%d %s", code, strings.TrimSpace(body))
		}
	})
}

// With no project:Get left, the deny leaves the account nothing on the project: it is told what an id that is not
// there is told, so the refusal never confirms the project exists, and the allow never beats the deny.
func TestMarkedRouteRefusedByADenyOnAProjectTheAccountCannotSeeIsNotFound(t *testing.T) {
	everyTenantRoute(t, func(t *testing.T, w *accountWorld, c markedCall) {
		w.allowingButDenying(c.action())
		for _, spelling := range spellingsOfA {
			code, body := w.call(c.method, c.names(spelling))
			if code != http.StatusNotFound || strings.TrimSpace(body) != bodyNoSuchProject {
				t.Errorf("%s: %d %s", spelling, code, strings.TrimSpace(body))
			}
		}
	})
}

func TestMarkedRouteIsRefusedForAProjectOfAnotherOrgInEverySpelling(t *testing.T) {
	everyTenantRoute(t, func(t *testing.T, w *accountWorld, c markedCall) {
		w.allowing(c.action())
		for _, spelling := range []string{matrixProjectB, worldPublicB, worldContainerB} {
			code, body := w.call(c.method, strings.ReplaceAll(c.path, matrixProjectA, spelling))
			if code != http.StatusNotFound || strings.TrimSpace(body) != bodyNoSuchProject {
				t.Errorf("%s: %d %s", spelling, code, strings.TrimSpace(body))
			}
		}
	})
}

func TestMarkedRouteIsRefusedForAnotherProjectOfTheSameOrgInEverySpelling(t *testing.T) {
	everyTenantRoute(t, func(t *testing.T, w *accountWorld, c markedCall) {
		w.allowing(c.action())
		for _, spelling := range []string{worldProjectC, worldPublicC, worldContainerC} {
			code, body := w.call(c.method, strings.ReplaceAll(c.path, matrixProjectA, spelling))
			if !decided(code, body) || code == http.StatusUnauthorized {
				t.Errorf("%s: %d %s", spelling, code, strings.TrimSpace(body))
			}
		}
	})
}

func TestMarkedRouteIsRefusedForTheSpellingsOfAnIdThatDoNotResolve(t *testing.T) {
	everyTenantRoute(t, func(t *testing.T, w *accountWorld, c markedCall) {
		w.allowing(c.action())
		for _, spelling := range []string{"proj-nothere", "db-nothere0000", "prj-qqqqqqqqqqqq", "PROJ-A", matrixProjectA + "%2F..", matrixProjectA + "%00"} {
			code, body := w.call(c.method, strings.ReplaceAll(c.path, matrixProjectA, spelling))
			if code < 400 || (code >= 500 && code != http.StatusServiceUnavailable) {
				t.Errorf("%s: %d %s", spelling, code, strings.TrimSpace(body))
			}
			if code >= 200 && code < 300 {
				t.Errorf("%s: was served", spelling)
			}
		}
	})
}

func TestMarkedRouteIsRefusedTheMomentItsAccountIsDisabled(t *testing.T) {
	everyTenantRoute(t, func(t *testing.T, w *accountWorld, c markedCall) {
		w.allowing(c.action())
		defer w.platform.accounts.disable(matrixOrgA, serviceAccountID, false)
		if code, body := w.call(c.method, c.names(matrixProjectA)); decided(code, body) {
			t.Fatalf("before it was disabled: %d %s", code, strings.TrimSpace(body))
		}
		w.platform.accounts.disable(matrixOrgA, serviceAccountID, true)
		if code, body := w.call(c.method, c.names(matrixProjectA)); code != http.StatusNotFound || strings.TrimSpace(body) != bodyNoSuchProject {
			t.Errorf("a disabled account whose key was still read: %d %s", code, strings.TrimSpace(body))
		}
		w.disableKey(true)
		defer w.disableKey(false)
		if code, _ := w.call(c.method, c.names(matrixProjectA)); code != http.StatusUnauthorized {
			t.Errorf("a disabled account's key: %d", code)
		}
	})
}

func TestRoutesWithNoTenantAnswerAnAccountWithoutAPolicy(t *testing.T) {
	world := newAccountWorld(t)
	for _, c := range markedCalls(t) {
		if c.tenant() {
			continue
		}
		code, body := world.call(c.method, c.path)
		if code != http.StatusOK {
			t.Errorf("%s %s: %d %s", c.method, c.pattern, code, strings.TrimSpace(body))
		}
	}
}

func (w *accountWorld) disableKey(off bool) {
	w.platform.accounts.keyDisabled = off
	w.platform.serviceKeys[serviceAccountKeyOf.KeyID].AccountDisabled = off
}

func TestEveryRowThatDoesNotSayYesRefusesAnAccountWhateverItsPolicyHolds(t *testing.T) {
	world := newAccountWorld(t)
	world.holds("OwnerAccess")
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	for key, row := range index {
		if row.ServiceAccount || row.Auth == routepolicy.AuthPublic || key.Method == http.MethodOptions {
			continue
		}
		code, body := world.call(key.Method, concreteRequestPath(key.Pattern))
		if !isServiceAccountRefusal(code, body) {
			t.Errorf("%s: %d %s", key, code, strings.TrimSpace(body))
		}
	}
}

// guardOf is the org guard of a world where org A's owner is, or is not, abuse-suspended.
func guardOf(suspended bool) func(*handlerDeps) {
	return func(deps *handlerDeps) {
		instances := fakestore.NewInstances()
		instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
		deps.orgGuard = orgguard.New(instances, func(context.Context) (map[string]bool, error) {
			if suspended {
				return map[string]bool{matrixOrgA: true}, nil
			}
			return map[string]bool{}, nil
		})
	}
}

// An allow from a policy is not a way round the suspension of the org's owner: every write of the set is
// refused as it is for a person, and a read is not.
func TestMarkedWriteStillMeetsTheSuspensionOfItsOrgOwner(t *testing.T) {
	suspended, standing := newAccountWorldWith(t, guardOf(true)), newAccountWorldWith(t, guardOf(false))
	for _, c := range markedCalls(t) {
		if !c.tenant() {
			continue
		}
		t.Run(c.method+" "+c.pattern, func(t *testing.T) {
			suspended.allowing(c.action())
			standing.allowing(c.action())
			code, body := suspended.call(c.method, c.names(matrixProjectA))
			refused := code == http.StatusForbidden && strings.Contains(body, orgguard.Message)
			if refused != (c.method != http.MethodGet) {
				t.Errorf("suspended: %d %s (a write is refused, a read is not)", code, strings.TrimSpace(body))
			}
			if _, body := standing.call(c.method, c.names(matrixProjectA)); strings.Contains(body, orgguard.Message) {
				t.Errorf("an org in good standing was refused: %s", strings.TrimSpace(body))
			}
		})
	}
}
