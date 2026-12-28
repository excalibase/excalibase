//go:build integration

package service

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// EXC-1378 on a real MySQL: the events a copy's dump leaves off are named, and the named statement switches each
// one on for the login it names, with its definer, SQL mode and time zone kept.
//
// Run: go test -tags=integration ./internal/service/ -run TestMySQLEventsOffSinceARestoreOnARealServer -v
func TestMySQLEventsOffSinceARestoreOnARealServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	pod := startWatchedServer(ctx, t)
	const password = "Own-3r-pass"
	pod.sql(ctx, t, "CREATE DATABASE app; CREATE DATABASE `od``d db`; CREATE TABLE app.ran (n VARCHAR(20)); "+
		"CREATE USER 'own'@'%' IDENTIFIED BY '"+password+"'; CREATE USER 'o@wn er'@'%' IDENTIFIED BY '"+password+"'; "+
		"GRANT ALL PRIVILEGES ON app.* TO 'own'@'%'; GRANT ALL PRIVILEGES ON app.* TO 'o@wn er'@'%'; "+
		"GRANT ALL PRIVILEGES ON `od``d db`.* TO 'own'@'%'")
	// As a dump read from a copy loads them: every event marked, the one the customer had off like the others.
	pod.sql(ctx, t, "SET SESSION sql_mode = 'ANSI_QUOTES', time_zone = '+05:00'; "+
		"CREATE DEFINER = 'o@wn er'@'%' EVENT app.nightly ON SCHEDULE EVERY 1 DAY STARTS '2030-01-01 10:00:00' DISABLE ON REPLICA DO SELECT 1; "+
		"CREATE DEFINER = 'own'@'%' EVENT app.later ON SCHEDULE AT '2031-01-01 10:00:00' DISABLE ON REPLICA DO SELECT 1; "+
		"CREATE DEFINER = 'own'@'%' EVENT app.paused ON SCHEDULE EVERY 1 DAY DISABLE ON REPLICA DO SELECT 1")
	pod.sql(ctx, t, "CREATE DEFINER = 'own'@'%' EVENT app.once ON SCHEDULE AT NOW() + INTERVAL 2 SECOND ON COMPLETION PRESERVE "+
		"DISABLE ON REPLICA DO INSERT INTO app.ran VALUES ('once')")
	odd := []string{"`we ird``n;'ame`", "`back\\slash \\g \\c`", "`sh\\! id`", "`two\nlines ünï`"}
	for _, name := range odd {
		pod.sql(ctx, t, "SET NAMES utf8mb4; CREATE DEFINER = 'own'@'%' EVENT `od``d db`."+name+
			" ON SCHEDULE EVERY 1 DAY DISABLE ON REPLICA DO SELECT 1")
	}
	const shown = "SET NAMES utf8mb4; SELECT HEX(EVENT_SCHEMA), HEX(EVENT_NAME), DEFINER, SQL_MODE, TIME_ZONE " +
		"FROM information_schema.EVENTS ORDER BY 1, 2"
	before := pod.sql(ctx, t, shown)
	time.Sleep(3 * time.Second)

	lab := newEventLab(t)
	lab.restored(t, pod)
	lab.look(t)
	events := EventsToCheck(lab.row(t).RollbackLog, time.Now())
	if len(events) != 8 {
		t.Fatalf("named %+v", events)
	}
	// As a customer: signed in over the network as the given login, with no right outside its databases.
	asLogin := func(user, statement string) (string, error) {
		var out bytes.Buffer
		err := pod.StreamExec(ctx, pod.id, []string{"bash", "-c", `mysql -h127.0.0.1 -u"$1" -p"$2" -e "$3" 2>&1`,
			"-", user, password, "SET NAMES utf8mb4; " + statement}, &out)
		return out.String(), err
	}
	for _, event := range events {
		user := strings.TrimSuffix(event.Definer, "@%")
		if event.Name == "app.nightly" {
			if out, err := asLogin("own", event.SwitchOn); err == nil || !strings.Contains(out, "SET_ANY_DEFINER") {
				t.Errorf("another login switched it on: %v %s", err, out)
			}
		}
		if event.RunsAtOnce != (event.Name == "app.once") {
			t.Errorf("%s runs at once: %v", event.Name, event.RunsAtOnce)
		}
		if out, err := asLogin(user, event.SwitchOn); err != nil {
			t.Errorf("%s: %q: %v %s", event.Name, event.SwitchOn, err, out)
		}
	}
	time.Sleep(2 * time.Second)
	if ran := pod.sql(ctx, t, "SELECT n FROM app.ran"); ran != "once" {
		t.Errorf("the past one-time event, switched on, wrote %q", ran)
	}
	if after := pod.sql(ctx, t, shown); after != before {
		t.Errorf("events after switching on:\n%s\nwant:\n%s", after, before)
	}
	lab.look(t)
	lab.requireNamed(t)
}
