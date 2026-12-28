package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1394: what a customer is told where MOCO's own replay failed over a backup that holds a one-time event.

const firstBackupDump = "20261011-000000/dump.tar"

func putDumps(t *testing.T, lab *mysqlAdapterLab, run, event string) {
	t.Helper()
	for _, key := range sourceKeys() {
		if strings.HasSuffix(key, run) {
			lab.files.put(key, dumpArchive(t, map[string]string{"app.sql": "USE `app`;\n" + event}))
		}
	}
}

func pastDumpedEvent(name string) string {
	body := dumpedEvent(name, "AT '2026-10-11 07:00:00' ON COMPLETION NOT PRESERVE")
	return strings.Replace(body, "DELIMITER ;;\n", "/*!50106 DROP EVENT IF EXISTS `"+name+"` */;\nDELIMITER ;;\n", 1)
}

func TestTheEventNamedIsTheFirstPastOne(t *testing.T) {
	now := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	ended := strings.Replace(pastDumpedEvent("ended"), "AT '", "EVERY 1 DAY STARTS '2026-10-01 00:00:00' ENDS '", 1)
	ahead := strings.Replace(pastDumpedEvent("ahead"), "2026-10-11", "2037-10-11", 1)
	wrap := func(events ...string) string {
		var all strings.Builder
		for _, event := range events {
			all.WriteString("USE `app`;\n" + event + "DELIMITER ;\n")
		}
		return all.String()
	}
	for _, tc := range []struct{ name, statements, want string }{
		{"one past", wrap(ahead, pastDumpedEvent("once")), "app.once"},
		{"a repeating one that ended", wrap(ended), "app.ended"},
		{"an odd name keeps only what a sentence may carry", wrap(pastDumpedEvent("a b'; %s\n<x>")), "app.a-b-s"},
		{"all ahead", wrap(ahead), ""},
		{"none", "", ""},
		{"a time that is none", wrap(strings.Replace(pastDumpedEvent("bad"), "2026-10-11", "2026-99-99", 1)), ""},
	} {
		got := firstPastEvent(tc.statements, now)
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOnlyAFailedMocoReplayOverSuchABackupNamesAnEvent(t *testing.T) {
	jobFailed := fmt.Errorf("load: %w: boom", provisioner.ErrRestoreJobFailed)
	other := errors.New("no answer")
	for _, tc := range []struct {
		name  string
		event string
		point time.Time
		cause error
		named bool
	}{
		{"between two backups", pastDumpedEvent("once"), at(3, 0), jobFailed, true},
		{"the backup's own time replays nothing", pastDumpedEvent("once"), at(0, 0), jobFailed, false},
		{"past the newest backup MOCO replays nothing", pastDumpedEvent("once"), at(12, 30), jobFailed, false},
		{"another failure", pastDumpedEvent("once"), at(3, 0), other, false},
		{"no such event", "", at(3, 0), jobFailed, false},
	} {
		lab := newMySQLAdapterLab(t, sourceKeys()...)
		putDumps(t, lab, firstBackupDump, tc.event)
		err := lab.adapter.nameLostEvent(context.Background(), lab.source, tc.point, tc.cause)
		var lost *onceEventLost
		if errors.As(err, &lost) != tc.named || !errors.Is(err, tc.cause) {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if tc.named && (lost.event != "app.once" || lost.backupAt != "2026-10-11T00:00:00Z") {
			t.Errorf("%s: %+v", tc.name, lost)
		}
	}
}

func TestAStoreThatCannotBeReadLeavesTheFailureAsItWas(t *testing.T) {
	cause := fmt.Errorf("%w: boom", provisioner.ErrRestoreJobFailed)
	broken := newMySQLAdapterLab(t, sourceKeys()...)
	putDumps(t, broken, firstBackupDump, pastDumpedEvent("once"))
	broken.files.put(sourceKeys()[1], []byte(strings.Repeat("no tar ", 200)))
	if err := broken.adapter.nameLostEvent(context.Background(), broken.source, at(3, 0), cause); err != cause {
		t.Errorf("a dump that is no dump: %v", err)
	}
	closed := newMySQLAdapterLab(t, sourceKeys()...)
	closed.adapter.openStore = func(context.Context, *domain.S3Credentials) (ObjectDeleter, error) {
		return nil, errors.New("access denied")
	}
	if err := closed.adapter.nameLostEvent(context.Background(), closed.source, at(3, 0), cause); err != cause {
		t.Errorf("a store that refuses: %v", err)
	}
}

// A new project: the caller reads the event and the time that works.
func TestARestoreMocoCannotReplayNamesTheEventAndTheBackupTime(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.restoreReady(t)
	putDumps(t, lab, firstBackupDump, pastDumpedEvent("once"))
	request := restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(3, 0))})
	target := request.TargetProjectID
	name := k8s.MySQLRestoreJobName(domain.NewInfraNames(target))
	lab.mock.CRDs["org1-"+target+"/"+name] = failedJob("org1-"+target, name)
	_, err := lab.adapter.Restore(context.Background(), lab.source, request)
	got := publicRestoreFailure(err)
	for _, want := range []string{"one-time event app.once", "2026-10-11T00:00:00Z"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the caller reads %q, without %q (%v)", got, want, err)
		}
	}
	if strings.Contains(got, "boom") {
		t.Errorf("the job's own words reach the caller: %q", got)
	}
}

