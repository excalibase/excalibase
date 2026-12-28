package service

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// replayingPods is a replay that lasts until binlogs were removed under it, or gives up.
type replayingPods struct {
	*purgePods
	removed chan struct{}
	during  bool
	wait    time.Duration
}

func (r *replayingPods) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if cmd[0] == "sh" {
		// The script's word, asked for once the exec has ended: these replays succeed.
		_, err := io.WriteString(stdout, "state=ok\n")
		return err
	}
	if cmd[0] == "bash" {
		if _, err := io.Copy(io.Discard, stdin); err != nil {
			return err
		}
		select {
		case <-r.removed:
			r.during = true
		case <-time.After(r.wait):
		}
		return nil
	}
	statements, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	err = r.purgePods.StreamExecInPod(ctx, namespace, pod, container, cmd, strings.NewReader(string(statements)), stdout)
	if strings.HasPrefix(string(statements), "PURGE BINARY LOGS") {
		select {
		case r.removed <- struct{}{}:
		default:
		}
	}
	return err
}

func replayOver(t *testing.T, every, wait time.Duration, arrange func(*purgePods)) (*replayingPods, error) {
	t.Helper()
	lab, pods := newPurgeLab(t)
	arrange(pods)
	replaying := &replayingPods{purgePods: pods, removed: make(chan struct{}, 1), wait: wait}
	lab.adapter.SetPodStreamer(replaying)
	lab.adapter.replayPurgeEvery = every
	err := lab.adapter.replayTail(context.Background(), mysqlSourceNS, mysqlSourceProject, &mysqlTail{stopAt: at(13, 0)})
	return replaying, err
}

// EXC-1260: a replay writes its own binlog on the restored volume, so it is removed while it runs.
func TestMySQLReplayRemovesTheBinlogsItWrites(t *testing.T) {
	replay, err := replayOver(t, time.Millisecond, 5*time.Second, func(*purgePods) {})
	if err != nil || !replay.during {
		t.Fatalf("removed during the replay %v: %v", replay.during, err)
	}
}

// A replay shorter than one interval still ends with its logs removed, up to what every copy applied.
func TestMySQLReplayLeavesWhatALaggingCopyNeeds(t *testing.T) {
	replay, err := replayOver(t, time.Hour, time.Millisecond, func(pods *purgePods) { pods.executed["2"] = 55 })
	want := "0:binlog.000005,1:binlog.000005,2:binlog.000005"
	if got := strings.Join(replay.purged, ","); err != nil || got != want {
		t.Fatalf("purged %q, want %q: %v", got, want, err)
	}
}

// A copy that does not answer keeps every file, and the restore goes on.
func TestMySQLReplayGoesOnWhenNothingCanBeRemoved(t *testing.T) {
	replay, err := replayOver(t, time.Hour, time.Millisecond, func(pods *purgePods) { pods.down = "2" })
	if err != nil || len(replay.purged) != 0 {
		t.Fatalf("purged %v: %v", replay.purged, err)
	}
}

// EXC-1293: the replicas of a shut cluster are empty until it is admitted; the primary's files must not wait for them.
func TestMySQLReplayIntoAShutClusterRemovesThePrimarysBinlogs(t *testing.T) {
	lab, pods := newPurgeLab(t)
	key := mysqlSourceNS + "/" + k8s.MySQLClusterName(lab.source.Infra)
	lab.mock.CRDs[key] = k8s.WithRestoreShut(lab.mock.CRDs[key])
	pods.executed["1"], pods.executed["2"] = 0, 0
	replaying := &replayingPods{purgePods: pods, removed: make(chan struct{}, 1), wait: time.Millisecond}
	lab.adapter.SetPodStreamer(replaying)
	lab.adapter.replayPurgeEvery = time.Hour

	err := lab.adapter.replayTail(context.Background(), mysqlSourceNS, mysqlSourceProject, &mysqlTail{stopAt: at(13, 0)})

	if got := strings.Join(pods.purged, ","); err != nil || got != "0:binlog.000008" {
		t.Fatalf("purged %q: %v", got, err)
	}
}
