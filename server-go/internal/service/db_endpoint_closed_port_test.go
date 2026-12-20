package service

import (
	"context"
	"strings"
	"testing"
)

// A closed public port has no number to dial: a string ending in ":0" is not an address (EXC-1055).
// Studio builds its own strings and treats port <= 0 as "no public address", and the
// installation without public ports already answers empty strings.
func TestNoPublicConnectionStringWhileThePublicPortIsClosed(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	ctx := context.Background()

	fresh, err := h.svc.Describe(ctx, endpointProject)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if fresh.Connection.RequireTLS != "" || fresh.Connection.AllowPlaintext != "" {
		t.Errorf("never opened: strings %+v", fresh.Connection)
	}

	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	closed, err := h.svc.SetPublic(ctx, endpointProject, false)
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if closed.Connection.RequireTLS != "" || closed.Connection.AllowPlaintext != "" {
		t.Errorf("closed again: strings %+v", closed.Connection)
	}
	described, err := h.svc.Describe(ctx, endpointProject)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if strings.Contains(described.Connection.RequireTLS+described.Connection.AllowPlaintext, ":0/") {
		t.Errorf("a string with port 0: %+v", described.Connection)
	}

	// Control: with a port the strings are still both there.
	open, err := h.svc.SetPublic(ctx, endpointProject, true)
	if err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if open.Port == 0 || open.Connection.RequireTLS == "" || open.Connection.AllowPlaintext == "" {
		t.Errorf("open endpoint lost its strings: %+v", open)
	}
}