// In place: the failure that reaches the rollback carries the event.
func TestAnInPlaceRestoreMocoCannotReplayCarriesTheEvent(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	putDumps(t, lab, firstBackupDump, pastDumpedEvent("once"))
	target, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, domain.RestoreRequest{TargetTime: zoned(at(3, 0))})
	if err != nil {
		t.Fatal(err)
	}
	name := k8s.MySQLRestoreJobName(lab.source.Infra)
	// The job is there only once the old cluster and what it made are gone.
	mysql := provisioner.NewMySQLProvisioner(failingRestoreJob{MockClient: lab.mock, name: name})
	poll := provisioner.NewPoller(time.Millisecond, 100*time.Millisecond)
	mysql.SetPollers(poll, poll)
	lab.adapter.mysql = mysql
	err = lab.adapter.ReplaceDatabase(context.Background(), lab.source, target)
	var lost *onceEventLost
	if !errors.As(err, &lost) || lost.event != "app.once" {
		t.Fatalf("got %v", err)
	}
}

// failingRestoreJob reads MOCO's restore job as failed to whoever waits for the restore.
type failingRestoreJob struct {
	*k8s.MockClient
	name string
}

func (f failingRestoreJob) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	if name == f.name {
		return failedJob(namespace, name), nil
	}
	return f.MockClient.GetCRD(ctx, gvr, namespace, name)
}

func failedJob(namespace, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "batch/v1", "kind": "Job", "metadata": map[string]interface{}{"name": name, "namespace": namespace},
		"status": map[string]interface{}{"conditions": []interface{}{map[string]interface{}{"type": "Failed", "status": "True", "message": "boom"}}},
	}}
}

// In place: the sentence about the database put back carries it too.
func TestThePutBackSentenceNamesTheEvent(t *testing.T) {
	cause := fmt.Errorf("replace: %w", &onceEventLost{event: "app.once", backupAt: "2026-10-11T00:00:00Z", cause: errors.New("boom")})
	got := fmt.Sprintf(putBackAnswer(cause), "2026-10-11 13:00 UTC", "safety-1")
	for _, want := range []string{"back as it was", "2026-10-11 13:00 UTC", "safety-1", "one-time event app.once", "2026-10-11T00:00:00Z"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is without %q", got, want)
		}
	}
	if strings.Contains(got, "%!") || strings.Contains(got, "boom") {
		t.Errorf("got %q", got)
	}
}

func TestTheClockIsBeforeEveryNamedEventTime(t *testing.T) {
	dumped := at(12, 0)
	for name, tc := range map[string]struct {
		statements string
		want       time.Time
	}{
		"none named":    {"", heldByDumpAt(dumped)},
		"all far ahead": {" ON SCHEDULE AT '2037-01-01 00:00:00'", heldByDumpAt(dumped)},
		"one long past": {" ON SCHEDULE AT '2030-01-01 00:00:00' ENDS '2026-01-03 00:00:00'", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		"before 1970":   {" ON SCHEDULE AT '0001-01-01 00:00:00'", time.Unix(1, 0)},
		"not a time":    {" ON SCHEDULE AT '2026-99-99 00:00:00'", heldByDumpAt(dumped)},
	} {
		if got := clockBefore(tc.statements, dumped); got != tc.want.Unix() {
			t.Errorf("%s: %s, want %s", name, time.Unix(got, 0).UTC(), tc.want)
		}
	}
}

// The scripts that replay drop what is past before events are on again, and keep events off if they cannot.
func TestTheScriptsDropPastEventsBeforeEventsAreOn(t *testing.T) {
	replay := mysqlReplayScript(&mysqlTail{stopAt: at(12, 30)})
	success := strings.Index(replay, "| \"${client[@]}\" --binary-mode\npast_events_gone\nevents_back")
	if success < 0 || !strings.Contains(replay, "{ past_events_gone && events_back; } || :") {
		t.Errorf("the replay script: %s", replay)
	}
	load := hostMySQLLoadScript(hostMySQLLoad{binlogs: []S3Object{{Key: "k/binlog.000001.gz"}}})
	for _, want := range []string{" | once_events_kept | ", "past_events_gone && \"${client[@]}\"", "\npast_events_gone\n"} {
		if !strings.Contains(load, want) {
			t.Errorf("the host script is without %q: %s", want, load)
		}
	}
	// A backup's own time replays nothing, so the load is as before.
	if only := hostMySQLLoadScript(hostMySQLLoad{}); strings.Contains(only, "once_events_kept") || strings.Contains(only, "\npast_events_gone\n") {
		t.Errorf("a load with no replay: %s", only)
	}
}
