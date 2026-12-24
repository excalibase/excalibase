package engineproxy

import "testing"

const (
	databaseContainer = "excalibase-p1-postgres"
	databaseName      = databaseContainer + "." + AppServiceDomain
)

// databaseRig is rejoinRig with a managed database, another one, and a container the platform does not manage.
func databaseRig(t *testing.T) (*restartEngine, *Handler) {
	t.Helper()
	engine, handler := rejoinRig(t, egressNet)
	for _, name := range []string{databaseContainer, "excalibase-p2-postgres"} {
		engine.containers[name] = &restartContainer{labels: map[string]string{ManagedLabel: "true"}, mode: "excalibase-platform", status: "running"}
	}
	engine.containers["excalibase-stranger"] = &restartContainer{labels: map[string]string{}, mode: egressNet, status: "running"}
	return engine, handler
}

// A database answers to its own name under the service domain, so apps that search it find the database
// (EXC-1224).
func TestADatabaseJoinsAProjectNetworkUnderItsOwnName(t *testing.T) {
	_, handler := databaseRig(t)
	for shape, endpoint := range map[string]map[string]any{"plain": dockerEndpoint(databaseName), "full": podmanEndpoint(databaseName)} {
		if err := connect(t, handler, egressNet, member(databaseContainer, endpoint)); err != nil {
			t.Errorf("%s: %v", shape, err)
		}
	}
}

// No container answers to another's name: not an app, not another database, not beside a second alias or a
// fixed address, and nothing unmanaged.
func TestNoContainerTakesAnotherDatabasesName(t *testing.T) {
	builds := "excalibase-proj-" + BuildEgressNetwork
	for label, c := range map[string]struct {
		network string
		body    map[string]any
	}{
		"an app":                  {egressNet, member("app", dockerEndpoint(databaseName))},
		"another database":        {egressNet, member("excalibase-p2-postgres", dockerEndpoint(databaseName))},
		"an unmanaged container":  {egressNet, member("excalibase-stranger", dockerEndpoint("excalibase-stranger."+AppServiceDomain))},
		"a second alias":          {egressNet, member(databaseContainer, dockerEndpoint(databaseName, webService))},
		"the bare name":           {egressNet, member(databaseContainer, dockerEndpoint(databaseContainer))},
		"a fixed address":         {egressNet, member(databaseContainer, map[string]any{"Aliases": []string{databaseName}, "IPAMConfig": map[string]any{"IPv4Address": "10.0.0.2"}})},
		"a container that is not": {egressNet, member("excalibase-gone", dockerEndpoint("excalibase-gone."+AppServiceDomain))},
		"the builds' network":     {builds, member(databaseContainer, dockerEndpoint(databaseName))},
		"not a project network":   {"bridge", member(databaseContainer, dockerEndpoint(databaseName))},
	} {
		_, handler := databaseRig(t)
		if err := connect(t, handler, c.network, c.body); err == nil {
			t.Errorf("%s: admitted", label)
		}
	}
}
