package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestSelfHeal_RetryEscalatorAlwaysExists(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	if newRetryEscalator(config.AppConfig{}, alerts, nil) == nil {
		t.Error("no escalator is built")
	}
}
