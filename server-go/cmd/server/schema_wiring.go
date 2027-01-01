package main

import (
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// wireSchemaHandler connects the schema browser to provisioning: its pools
// close on a password rotation, and vector and postgis are installed there
// (EXC-1083). A migration ends after its answer or on another replica, so it
// tells the engine itself, the way an import does (EXC-1612).
func wireSchemaHandler(provSvc *service.ProvisioningService, schemaHandler *handler.SchemaHandler, migrations *service.MigrationService) {
	provSvc.AddCredentialObserver(schemaHandler)
	schemaHandler.SetPlatformExtensions(provSvc)
	migrations.SetSchemaAnnouncer(schemaHandler.AnnounceImported)
}
