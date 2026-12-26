//go:build integration

package handler

import (
	"os"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgstore.Shutdown()
	os.Exit(code)
}
