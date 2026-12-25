package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A database with room, held because its files passed its 2 GiB plan disk, ten minutes ago.
func newCleanupLab(t *testing.T) *guardLab {
	t.Helper()
	lab := newRoomLab(t)
	lab.disk.dataKiB = kib(2.05)
	lab.looks(3)
	lab.wantHeld(true)
	lab.clock = lab.clock.Add(11 * time.Minute)
	return lab
}

func (l *guardLab) line() k8s.DiskLine { return k8s.ReadDiskLine(opsCluster(l.t, l.mock)) }

func TestRoomInsideTheFilesAfterACleanupLiftsTheHoldAndDrawsANewLine(t *testing.T) {
	lab := newCleanupLab(t)
	lab.disk.reusableKiB = kib(1)
	lab.looks(2) // one asks, the next acts on the answer
	lab.wantHeld(false)
	if line := lab.line(); line.Files != kib(2.3)*1024 && (line.Files < kib(2.29)*1024 || line.Files > kib(2.31)*1024) {
		t.Fatalf("line %+v, want the files' size and 256 MiB", line)
	}
	lab.disk.dataKiB = kib(2.25) // writes, within the line
	lab.looks(3)
	lab.wantHeld(false)
	lab.disk.dataKiB = kib(2.4) // past it
	lab.looks(2)
	lab.wantHeld(true)
}

// Free room that nothing can use (a low fillfactor) still reads as free at the next look. It lifts once.
func TestRoomThatCouldNotBeUsedDoesNotRaiseTheLineAgain(t *testing.T) {
	lab := newCleanupLab(t)
	lab.disk.reusableKiB = kib(1)
	lab.looks(2)
	lab.wantHeld(false)
	lab.disk.dataKiB = kib(2.4) // the files grew instead of reusing it
	lab.looks(2)
	lab.wantHeld(true)
	lab.clock = lab.clock.Add(11 * time.Minute)
	lab.looks(3)
	lab.wantHeld(true)
	lab.disk.reusableKiB = kib(1.6) // the customer deleted more
	lab.clock = lab.clock.Add(11 * time.Minute)
	lab.looks(2)
	lab.wantHeld(false)
}

func TestALookThatFailsChangesNothing(t *testing.T) {
	lab := newCleanupLab(t)
	lab.disk.reusableKiB, lab.disk.probeErr = kib(1), errors.New("canceling statement due to lock timeout")
	lab.looks(4)
	lab.wantHeld(true)
}

// cutLooks is a psql that ends early: it answers without the script's last line, and exits 0.
type cutLooks struct{ k8s.KubeClient }

func (c cutLooks) ExecInPodStdin(ctx context.Context, namespace, pod, container string, cmd []string, stdin string) (string, error) {
	out, err := c.KubeClient.ExecInPodStdin(ctx, namespace, pod, container, cmd, stdin)
	if strings.Contains(stdin, "pg_freespacemap") {
		out = strings.ReplaceAll(out, dbscript.Done+"\n", "")
	}
	return out, err
}

// psql exits 0 on a script cut short, so its figures count only when its last line ran.
func TestALookWhoseScriptWasCutShortChangesNothing(t *testing.T) {
	lab := newCleanupLab(t)
	lab.disk.reusableKiB = kib(1)
	lab.guard.projects.k8sClient = cutLooks{lab.guard.projects.k8sClient}
	lab.looks(4)
	lab.wantHeld(true)
	if lab.disk.probes == 0 {
		t.Fatal("never looked")
	}
}

func TestTheFilesAreLookedIntoOnlyWhileHeldAndAtMostEveryTenMinutes(t *testing.T) {
	lab := newRoomLab(t)
	lab.disk.dataKiB = kib(1.9)
	lab.looks(3)
	if lab.disk.probes != 0 {
		t.Fatalf("a database that takes writes was looked into %d times", lab.disk.probes)
	}
	lab.disk.dataKiB = kib(2.05)
	lab.looks(20)
	lab.wantHeld(true)
	if lab.disk.probes != 0 {
		t.Fatalf("looked into %d times before the hold was ten minutes old", lab.disk.probes)
	}
	lab.clock = lab.clock.Add(11 * time.Minute)
	lab.looks(20)
	if lab.disk.probes != 1 {
		t.Fatalf("looked into %d times in under ten minutes, want one", lab.disk.probes)
	}
}

func TestTheLineGoesBackWhenTheFilesAreUnderThePlanAgain(t *testing.T) {
	lab := newCleanupLab(t)
	lab.disk.reusableKiB = kib(1)
	lab.looks(2)
	lab.disk.dataKiB = kib(1.5)
	lab.looks(2)
	if line := lab.line(); line.Files != 0 {
		t.Fatalf("line %+v kept", line)
	}
}

func TestANewProjectRestoredFromAnOpenedDatabaseKeepsItsLine(t *testing.T) {
	lab := newCleanupLab(t)
	lab.disk.reusableKiB = kib(1)
	lab.looks(2)
	source := opsCluster(t, lab.mock)
	restored := carryDiskLine(context.Background(), lab.mock, source.GetNamespace(), source.GetName(),
		&unstructured.Unstructured{Object: map[string]interface{}{"metadata": map[string]interface{}{"name": "new"}}})
	if got := k8s.ReadDiskLine(restored); got != lab.line() || got.Files == 0 {
		t.Fatalf("line %+v, want the source's %+v", got, lab.line())
	}
}

// Over the plan but within its line, held because our logs filled the volume and nothing waits for
// upload: the hold ends with the room.
func TestAHoldTheVolumeCausedUnderALineLiftsWithTheRoom(t *testing.T) {
	lab := newCleanupLab(t)
	lab.disk.reusableKiB = kib(1)
	lab.looks(2)
	lab.wantHeld(false)
	lab.disk.dataKiB, lab.disk.availableKiB = kib(2.25), kib(0.9)
	lab.looks(2)
	lab.wantHeld(true)
	lab.clock = lab.clock.Add(11 * time.Minute)
	lab.disk.availableKiB = kib(2.5)
	lab.looks(3)
	lab.wantHeld(false)
}
