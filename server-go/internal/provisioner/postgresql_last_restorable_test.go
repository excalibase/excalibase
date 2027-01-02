package provisioner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1561: the pause notes the latest moment a stopped database can be restored to, with the write that stops it.

const (
	lastNote   = "excalibase.io/last-restorable"
	lastMoment = "2026-10-11T12:13:14.123456Z"
)

// pausable is a running cluster whose primary answers the question with said.
func pausable(t *testing.T, said string, failed error) (*k8s.MockClient, *PostgreSQLProvisioner, *[]string) {
	t.Helper()
	mock, prov := setupHibernationTest(t)
	_ = unstructured.SetNestedField(mock.CRDs[pauseTestClusterKey].Object, pauseTestCluster+"-2", "status", "currentPrimary")
	asked := &[]string{}
	mock.ExecAnswerInPod = func(pod string, cmd []string) (string, error) {
		*asked = append(*asked, pod+": "+strings.Join(cmd, " "))
		return said, failed
	}
	return mock, prov, asked
}

func TestAPauseNotesTheLastMomentThatCanBeRestored(t *testing.T) {
	mock, prov, asked := pausable(t, lastMoment+"\n4711\n0/5000000\n", nil)
	if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatal(err)
	}
	assertAnnotation(t, storedCluster(t, mock), lastNote, lastMoment)
	if len(*asked) != 1 || !strings.HasPrefix((*asked)[0], pauseTestCluster+"-2: ") {
		t.Fatalf("asked %v, want the primary once", *asked)
	}
	// A recovery knows that it reached the moment only by a commit after it, and the commit has to be in a closed segment.
	order := []string{"clock_timestamp()", "txid_current()", "pg_switch_wal()"}
	for i, at := 0, -1; i < len(order); i++ {
		next := strings.Index((*asked)[0], order[i])
		if next <= at {
			t.Errorf("%s does not come after what is before it: %s", order[i], (*asked)[0])
		}
		at = next
	}
}

// A pause tried again finds the database stopped: it asks nothing and the first note stays. The resume takes it out.
func TestTheNoteStaysUntilTheResume(t *testing.T) {
	mock, prov, asked := pausable(t, lastMoment+"\n", nil)
	for range 2 {
		if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err != nil {
			t.Fatal(err)
		}
		assertAnnotation(t, storedCluster(t, mock), lastNote, lastMoment)
	}
	if len(*asked) != 1 {
		t.Errorf("a stopped database was asked: %v", *asked)
	}
	_ = unstructured.SetNestedField(mock.CRDs[pauseTestClusterKey].Object, int64(1), "status", "readyInstances")
	if err := prov.Resume(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatal(err)
	}
	if note, there := storedCluster(t, mock).GetAnnotations()[lastNote]; there {
		t.Errorf("a running database still says %q", note)
	}
}

// What cannot be told is not guessed, holds no pause up, and leaves no note of an earlier pause.
func TestAPauseWithoutAnAnswerNotesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		said   string
		failed error
	}{"refused": {"", errors.New("down")}, "no answer": {"", nil}, "no moment": {"psql: warning\n", nil}} {
		t.Run(name, func(t *testing.T) {
			mock, prov, _ := pausable(t, c.said, c.failed)
			cluster := mock.CRDs[pauseTestClusterKey]
			annotations := cluster.GetAnnotations()
			annotations[lastNote] = "2026-10-01T00:00:00Z"
			cluster.SetAnnotations(annotations)
			if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err != nil {
				t.Fatal(err)
			}
			assertAnnotation(t, storedCluster(t, mock), hibernationAnnotation, hibernationOn)
			if note, there := storedCluster(t, mock).GetAnnotations()[lastNote]; there {
				t.Errorf("notes %q", note)
			}
		})
	}
}

// The warm pool starts a serverless database without taking a note out, so its pause is not slowed by the question.
func TestAServerlessDatabaseIsNotAsked(t *testing.T) {
	mock, prov, asked := pausable(t, lastMoment+"\n", nil)
	mock.CRDs[pauseTestClusterKey].SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	if err := prov.Pause(context.Background(), pauseTestNS, pauseTestProject); err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 0 {
		t.Errorf("asked %v", *asked)
	}
}
