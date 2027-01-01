package main

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestAppsGetTheAuthorityOfTheirDatabasesWhereThereIsACluster(t *testing.T) {
	const project = "proj-trust1"
	store := fakestore.NewInstances()
	store.Items[project] = &domain.DatabaseInstance{ProjectID: project, Namespace: "org1-" + project, DatabaseName: "app",
		Status: string(domain.StatusActive), DBType: domain.PostgreSQL, SSLMode: "require", Infra: domain.NewInfraNames(project)}
	for name, c := range map[string]struct {
		kube k8s.KubeClient
		want bool
	}{"a cluster": {k8s.NewMockClient(), true}, "no cluster": {nil, false}} {
		resolver, _ := newAppEnvResolver(config.AppConfig{}, nil, store, c.kube)
		got, err := resolver.DatabaseCAs(project, []string{""})
		if err != nil || strings.Contains(string(got), "BEGIN CERTIFICATE") != c.want {
			t.Errorf("%s: %q (%v), want an authority: %v", name, got, err, c.want)
		}
	}
}
