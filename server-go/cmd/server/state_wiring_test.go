package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

func TestStateWiringNeedsThePostgresPlatformStore(t *testing.T) {
	if _, err := buildParameterGroupStore(nil); err == nil {
		t.Error("parameter groups booted without a Postgres store")
	}
	if _, err := buildMigrationHistory(context.Background(), config.AppConfig{}, nil); err == nil {
		t.Error("migration history booted without a Postgres store")
	}
}
