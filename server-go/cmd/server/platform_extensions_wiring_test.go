package main

import (
	"os"
	"strings"
	"testing"
)

// EXC-1083: without this line vector and postgis are never offered.
func TestTheSchemaBrowserInstallsExtensionsThroughProvisioning(t *testing.T) {
	body, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "wireSchemaHandler(provSvc, deps.schemaHandler, deps.migrationSvc)") {
		t.Error("the schema handler is not given the platform's extension path")
	}
}
