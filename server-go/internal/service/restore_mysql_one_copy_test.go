package service

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1219: MOCO backs up only a Ready pod, and a single read-only server is
// not one (moco-agent takes it for a replica without replication). A database
// with one copy is closed with offline_mode instead.

type oneCopyPod struct {
	mu      sync.Mutex
	batches []string
	// closed is what reading the closing statements back answers.
	closed, opened string
	// sessions are the answers to the look for customer sessions, one a look.
	sessions []string
	// transactions are the answers to the count of open ones, one a look.
	transactions []string
	down         bool
}

func (p *oneCopyPod) StreamExecInPod(_ context.Context, _, _, _ string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	return answerWithEndRow(cmd, stdin, stdout, func(statements io.Reader, out io.Writer) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		raw, _ := io.ReadAll(statements)
		input := string(raw)
		if p.down {
			return errors.New("command terminated with exit code 1")
		}
		p.batches = append(p.batches, input)
		answer := ""
		switch {
		case strings.Contains(input, "innodb_trx"):
			answer = "0\n"
			if len(p.transactions) > 0 {
				answer, p.transactions = p.transactions[0], p.transactions[1:]
			}
		case input == mysqlSchedulerSQL:
			answer = "ON\n"
		case strings.Contains(input, "offline_mode = ON"):
			answer = p.closed
		case strings.Contains(input, "offline_mode = OFF"):
			answer = p.opened
		case strings.Contains(input, "super_read_only = ON"):
			answer = "1\n"
		case strings.Contains(input, "read_only = OFF"):
			answer = "0\n"
		case strings.HasPrefix(input, "SELECT CONCAT('KILL") && len(p.sessions) > 0:
			answer, p.sessions = p.sessions[0], p.sessions[1:]
		}
		_, err := io.WriteString(out, answer)
		return err
	})
}

func (p *oneCopyPod) sent(part string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.IndexFunc(p.batches, func(batch string) bool { return strings.Contains(batch, part) })
}

func oneCopyLab(t *testing.T, copies int64) (*mysqlShipLab, *oneCopyPod) {
	t.Helper()
	lab := newMySQLShipLab(t)
	pod := &oneCopyPod{closed: "1\tOFF\t0\t2\n", opened: "0\t0\n"}
	lab.adapter.SetPodStreamer(pod)
	cluster := lab.mock.CRDs[sourceClusterKey]
	_ = unstructured.SetNestedField(cluster.Object, copies, "spec", "replicas")
	_ = unstructured.SetNestedSlice(cluster.Object, []interface{}{map[string]interface{}{"type": "ClusteringActive", "status": "False"}},
		"status", "conditions")
	return lab, pod
}

func clusterAnnotations(lab *mysqlShipLab) map[string]string {
	return lab.mock.CRDs[sourceClusterKey].GetAnnotations()
}

func TestOneCopy_ClosedOfflineAndNeverReadOnly(t *testing.T) {
	lab, pod := oneCopyLab(t, 1)
	pod.sessions = []string{"KILL 12;\n"}

	if err := lab.adapter.StopWrites(context.Background(), lab.source); err != nil {
		t.Fatalf("StopWrites = %v", err)
	}

	if pod.sent("super_read_only = ON") >= 0 {
		t.Errorf("turned read-only: %q", pod.batches)
	}
	closing := pod.sent("offline_mode = ON")
	if closing < 0 {
		t.Fatalf("never closed: %q", pod.batches)
	}
	// The right first, or the agent and the backup are shut out too.
	batch := pod.batches[closing]
	order := []int{strings.Index(batch, "sql_log_bin = 0"), strings.Index(batch, "GRANT CONNECTION_ADMIN"),
		strings.Index(batch, "event_scheduler = OFF"), strings.Index(batch, "offline_mode = ON")}
	if order[0] < 0 || !slices.IsSorted(order) {
		t.Errorf("order %v in %q", order, batch)
	}
	// Sessions are looked for until none is left, after the database closed.
	if pod.sent("KILL 12;") < closing || !strings.Contains(pod.batches[len(pod.batches)-1], "innodb_trx") {
		t.Errorf("sessions: %q", pod.batches)
	}
	if !k8s.RestoreStoppedWrites(lab.mock.CRDs[sourceClusterKey]) || clusterAnnotations(lab)["excalibase.io/restore-offline"] != "ON" {
		t.Errorf("record = %v", clusterAnnotations(lab))
	}
}

// An event already running commits although the scheduler is off and the
// database offline: the copy waits until no transaction is left.
func TestOneCopy_WaitsUntilNoTransactionIsOpen(t *testing.T) {
	lab, pod := oneCopyLab(t, 1)
	pod.transactions = []string{"2\n", "1\n"}

	if err := lab.adapter.StopWrites(context.Background(), lab.source); err != nil {
		t.Fatalf("StopWrites = %v", err)
	}

	if len(pod.transactions) != 0 || !strings.Contains(pod.batches[len(pod.batches)-1], "innodb_trx") {
		t.Errorf("left %v, last %q", pod.transactions, pod.batches[len(pod.batches)-1])
	}
}

