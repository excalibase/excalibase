package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1317: a page read during the add tells a database on its way from a
// project that has none by three fields: noDatabase, PROVISIONING and a named
// engine. A project still being created without a database names no engine.
func TestAProjectAddingADatabaseNamesItsEngineAndOneWithoutDoesNot(t *testing.T) {
	documentDB := addPostgres()
	documentDB.DocumentDB = true
	for name, req := range map[string]domain.ProvisioningRequest{
		"postgres":   addPostgres(),
		"mysql":      {DBType: domain.MySQL},
		"documentdb": documentDB,
	} {
		t.Run(name, func(t *testing.T) {
			svc, store, _ := setupMySQLTest(t)
			svc.SetDocumentDBEnabled(true)
			created := createWithoutDatabase(t, svc)
			if row, _ := store.FindByProjectID(created.ProjectID); row.DBType != "" {
				t.Fatalf("a project without a database names the engine %q", row.DBType)
			}
			backgroundAdds(svc)

			if _, err := svc.AddDatabaseInBackground(context.Background(), created.ProjectID, req); err != nil {
				t.Fatalf("add: %v", err)
			}

			row, _ := store.FindByProjectID(created.ProjectID)
			if !row.NoDatabase || row.Status != string(domain.StatusProvisioning) || row.DBType != req.DBType {
				t.Fatalf("during the add: noDatabase=%t status=%s engine=%q", row.NoDatabase, row.Status, row.DBType)
			}
		})
	}
}
