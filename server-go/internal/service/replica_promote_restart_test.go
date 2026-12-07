package service

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

// EXC-956, found on a real cluster: CloudNativePG restarts the database once more after the cluster is switched off
// replica mode, so the first statements that follow can meet "the database system is shutting down". That is a
// moment, not a failure: the promotion waits it out instead of ending as unfinished.
func TestPromoteReplica_WaitsOutTheRestartThatFollowsTheSwitch(t *testing.T) {
	for _, restarting := range []string{"the database system is shutting down", "the database system is starting up", "the database system is not yet accepting connections", `unable to upgrade connection: container not found ("postgres")`} {
		t.Run(restarting, func(t *testing.T) {
			p := newPromotable(t)
			var refused atomic.Int32
			p.kube.ExecAnswerStdin = func(stdin string) (string, error) {
				if strings.Contains(stdin, "rolreplication") && refused.Add(1) <= 2 {
					return "", errors.New("exec: command terminated with exit code 2 (stderr: psql: error: FATAL:  " + restarting + ")")
				}
				return "", nil
			}
			if _, err := p.promote(t); err != nil {
				t.Fatalf("the promotion ended on a restart that passes: %v", err)
			}
			if refused.Load() < 3 {
				t.Errorf("the statement ran %d times: it was not retried", refused.Load())
			}
		})
	}
}

func TestPromoteReplica_DoesNotRetryAnErrorThatIsNotARestart(t *testing.T) {
	p := newPromotable(t)
	var tried atomic.Int32
	p.kube.ExecAnswerStdin = func(stdin string) (string, error) {
		if strings.Contains(stdin, "rolreplication") {
			tried.Add(1)
			return "", errors.New(`psql: ERROR:  permission denied for table pg_authid`)
		}
		return "", nil
	}
	if _, err := p.promote(t); err == nil {
		t.Fatal("a refusal that is not a restart was swallowed")
	}
	if tried.Load() != 1 {
		t.Errorf("the statement ran %d times, want 1", tried.Load())
	}
}
