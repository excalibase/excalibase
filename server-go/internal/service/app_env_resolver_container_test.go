package service

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

const secondHost = "proj-second1-postgres-rw.org1-proj-second1.svc.cluster.local"

// containerResolver resolves for apps of project A, whose second database has a login of its own.
func containerResolver(t *testing.T, on bool) *AppEnvResolver {
	t.Helper()
	resolver, _ := containerResolverWith(t, on)
	return resolver
}

func containerResolverWith(t *testing.T, on bool) (*AppEnvResolver, *appDatabasesFixture) {
	t.Helper()
	f := newAppDatabasesFixture(t)
	vault := newFakeVault()
	for id, host := range map[string]string{appDBFirst: resolverHost, appDBSecond: secondHost, appDBOther: "billing-host"} {
		vault.data[vaultCredentialPath(id, roleRuntime)] = map[string]string{
			"host": host, "port": "5432", "database": f.instances.Items[id].DatabaseName,
			"username": roleRuntime, "password": runtimePassword + id,
		}
	}
	resolver := NewAppEnvResolver(vault, f.instances)
	resolver.SetFeatures(features.NewStatic(features.AppRuntimeLogin))
	resolver.SetAppDatabases(f.finder(on))
	return resolver, f
}

func refTo(name string) apphost.ResolvedReference {
	ref := databaseRef("DATABASE_URL")
	ref.Target.SourceName = name
	return ref
}

func TestAppEnvResolverGivesASecondDatabaseItsOwnLoginInItsOwnNamespace(t *testing.T) {
	got, err := containerResolver(t, true).ResolveReference(appDBFirst, refTo(appDBOrders))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !strings.Contains(got, secondHost) || !strings.Contains(got, "/"+appDBOrders) || !strings.Contains(got, "proj-second1") {
		t.Errorf("the second database's own address and login were not given: %s", got)
	}
	if strings.Contains(got, resolverHost) || strings.Contains(got, runtimePassword+appDBFirst) {
		t.Errorf("the first database's login was given for the second: %s", got)
	}
}

func TestAppEnvResolverRefusesASecondDatabaseWhileTheFlagIsOff(t *testing.T) {
	if got, err := containerResolver(t, false).ResolveReference(appDBFirst, refTo(appDBOrders)); err == nil {
		t.Errorf("flag off: a second database was resolved: %s", got)
	}
}

func TestAppEnvResolverNeverResolvesAnotherProjectsDatabase(t *testing.T) {
	resolver := containerResolver(t, true)
	if got, err := resolver.ResolveReference(appDBFirst, refTo(appDBBilling)); err == nil {
		t.Errorf("project A's app was given project B's database: %s", got)
	}
	if got, err := resolver.ResolveReference(appDBOther, refTo(appDBOrders)); err == nil {
		t.Errorf("project B's app was given project A's second database: %s", got)
	}
}

func TestAppEnvResolverChecksTheSecondDatabasesOwnState(t *testing.T) {
	resolver, f := containerResolverWith(t, true)
	f.instances.Items[appDBSecond].Status = string(domain.StatusProvisioning)
	if got, err := resolver.ResolveReference(appDBFirst, refTo(appDBOrders)); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("a second database still being built must be refused, got %q (%v)", got, err)
	}
}

func TestAppEnvResolverRefusesTheFirstDatabasesNameOnceASecondSharesIt(t *testing.T) {
	resolver, f := containerResolverWith(t, true)
	f.addDatabase(t, f.containerA, "proj-third1", resolverDatabase, appDBOrg+"-proj-third1")
	if got, err := resolver.ResolveReference(appDBFirst, refTo(resolverDatabase)); err == nil {
		t.Errorf("a name the first database shares with another was resolved to %s", got)
	}
}
