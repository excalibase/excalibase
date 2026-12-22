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
	if !strings.Contains(string(body), "deps.schemaHandler.SetPlatformExtensions(provSvc)") {
		t.Error("the schema handler is not given the platform's extension path")
	}
}
