package service

import (
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

var errUnknownThread = errors.New("ERROR 1094 (HY000): Unknown thread id")

var killedID = regexp.MustCompile(`KILL (\d+)`)

// sessionPods is a server with open sessions, answering a batch as the mysql client does without
// --force: in order, stopping at the first statement that fails.
type sessionPods struct {
	*guardPods
	open, listed []string
	lists        int
	// stays is a session no KILL removes, gone one that ends by itself right after it is first listed,
	// and reconnects a client that opens a new session before every list.
	stays, gone string
	reconnects  bool
	// raced is a session that ends between the guarded KILL's check and the KILL itself.
	raced string
}

func (p *sessionPods) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if stdin == nil {
		return p.guardPods.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
	}
	content, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	statements := string(content)
	return answerWithEndRow(cmd, strings.NewReader(statements), stdout, func(_ io.Reader, out io.Writer) error {
		if strings.Contains(statements, "processlist") {
			return p.list(out)
		}
		if !strings.Contains(statements, "KILL") {
			return p.guardPods.answer(cmd, strings.NewReader(statements), out)
		}
		return p.kill(statements)
	})
}

func (p *sessionPods) list(out io.Writer) error {
	p.lists++
	if p.reconnects {
		p.open = append(p.open, strings.Repeat("9", p.lists))
	}
	p.listed = slices.Clone(p.open)
	_, err := io.WriteString(out, strings.Join(p.open, "\n")+"\n")
	if i := slices.Index(p.open, p.gone); i >= 0 {
		p.open = slices.Delete(p.open, i, i+1)
	}
	return err
}

func (p *sessionPods) kill(statements string) error {
	guarded := strings.Contains(statements, "IF(EXISTS")
	for _, match := range killedID.FindAllStringSubmatch(statements, -1) {
		i := slices.Index(p.open, match[1])
		if i >= 0 && match[1] == p.raced {
			p.open = slices.Delete(p.open, i, i+1)
			return errUnknownThread
		}
		switch {
		case i < 0 && !guarded:
			return errUnknownThread
		case i >= 0 && match[1] != p.stays:
			p.open = slices.Delete(p.open, i, i+1)
		}
	}
	return nil
}

func heldSessionLab(t *testing.T, pods *sessionPods) (*mysqlGuardLab, error) {
	t.Helper()
	lab := newMySQLGuardLab(t)
	pods.guardPods = lab.pods
	lab.guard.adapter.SetPodStreamer(pods)
	lab.pods.data = 6 * gib
	var err error
	for range 2 {
		lab.clock = lab.clock.Add(DiskGuardInterval)
		err = lab.guard.Check(context.Background(), lab.inst)
	}
	return lab, err
}

func (l *mysqlGuardLab) writersEnded() bool {
	state, _ := k8s.ReadDiskReadOnly(l.mock.CRDs[sourceClusterKey])
	return state.WritersEnded
}

// A session that ended between the list and its KILL must not leave the later ones alive.
func TestMySQLGuardEndsTheSessionsAfterOneThatLeftByItself(t *testing.T) {
	pods := &sessionPods{open: []string{"41", "42", "43"}, gone: "41"}
	lab, err := heldSessionLab(t, pods)
	if err != nil || len(pods.open) != 0 || !lab.writersEnded() {
		t.Fatalf("err %v, still open %v, writers ended %v", err, pods.open, lab.writersEnded())
	}
}

// A session that outlasts every try is not recorded as ended, and the tries are bounded.
func TestMySQLGuardDoesNotRecordASurvivingSessionAsEnded(t *testing.T) {
	pods := &sessionPods{open: []string{"41", "42"}, stays: "42"}
	lab, err := heldSessionLab(t, pods)
	if err == nil || lab.writersEnded() || pods.lists > 20 {
		t.Fatalf("err %v, writers ended %v after %d lists", err, lab.writersEnded(), pods.lists)
	}
}

// Sessions opened after the rights were taken away cannot write, so a client that reconnects all the
// time does not keep the hold unfinished, and they are not ended.
func TestMySQLGuardLeavesSessionsOpenedAfterTheRevoke(t *testing.T) {
	pods := &sessionPods{open: []string{"41", "42"}, reconnects: true}
	lab, err := heldSessionLab(t, pods)
	if err != nil || !lab.writersEnded() {
		t.Fatalf("err %v, writers ended %v, open %v", err, lab.writersEnded(), pods.open)
	}
	if slices.Contains(pods.open, "41") || slices.Contains(pods.open, "42") || len(pods.open) == 0 {
		t.Fatalf("open %v", pods.open)
	}
}

// The guarded KILL can still lose the race; the ones after it are ended on the next try.
func TestMySQLGuardTriesAgainWhenAKillLosesTheRace(t *testing.T) {
	pods := &sessionPods{open: []string{"41", "42", "43"}, raced: "41"}
	lab, err := heldSessionLab(t, pods)
	if err != nil || len(pods.open) != 0 || !lab.writersEnded() {
		t.Fatalf("err %v, still open %v, writers ended %v", err, pods.open, lab.writersEnded())
	}
}
