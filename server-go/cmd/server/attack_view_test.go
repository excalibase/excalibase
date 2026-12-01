package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/config"
)

func TestNewAttackView_WithoutLokiItHasNoDataSource(t *testing.T) {
	_, err := newAttackView(config.AppConfig{}, nil).Report(context.Background(), attackview.Window1h)
	if !errors.Is(err, attackview.ErrNoDataSource) {
		t.Fatalf("err = %v, want ErrNoDataSource", err)
	}
}

func TestNewAttackView_SingleHostAnswersHostOnlyEvenWithoutLoki(t *testing.T) {
	report, err := newAttackView(config.AppConfig{ProvisionerMode: "docker"}, nil).Report(context.Background(), attackview.Window24h)
	if err != nil || report.Mode != attackview.ModeHostOnly {
		t.Fatalf("report %+v err %v", report, err)
	}
}

func TestNewAttackView_LokiDownIsAFailureNotAnEmptyList(t *testing.T) {
	_, err := newAttackView(config.AppConfig{LokiURL: "http://127.0.0.1:1"}, nil).Report(context.Background(), attackview.Window1h)
	if !errors.Is(err, attackview.ErrSourceFailed) {
		t.Fatalf("err = %v, want ErrSourceFailed", err)
	}
}
