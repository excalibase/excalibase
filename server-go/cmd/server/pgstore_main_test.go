//go:build integration

package main

import (
	"os"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func TestMain(m *testing.M) {
	serveFloodIfAsked()
	code := m.Run()
	pgstore.Shutdown()
	os.Exit(code)
}
