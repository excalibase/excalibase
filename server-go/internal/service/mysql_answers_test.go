package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// shortAnswers ends the answer to one query early and reports success, as a command fed by stdin
// can (EXC-1283). keep is how many bytes arrive.
type shortAnswers struct {
	*fakeMOCOPods
	query string
	keep  int
	full  int
}

func (s *shortAnswers) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if cmd[0] != "mysql" {
		return s.fakeMOCOPods.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
	}
	statements, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	var answer bytes.Buffer
	if err := s.fakeMOCOPods.StreamExecInPod(ctx, namespace, pod, container, cmd, bytes.NewReader(statements), &answer); err != nil {
		return err
	}
	out := answer.Bytes()
	if strings.Contains(string(statements), s.query) {
		s.full = len(out)
		out = out[:min(s.keep, len(out))]
	}
	_, err = stdout.Write(out)
	return err
}

// Cut anywhere, at a row's end or inside one, an answer says nothing: no loss, no mark.
func TestMySQLShipReadsAShortAnswerAsUnknown(t *testing.T) {
	for _, query := range []string{"SHOW BINARY LOGS", "gtid_executed", "WAIT_FOR_EXECUTED_GTID_SET", "FLUSH BINARY LOGS"} {
		t.Run(query, func(t *testing.T) {
			keep := 0
			for shipCutAt(t, query, keep) {
				keep++
			}
		})
	}
}

// shipCutAt ships with the answer to query cut after keep bytes, twice and further apart than a
// pass, and says whether that left anything out.
func shipCutAt(t *testing.T, query string, keep int) bool {
	t.Helper()
	lab := newMySQLShipLab(t)
	short := &shortAnswers{fakeMOCOPods: lab.pods, query: query, keep: keep}
	lab.adapter.SetPodStreamer(short)
	for range 2 {
		err := lab.adapter.ShipBinlogs(context.Background(), lab.source)
		lab.now = lab.now.Add(2 * time.Minute)
		if keep >= short.full {
			if err != nil {
				t.Fatalf("the whole answer: %v", err)
			}
			return false
		}
		if err == nil || errors.Is(err, errBinlogLost) {
			t.Fatalf("%d of %d bytes: %v", keep, short.full, err)
		}
	}
	for _, key := range lab.store.remaining() {
		if strings.HasPrefix(key, lab.shipped()) {
			t.Fatalf("%d bytes of the answer: stored %s", keep, key)
		}
	}
	return true
}

// One list without the file is not enough to call it lost.
func TestMySQLShipCallsAFileLostOnlyAfterTwoLists(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.pods.oldest = 5
	err := lab.adapter.ShipBinlogs(context.Background(), lab.source)
	if err == nil || errors.Is(err, errBinlogLost) {
		t.Fatalf("first list: %v", err)
	}
	if err := lab.adapter.ShipBinlogs(context.Background(), lab.source); errors.Is(err, errBinlogLost) {
		t.Fatalf("a second list in the same pass: %v", err)
	}
	lab.now = lab.now.Add(time.Minute)
	if err := lab.adapter.ShipBinlogs(context.Background(), lab.source); !errors.Is(err, errBinlogLost) {
		t.Fatalf("a pass later: %v", err)
	}
}
