package main

import (
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// wireSchemaHandler connects the schema browser to provisioning: its pools
// close on a password rotation, and vector and postgis are installed there
// (EXC-1083).
func wireSchemaHandler(provSvc *service.ProvisioningService, schemaHandler *handler.SchemaHandler) {
	provSvc.AddCredentialObserver(schemaHandler)
	schemaHandler.SetPlatformExtensions(provSvc)
}
