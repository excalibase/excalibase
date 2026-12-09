package main

import (
	"context"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// policyRequestBody is what a request carries. The two routes that name their org in the body get one that
// names org A, as a client's would, so the handler reaches the check against it.
func policyRequestBody(method, path string) string {
	switch {
	case method == http.MethodPost && path == "/api/projects":
		return `{"orgId":"` + matrixOrgA + `","name":"shop"}`
	case method == http.MethodPost && path == "/api/provision/":
		return `{"projectName":"shop","orgId":"` + matrixOrgA + `","databaseType":"POSTGRESQL","postgresVersion":"17"}`
	}
	return `{"projectId":"` + matrixProjectA + `"}`
}

// matrixProvisioningHandler checks the caller against the org the body names, as production's handler does.
func matrixProvisioningHandler(instances *fakestore.Instances, platform *fakePlatform) *handler.ProvisioningHandler {
	h := handler.NewProvisioningHandler(service.NewProvisioningService(instances, provisioner.NewFactory(), k8s.NewMockClient()), platform.Orgs)
	h.SetDatabaseHomes(noDatabaseHomes{})
	return h
}

// noDatabaseHomes places no database in a container: the lists the policies filter come back empty, not refused.
type noDatabaseHomes struct{}

func (noDatabaseHomes) DatabaseHomes(context.Context) (map[string]storage.DatabaseHome, error) {
	return map[string]storage.DatabaseHome{}, nil
}
