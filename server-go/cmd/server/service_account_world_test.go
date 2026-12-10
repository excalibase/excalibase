package main

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	worldContainerA = "prj-aaaaaaaaaaaa"
	worldContainerB = "prj-bbbbbbbbbbbb"
	worldContainerC = "prj-cccccccccccc"
	worldPublicA    = "db-aaaaaaaaaa"
	worldPublicB    = "db-bbbbbbbbbb"
	worldPublicC    = "db-cccccccccc"
	worldProjectC   = "proj-c"
)

// emptyTiers is a tier store that holds no row.
type emptyTiers struct{ storage.TierConfigStore }

func (emptyTiers) ListTierConfigs(context.Context) (map[domain.TierType]config.TierConfig, error) {
	return map[domain.TierType]config.TierConfig{}, nil
}

// accountWorld is the real router over fake stores with two orgs, each holding one project container with one
// database, and a service account of org A whose key is registered.
type accountWorld struct {
	*policyHarness
	key string
	// version is the version of the next policy document: an edited policy gets a new one, so the decider's
	// cache of compiled documents never answers for an older text.
	version int
}

func newAccountWorld(t *testing.T) *accountWorld {
	t.Helper()
	return newAccountWorldWith(t, func(*handlerDeps) {})
}

// newAccountWorldWith is newAccountWorld with the handler dependencies changed before the router is built.
func newAccountWorldWith(t *testing.T, tweak func(*handlerDeps)) *accountWorld {
	t.Helper()
	harness, _ := policyRouterTweaked(t, func(*domain.DatabaseInstance) {}, func(deps *handlerDeps) {
		seedAccountContainers(t, deps.containerFinder.(*fakestore.Projects))
		deps.pgCatalogHandler = handler.NewPostgresCatalogHandler(false)
		deps.tierHandler = handler.NewTierHandler(emptyTiers{})
		tweak(deps)
	})
	for spelling, key := range map[string]string{
		matrixProjectA: matrixProjectA, worldPublicA: matrixProjectA, matrixProjectB: matrixProjectB, worldPublicB: matrixProjectB,
		worldProjectC: worldProjectC, worldPublicC: worldProjectC,
	} {
		harness.platform.accounts.alias(spelling, key)
	}
	serviceAccountPrincipal(harness.platform)
	return &accountWorld{policyHarness: harness, key: serviceAccountKeyOf.Raw}
}

func seedAccountContainers(t *testing.T, projects *fakestore.Projects) {
	t.Helper()
	err := projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		for _, held := range []struct{ container, org, database string }{
			{worldContainerA, matrixOrgA, matrixProjectA}, {worldContainerB, matrixOrgB, matrixProjectB},
			{worldContainerC, matrixOrgA, worldProjectC},
		} {
			if err := w.CreateProject(context.Background(), &domain.Project{ID: held.container, OrgID: held.org, Name: held.container}); err != nil {
				return err
			}
			if err := w.InsertDatabase(context.Background(), &domain.DatabaseInstance{ProjectID: held.database, OrgID: held.org}, held.container); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// holds gives the account the managed policies; each applies org-wide.
func (w *accountWorld) holds(managed ...string) {
	var attachments []iam.Attachment
	for _, name := range managed {
		attachments = append(attachments, iam.Attachment{Managed: name, Scope: iam.ScopeAll})
	}
	w.platform.accounts.hold(matrixOrgA, serviceAccountID, attachments...)
}

func (w *accountWorld) call(method, path string) (int, string) {
	return w.request(method, path, w.key)
}

// markedCall is one marked route as the request that reaches it.
type markedCall struct {
	method, pattern, path string
	row                   routepolicy.Row
}

func (c markedCall) names(spelling string) string {
	return strings.ReplaceAll(c.path, matrixProjectA, spelling)
}

// tenant is whether the route names a project.
func (c markedCall) tenant() bool { return c.row.Param == routepolicy.ParamProject }

func markedCalls(t *testing.T) []markedCall {
	t.Helper()
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	var calls []markedCall
	for key, row := range index {
		if row.ServiceAccount {
			calls = append(calls, markedCall{method: key.Method, pattern: key.Pattern, path: concretePath2(key.Pattern), row: row})
		}
	}
	sort.Slice(calls, func(i, j int) bool { return calls[i].pattern+calls[i].method < calls[j].pattern+calls[j].method })
	if len(calls) == 0 {
		t.Fatal("no route says a service account may call it")
	}
	return calls
}

func concretePath2(pattern string) string { return concreteRequestPath(pattern) }

// allowDocument allows exactly one action on the project A container and everything in it.
func allowDocument(actions ...string) string {
	return `{"version":1,"statements":[{"effect":"allow","actions":["` + strings.Join(actions, `","`) + `"],"resources":["project/` + worldContainerA + `","project/` + worldContainerA + `/*"]}]}`
}

func denyDocument(action string) string {
	return `{"version":1,"statements":[{"effect":"deny","actions":["` + action + `"],"resources":["*"]}]}`
}

// allowing gives the account a custom policy that allows only what the route asks for.
func (w *accountWorld) allowing(action string) {
	w.version++
	id := "pol-allow-" + strconv.Itoa(w.version)
	w.platform.accounts.document(id, allowDocument(action))
	w.platform.accounts.hold(matrixOrgA, serviceAccountID, iam.Attachment{CustomID: id, Version: 1, Scope: iam.ScopeAll})
}

// allowingButDenying allows the route's action and the extra ones on project A, and denies the route's action everywhere.
func (w *accountWorld) allowingButDenying(action string, extra ...string) {
	w.version++
	allow, deny := "pol-allow-"+strconv.Itoa(w.version), "pol-deny-"+strconv.Itoa(w.version)
	w.platform.accounts.document(allow, allowDocument(append([]string{action}, extra...)...))
	w.platform.accounts.document(deny, denyDocument(action))
	w.platform.accounts.hold(matrixOrgA, serviceAccountID,
		iam.Attachment{CustomID: allow, Version: 1, Scope: iam.ScopeAll},
		iam.Attachment{CustomID: deny, Version: 1, Scope: iam.ScopeAll, DenyBearing: true})
}

const (
	bodyNoSuchProject = `{"error":"project not found"}`
	bodyNotPermitted  = `{"error":"insufficient permissions"}`
)

// decided is whether the answer is the policy decision's refusal rather than a handler's.
func decided(code int, body string) bool {
	body = strings.TrimSpace(body)
	return (code == http.StatusNotFound && body == bodyNoSuchProject) || (code == http.StatusForbidden && body == bodyNotPermitted) || code == http.StatusUnauthorized
}
