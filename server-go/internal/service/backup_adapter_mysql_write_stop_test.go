package service

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
)

// EXC-1219: MOCO's backup dumps a replica when there is one. Writes are only
// safe in the copy once every replica holds them.

type replicaPods struct {
	mu sync.Mutex
	// behind is the replica that never catches up.
	behind string
	waited []string
}

func (p *replicaPods) StreamExecInPod(_ context.Context, _, pod, _ string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	return answerWithEndRow(cmd, stdin, stdout, func(statements io.Reader, out io.Writer) error {
		return p.answer(pod, statements, out)
	})
}

func (p *replicaPods) answer(pod string, stdin io.Reader, stdout io.Writer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	raw, _ := io.ReadAll(stdin)
	answer := ""
	switch input := string(raw); {
	case strings.Contains(input, "WAIT_FOR_EXECUTED_GTID_SET"):
		p.waited = append(p.waited, pod)
		answer = "0\n"
		if pod == p.behind {
			answer = "1\n"
		}
	case strings.Contains(input, "@@GLOBAL.gtid_executed"):
		answer = serverA + ":1-9,\\n" + serverB + ":1-2\n"
	case strings.Contains(input, "SET GLOBAL super_read_only = ON"):
		answer = "1\n"
	}
	_, err := io.WriteString(stdout, answer)
	return err
}

func TestWriteStop_MySQLWaitsForEveryReplica(t *testing.T) {
	for name, behind := range map[string]string{"caught up": "", "one behind": "moco-proj1-mysql-2"} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			pods := &replicaPods{behind: behind}
			lab.adapter.SetPodStreamer(pods)

			err := lab.adapter.StopWrites(context.Background(), lab.source)

			if (err != nil) != (behind != "") {
				t.Fatalf("StopWrites = %v", err)
			}
			if len(pods.waited) == 0 {
				t.Fatalf("no replica was asked")
			}
			if behind == "" && len(pods.waited) != 2 {
				t.Errorf("waited on %v, want both replicas", pods.waited)
			}
		})
	}
}
