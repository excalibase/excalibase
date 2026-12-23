package main

import (
	"strings"
	"testing"
)

// EXC-431: every other holder of a tenant connection is a deletion observer;
// this one was not, and a queried project then took 301s to delete and failed.
func TestSchemaHandlerIsRegisteredAsADeletionObserver(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatalf("read the wiring source: %v", err)
	}
	if !strings.Contains(string(body), "provSvc.AddDeletionObserver(deps.schemaHandler)") {
		t.Error("a deleted project keeps the schema handler's cached connection, " +
			"which stops its database shutting down")
	}
}

// A database replaced in place is a new server; every pool must drop its old
// connections (EXC-568).
func TestPoolsAreToldOfAnInPlaceRestore(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatalf("read the wiring source: %v", err)
	}
	if !strings.Contains(string(body), "wireInPlaceRestore(deps.backupHandler.Service(), provSvc, store, vc, retryEscalator, projectDB, deps.schemaHandler)") {
		t.Error("in-place restore is not wired, or its pools are not observers")
	}
}

// A paused project's database is down; the schema browser's pool must hear it.
func TestSchemaHandlerIsRegisteredAsAPauseObserver(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatalf("read the wiring source: %v", err)
	}
	if !strings.Contains(string(body), "pauseSvc.AddStatusObserver(deps.schemaHandler)") {
		t.Error("a paused project keeps the schema browser's pool open against a stopped database")
	}
}
