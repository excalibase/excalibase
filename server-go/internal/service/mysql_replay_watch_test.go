package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// watchedPod is a primary whose replay exec and whose word about the replay are told apart.
type watchedPod struct {
	*purgePods
	// stream is the replay exec after its input was read; nil keeps it open until it is given up.
	stream func(ctx context.Context) error
	// says answers the n-th look at the replay, counted from 1.
	says func(n int) (string, error)
	// purgeHangs keeps every purge statement unanswered until its caller gives up.
	purgeHangs bool

	mu                   sync.Mutex
	replays, looks, kill int
}

func (p *watchedPod) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	switch {
	case cmd[0] == "bash":
		p.count(&p.replays)
		if _, err := io.Copy(io.Discard, stdin); err != nil {
			return err
		}
		if p.stream != nil {
			return p.stream(ctx)
		}
		<-ctx.Done()
		return fmt.Errorf("exec: %w", ctx.Err())
	case cmd[0] == "sh" && strings.Contains(cmd[2], "# "+mysqlReplayLookName):
		said, err := p.says(p.count(&p.looks))
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, said)
		return err
	case cmd[0] == "sh" && strings.Contains(cmd[2], "# "+mysqlReplayKillName):
		p.count(&p.kill)
		return nil
	}
	if p.purgeHangs {
		<-ctx.Done()
		return ctx.Err()
	}
	return p.purgePods.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
}

func (p *watchedPod) count(n *int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	*n++
	return *n
}

func (p *watchedPod) counts() (replays, kills int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.replays, p.kill
}

func always(state string) func(int) (string, error) {
	return func(int) (string, error) { return state, nil }
}

const testStallLimit = 80 * time.Millisecond

func watchedReplay(t *testing.T, pod *watchedPod) error {
	t.Helper()
	lab, pods := newPurgeLab(t)
	pod.purgePods = pods
	lab.adapter.SetPodStreamer(pod)
	lab.adapter.replayPurgeEvery = time.Hour
	lab.adapter.replayLookEvery = 2 * time.Millisecond
	lab.adapter.replayStallLimit = testStallLimit
	lab.adapter.replayExecLimit = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := lab.adapter.replayTail(ctx, mysqlSourceNS, mysqlSourceProject, &mysqlTail{stopAt: at(13, 0)})
	if ctx.Err() != nil {
		t.Fatalf("the replay was still waited for after 5s: %v", err)
	}
	return err
}

func TestMySQLReplayEndsOnTheScriptsWordWhileItsStreamStaysOpen(t *testing.T) {
	pod := &watchedPod{says: always("state=ok\n")}
	if err := watchedReplay(t, pod); err != nil {
		t.Fatalf("a script that succeeded: %v", err)
	}
	if replays, kills := pod.counts(); replays != 1 || kills != 0 {
		t.Fatalf("replayed %d times, stopped %d times", replays, kills)
	}
}

func TestMySQLReplayFailsWhereTheScriptDidNotSayItSucceeded(t *testing.T) {
	closed := func(context.Context) error { return nil }
	broken := func(context.Context) error { return errors.New("connection reset by peer") }
	for name, pod := range map[string]*watchedPod{
		"the script failed, the stream stays open": {says: always("state=failed\n")},
		"the script failed and the stream says so": {says: always("state=failed\n"), stream: broken},
		"a lost connection reads as a clean end":   {says: always("state=gone\n"), stream: closed},
		"a clean end and no trace of the script":   {says: always("state=absent\n"), stream: closed},
		"the exec never reached the pod":           {says: always("state=absent\n"), stream: broken},
		"the script died without a word":           {says: always("state=gone\n")},
		"an answer that is none of the known ones": {says: always("sh: not found\n"), stream: closed},
		"the pod's traces vanished part way through": {says: func(n int) (string, error) {
			if n == 1 {
				return "state=running\n1\n", nil
			}
			return "state=absent\n", nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			err := watchedReplay(t, pod)
			if err == nil {
				t.Fatal("reported as replayed")
			}
			// The script is stopped after every failure: it may have turned events off and not back on.
			if replays, kills := pod.counts(); replays != 1 || kills != 1 {
				t.Fatalf("replayed %d times, stopped %d times", replays, kills)
			}
		})
	}
}

