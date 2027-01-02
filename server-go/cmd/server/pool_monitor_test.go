package main

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// poolStore is a platform store with two pools that open no connection: the
// request pool and the one kept apart for probes and heartbeats.
type poolStore struct {
	tablePlatformStore
	requests, probe *sql.DB
}

func (s *poolStore) DB() *sql.DB      { return s.requests }
func (s *poolStore) ProbeDB() *sql.DB { return s.probe }

func newPoolStore(t *testing.T) *poolStore {
	t.Helper()
	open := func() *sql.DB {
		db, err := sql.Open("postgres", "postgres://nobody@127.0.0.1:1/none")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	return &poolStore{requests: open(), probe: open()}
}

func TestPoolPressureMonitorIsWiredToMailTheAdminsLeadAndBeat(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	monitor := newPoolPressureMonitor(config.AppConfig{}, newPoolStore(t), alerts, stubMailer{})
	if monitor == nil {
		t.Fatal("no monitor was built")
	}
	wired := monitor.Wired()
	if !wired.Notifier {
		t.Error("pool alerts mail no one: the admin alert notifier is not wired")
	}
	if !wired.Heartbeats {
		t.Error("no heartbeat: a starved replica would look gone")
	}
	if !wired.Leadership {
		t.Error("nobody resolves the alerts of replicas that are gone")
	}
}

func TestPoolPressureMonitorWithoutAMailerStillRuns(t *testing.T) {
	monitor := newPoolPressureMonitor(config.AppConfig{}, newPoolStore(t), service.NewAlertingService(t.TempDir()), nil)
	if monitor == nil || monitor.Wired().Notifier {
		t.Fatalf("with no mailer the alerts are recorded only: %+v", monitor)
	}
}

func TestPoolHeartbeatsUseTheProbeConnectionNotTheRequestPool(t *testing.T) {
	store := newPoolStore(t)
	if heartbeatDB(store) != store.probe {
		t.Fatal("a heartbeat on the request pool stops when that pool is exhausted")
	}
	var plain storage.PlatformStore = &tablePlatformStore{}
	if _, ok := plain.(interface{ ProbeDB() *sql.DB }); ok {
		t.Skip("the fake grew a probe pool")
	}
}

// main must hand the monitor the mailer, or the notifier above never exists.
func TestMainStartsThePoolMonitorWithTheMailer(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "startPoolPressureMonitor(cfg, sqlStore, alertSvc, emailSender, provSvc.RefuseRemoving)") {
		t.Error("main does not give the pool pressure monitor the mail sender")
	}
}
