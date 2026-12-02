package main

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
)

func TestCodeLoadReconcilerStaysIdleWithoutItsParts(t *testing.T) {
	stop := newCodeLoadReconcileStarter(config.AppConfig{AppHostingEnabled: true}, codeLoadReconcileDeps{})
	stop()
}

func TestCodeLoadReconcilerNeedsNoFlag(t *testing.T) {
	if !codeLoadReconcileWanted(config.AppConfig{AppHostingEnabled: true}) {
		t.Fatal("the reconcile is a security check: it must run whenever app hosting does")
	}
	if codeLoadReconcileWanted(config.AppConfig{}) {
		t.Fatal("with no app hosting there are no apps to reconcile")
	}
}

func TestCodeLoadReconcileSweepsEveryMinute(t *testing.T) {
	if codeLoadReconcileInterval > time.Minute {
		t.Fatalf("a running abuser must not wait more than a minute, got %v", codeLoadReconcileInterval)
	}
}

func TestCodeLoadStopNotifierIsOffWithoutAMailSender(t *testing.T) {
	if got := codeLoadStopNotifier(config.AppConfig{}, codeLoadReconcileDeps{}); got != nil {
		t.Fatalf("notifier = %v; with no mail sender the stop is shown in Studio only", got)
	}
}