func TestMySQLReplayThatStopsMovingIsStoppedAndSaidSo(t *testing.T) {
	for name, says := range map[string]func(int) (string, error){
		"running and nothing moves": always("state=running\nsame\n"),
		"the pod cannot be asked": func(int) (string, error) {
			return "", errors.New("error dialing backend")
		},
	} {
		t.Run(name, func(t *testing.T) {
			pod := &watchedPod{says: says}
			err := watchedReplay(t, pod)
			if !errors.Is(err, ErrReplayStalled) {
				t.Fatalf("got %v, want the stalled replay", err)
			}
			if replays, kills := pod.counts(); replays != 1 || kills != 1 {
				t.Fatalf("replayed %d times, stopped %d times", replays, kills)
			}
		})
	}
}

func TestMySQLReplayThatMovesIsNeverCut(t *testing.T) {
	var began time.Time
	pod := &watchedPod{says: func(n int) (string, error) {
		if n == 1 {
			began = time.Now()
		}
		if time.Since(began) > 6*testStallLimit {
			return "state=ok\n", nil
		}
		return fmt.Sprintf("state=running\n%d\n", n), nil
	}}
	if err := watchedReplay(t, pod); err != nil {
		t.Fatalf("a replay that moved on for six stall limits: %v", err)
	}
}

// A query that fails now and then is no movement, and what the processes do counts without it.
func TestMySQLReplayLooksWithoutTheServersAnswer(t *testing.T) {
	idle := &watchedPod{says: func(n int) (string, error) {
		if n%2 == 0 {
			return "state=running\nread 1\n", nil
		}
		return "state=running\nread 1\n" + mysqlReplayServerPart + "rows 1\n", nil
	}}
	if err := watchedReplay(t, idle); !errors.Is(err, ErrReplayStalled) {
		t.Fatalf("answers that come and go: %v, want the stalled replay", err)
	}
	var began time.Time
	busy := &watchedPod{says: func(n int) (string, error) {
		if n == 1 {
			began = time.Now()
		}
		if time.Since(began) > 3*testStallLimit {
			return "state=ok\n", nil
		}
		return fmt.Sprintf("state=running\nread %d\n", n), nil
	}}
	if err := watchedReplay(t, busy); err != nil {
		t.Fatalf("processes that move while the server does not answer: %v", err)
	}
}

// Where the restore itself is ended, the script is left to finish and to put back what it changed.
func TestMySQLReplayLeavesTheScriptToItselfWhenTheCallerEnds(t *testing.T) {
	pod := &watchedPod{says: always("state=running\n1\n")}
	adapter := &MySQLBackupAdapter{streamer: pod, replayLookEvery: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := adapter.followReplay(ctx, replayWatch{}, &replayExec{done: make(chan struct{})})
	if _, kills := pod.counts(); !errors.Is(err, context.Canceled) || kills != 0 {
		t.Fatalf("stopped %d times: %v", kills, err)
	}
}

// The stream ended, cleanly or not, while the script goes on in the pod: it is waited for, not started again.
func TestMySQLReplayOutlivesItsStream(t *testing.T) {
	for name, end := range map[string]error{"cleanly": nil, "with an error": errors.New("connection reset by peer")} {
		t.Run(name, func(t *testing.T) {
			pod := &watchedPod{stream: func(context.Context) error { return end }, says: func(n int) (string, error) {
				if n < 5 {
					return fmt.Sprintf("state=running\n%d\n", n), nil
				}
				return "state=ok\n", nil
			}}
			if err := watchedReplay(t, pod); err != nil {
				t.Fatalf("the script succeeded: %v", err)
			}
			if replays, kills := pod.counts(); replays != 1 || kills != 0 {
				t.Fatalf("replayed %d times, stopped %d times", replays, kills)
			}
		})
	}
}

// The purge beside the replay runs over the same kind of exec, so it must not be able to hold the restore either.
func TestMySQLReplayIsNotHeldByAPurgeThatNeverAnswers(t *testing.T) {
	pod := &watchedPod{says: always("state=ok\n"), purgeHangs: true}
	if err := watchedReplay(t, pod); err != nil {
		t.Fatal(err)
	}
}

// Whoever restores is told that the replay stopped and what works instead, never a pod's words.
func TestAStalledReplayIsSaidToTheCustomer(t *testing.T) {
	err := fmt.Errorf("replace database: %w", fmt.Errorf("%w: pod mysql-0", ErrReplayStalled))
	said := publicRestoreFailure(failRestore(context.Background(), provisioner.NewProvisionContext(nil, nil), nil,
		&domain.DatabaseInstance{ProjectID: "copy"}, err))
	if said != ErrReplayStalled.Error() || !strings.Contains(said, "choose the time of a backup") {
		t.Fatalf("a restore into a new project says %q", said)
	}
}
