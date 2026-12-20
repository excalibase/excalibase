package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// namespaceStates are the answers the API server can give about a project's namespace, with whether they confirm it gone.
func namespaceStates(name string) map[string]struct {
	arrange func(*k8s.MockClient)
	gone    bool
} {
	return map[string]struct {
		arrange func(*k8s.MockClient)
		gone    bool
	}{
		"not found":    {func(*k8s.MockClient) {}, true},
		"present":      {func(m *k8s.MockClient) { m.Namespaces = map[string]bool{name: true} }, false},
		"terminating":  {func(m *k8s.MockClient) { m.Namespaces = map[string]bool{name: true} }, false},
		"forbidden":    {func(m *k8s.MockClient) { m.NamespaceExistsError = errNamespaceForbidden }, false},
		"read timeout": {func(m *k8s.MockClient) { m.NamespaceExistsError = context.DeadlineExceeded }, false},
	}
}

// The namespace went before the last copy of an app's disk was written: nothing can be read, and the record says so
// instead of leaving the step to fail on Forbidden for ever, or to skip the disk with no word.
func TestAnAppDiskWhoseNamespaceWentIsRecordedFailedWithTheTruth(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	inst := heldTestInstance(domain.ModeK8s)
	f.k8s.existsErr = errNamespaceForbidden // what any call into the gone namespace answers
	mock := k8s.NewMockClient()
	f.writer.SetNamespaceProber(mock)

	if err := f.writer.Write(context.Background(), inst); err != nil {
		t.Fatalf("a namespace that is gone ends the step, it does not fail it for ever: %v", err)
	}
	record := f.records.only(t)
	if record.status != "FAILED" || record.start.Type != HeldBackupTypeAppDisk || record.start.ServiceID != heldTestApp {
		t.Fatalf("the disk is recorded FAILED, not skipped and not 'no disk': %+v", record)
	}
	if !strings.HasPrefix(record.reason, heldFinalPrefix) || !strings.Contains(record.reason, "namespace") || !strings.Contains(record.reason, "no copy") {
		t.Fatalf("the reason says the namespace went before the copy and that none was kept, and is final: %q", record.reason)
	}
	if f.k8s.streamed != 0 || len(f.k8s.asked) != 0 || f.uploader.key != "" {
		t.Fatal("nothing is asked of the namespace and nothing is stored")
	}
	// The store settles a "final:" FAILED record as nothing more to take (heldCompletedSQL), so a retry stops there.
	if !strings.HasPrefix(record.reason, heldFinalPrefix) {
		t.Fatalf("not final, so a retry would write it again: %q", record.reason)
	}
}

// Control: every answer short of NotFound on the namespace keeps the old behaviour: the failure to read stops the step
// for a retry, and no record claims the copy was lost.
func TestAnAppDiskIsNotGivenUpOnForAnythingShortOfAConfirmedGoneNamespace(t *testing.T) {
	inst := heldTestInstance(domain.ModeK8s)
	for name, state := range namespaceStates(inst.Namespace) {
		if state.gone {
			continue
		}
		t.Run(name, func(t *testing.T) {
			f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
			f.k8s.existsErr = errNamespaceForbidden
			mock := k8s.NewMockClient()
			state.arrange(mock)
			f.writer.SetNamespaceProber(mock)

			err := f.writer.Write(context.Background(), inst)
			if err == nil || !strings.Contains(err.Error(), "forbidden") {
				t.Fatalf("the step fails and is retried: %v", err)
			}
			if len(f.records.records) != 0 {
				t.Fatalf("no record says the copy is lost: %+v", f.records.records)
			}
		})
	}
}

// An app that holds no disk needs nothing from the namespace, whether it is there or not.
func TestAnAppWithNoDiskIsRecordedAsSuchWhenItsNamespaceWent(t *testing.T) {
	f := newAppDiskFixture(t, true, &apphost.App{ID: "app-nodisk", ProjectID: heldTestDatabase}, appWithDisk(heldTestApp))
	f.writer.SetNamespaceProber(k8s.NewMockClient())
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	var noDisk, failed int
	for _, record := range f.records.records {
		switch {
		case record.start.Type == HeldBackupTypeAppNoDisk && record.status == "COMPLETED":
			noDisk++
		case record.start.Type == HeldBackupTypeAppDisk && record.status == "FAILED":
			failed++
		}
	}
	if noDisk != 1 || failed != 1 {
		t.Fatalf("one app with no disk and one disk that was lost: %+v", f.records.records)
	}
}

// A copy already completed before the namespace went stays what it is: it is settled first, never overwritten with a
// "lost" record.
func TestACompletedAppDiskCopyStandsWhenTheNamespaceWentAfterIt(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.records.completed = true
	f.writer.SetNamespaceProber(k8s.NewMockClient())
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(f.records.records) != 0 {
		t.Fatalf("no new record beside the completed one: %+v", f.records.records)
	}
}

// The same for the database: the dump cannot be taken, so its record is FAILED with the reason, and the removal goes on.
func TestAHeldBackupWhoseNamespaceWentIsRecordedFailedWithTheTruth(t *testing.T) {
	f := newHeldFixture(t, true)
	f.k8s.err = errNamespaceForbidden
	f.writer.SetNamespaceProber(k8s.NewMockClient())

	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatalf("the removal goes on: %v", err)
	}
	record := f.records.only(t)
	if record.status != "FAILED" || !strings.Contains(record.reason, "namespace") || !strings.Contains(record.reason, "no copy") {
		t.Fatalf("the record says the namespace went before the last copy: %+v", record)
	}
	if !strings.HasPrefix(record.reason, heldFinalPrefix) {
		t.Fatalf("not final, so a retried removal would write a second record: %q", record.reason)
	}
	if strings.Contains(record.reason, "forbidden") {
		t.Fatalf("the reason is ours, not the cluster's refusal: %q", record.reason)
	}
	if f.uploader.key != "" {
		t.Fatal("nothing is stored")
	}
}

// Control: a namespace not confirmed gone is dumped as before, whatever the dump then answers.
func TestAHeldBackupIsStillTakenWhenTheNamespaceIsNotConfirmedGone(t *testing.T) {
	inst := heldTestInstance(domain.ModeK8s)
	for name, state := range namespaceStates(inst.Namespace) {
		if state.gone {
			continue
		}
		t.Run(name, func(t *testing.T) {
			f := newHeldFixture(t, true)
			mock := k8s.NewMockClient()
			state.arrange(mock)
			f.writer.SetNamespaceProber(mock)
			if err := f.writer.Write(context.Background(), inst); err != nil {
				t.Fatal(err)
			}
			if record := f.records.only(t); record.status != "COMPLETED" || f.uploader.key == "" {
				t.Fatalf("the dump is taken: %+v", record)
			}
		})
	}
}

// A single host's database names a container, not a namespace: no probe is made for it.
func TestAHeldBackupOnASingleHostNeverAsksAboutANamespace(t *testing.T) {
	f := newHeldFixture(t, true)
	mock := k8s.NewMockClient()
	f.writer.SetNamespaceProber(mock)
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeDocker)); err != nil {
		t.Fatal(err)
	}
	if record := f.records.only(t); record.status != "COMPLETED" {
		t.Fatalf("%+v", record)
	}
	for _, call := range mock.Calls {
		if strings.HasPrefix(call, "NamespaceExists") {
			t.Fatalf("asked about a container id as a namespace: %v", mock.Calls)
		}
	}
}

var _ = errors.New