func TestOneCopy_ATransactionThatStaysRefuses(t *testing.T) {
	lab, pod := oneCopyLab(t, 1)
	pod.transactions = slices.Repeat([]string{"1\n"}, 1000)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := lab.adapter.StopWrites(ctx, lab.source)

	if err == nil || errors.Is(err, ErrNothingClosed) {
		t.Errorf("StopWrites = %v", err)
	}
}

func TestOneCopy_NotClosedUnlessEveryThingReadsBack(t *testing.T) {
	for name, answer := range map[string]string{
		"not offline": "0\tOFF\t0\t2\n", "events still on": "1\tON\t0\t2\n",
		"read-only, so not ready": "1\tOFF\t1\t2\n", "the backup was not granted": "1\tOFF\t0\t1\n",
	} {
		t.Run(name, func(t *testing.T) {
			lab, pod := oneCopyLab(t, 1)
			pod.closed = answer

			err := lab.adapter.StopWrites(context.Background(), lab.source)

			if err == nil || errors.Is(err, ErrNothingClosed) {
				t.Fatalf("StopWrites = %v", err)
			}
		})
	}
}

func TestOneCopy_AServerThatDoesNotAnswerIsLeftUntouched(t *testing.T) {
	lab, pod := oneCopyLab(t, 1)
	pod.down = true

	err := lab.adapter.StopWrites(context.Background(), lab.source)

	if !errors.Is(err, ErrNothingClosed) || k8s.RestoreStoppedWrites(lab.mock.CRDs[sourceClusterKey]) {
		t.Errorf("StopWrites = %v, %v", err, clusterAnnotations(lab))
	}
}

func TestOneCopy_OpenedAsItWasAndSafeToRepeat(t *testing.T) {
	lab, pod := oneCopyLab(t, 1)
	ctx := context.Background()
	for range 2 {
		if err := lab.adapter.StopWrites(ctx, lab.source); err != nil {
			t.Fatalf("StopWrites = %v", err)
		}
	}
	for range 2 {
		if err := lab.adapter.ResumeWrites(ctx, lab.source); err != nil {
			t.Fatalf("ResumeWrites = %v", err)
		}
	}
	opening := pod.sent("offline_mode = OFF")
	if opening < 0 {
		t.Fatalf("never opened: %q", pod.batches)
	}
	batch := pod.batches[opening]
	for _, want := range []string{"read_only = OFF", "event_scheduler = ON", "REVOKE IF EXISTS CONNECTION_ADMIN", "sql_log_bin = 0"} {
		if !strings.Contains(batch, want) {
			t.Errorf("%q misses %q", batch, want)
		}
	}
	// Read-only refuses the revoke, and a failed revoke must not keep it offline.
	if !(strings.Index(batch, "read_only = OFF") < strings.Index(batch, "REVOKE") && strings.Index(batch, "offline_mode = OFF") < strings.Index(batch, "REVOKE")) {
		t.Errorf("order in %q", batch)
	}
	if noted := clusterAnnotations(lab); len(noted["excalibase.io/restore-offline"]) != 0 || k8s.RestoreStoppedWrites(lab.mock.CRDs[sourceClusterKey]) {
		t.Errorf("record = %v", noted)
	}
}

func TestOneCopy_StillClosedStaysOnRecord(t *testing.T) {
	lab, pod := oneCopyLab(t, 1)
	ctx := context.Background()
	if err := lab.adapter.StopWrites(ctx, lab.source); err != nil {
		t.Fatal(err)
	}
	pod.opened = "1\t0\n"

	if err := lab.adapter.ResumeWrites(ctx, lab.source); err == nil {
		t.Fatal("a database still offline was called open")
	}

	if clusterAnnotations(lab)["excalibase.io/restore-offline"] != "ON" {
		t.Errorf("record = %v", clusterAnnotations(lab))
	}
}

// A database closed before this change holds only the read-only note.
func TestOneCopy_OpensADatabaseClosedReadOnly(t *testing.T) {
	lab, pod := oneCopyLab(t, 1)
	lab.mock.CRDs[sourceClusterKey] = k8s.WithClusteringStopped(lab.mock.CRDs[sourceClusterKey])

	if err := lab.adapter.ResumeWrites(context.Background(), lab.source); err != nil {
		t.Fatalf("ResumeWrites = %v", err)
	}

	if pod.sent("read_only = OFF") < 0 || pod.sent("offline_mode") >= 0 || k8s.RestoreStoppedWrites(lab.mock.CRDs[sourceClusterKey]) {
		t.Errorf("batches %q, record %v", pod.batches, clusterAnnotations(lab))
	}
}

func TestOneCopy_ThreeCopiesStayReadOnly(t *testing.T) {
	lab, pod := oneCopyLab(t, 3)

	_ = lab.adapter.StopWrites(context.Background(), lab.source)

	if pod.sent("super_read_only = ON") < 0 || pod.sent("offline_mode") >= 0 || pod.sent("GRANT") >= 0 {
		t.Errorf("batches %q", pod.batches)
	}
}
