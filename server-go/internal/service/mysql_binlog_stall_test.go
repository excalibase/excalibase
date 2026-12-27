package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// pausingStore stops taking one log's upload for longer than the limit, then asks for more, as an
// upload whose parts all wait on a slow store does.
type pausingStore struct {
	*fakeShipStore
	pauses string
	pause  time.Duration
}

func (s *pausingStore) Upload(ctx context.Context, bucket, key string, body io.Reader) (int64, error) {
	if s.pauses != "" && strings.Contains(key, s.pauses) {
		if _, err := body.Read(make([]byte, 1)); err != nil {
			return 0, err
		}
		time.Sleep(s.pause)
	}
	return s.fakeShipStore.Upload(ctx, bucket, key, body)
}

// silentPods stops sending one log: the read in the pod gives nothing until it is given up.
type silentPods struct {
	*fakeMOCOPods
	silent string
}

func (p *silentPods) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if p.silent != "" && cmd[0] == "tail" && strings.HasSuffix(cmd[len(cmd)-1], p.silent) {
		<-ctx.Done()
		return ctx.Err()
	}
	return p.fakeMOCOPods.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
}

// An upload that is given up for standing still says so, and which side stood; the log stays where it
// was, uncounted, and the next pass sends it.
func TestMySQLShipSaysWhichSideStoodStillAndSendsTheLogAgain(t *testing.T) {
	for _, test := range []struct {
		name, says string
		trouble    func(lab *mysqlShipLab) (mend func())
	}{
		{"the store", "the store took nothing", func(lab *mysqlShipLab) func() {
			store := &pausingStore{fakeShipStore: lab.store, pauses: "binlog.000004", pause: 500 * time.Millisecond}
			lab.adapter.openStore = func(context.Context, *domain.S3Credentials) (ObjectDeleter, error) { return store, nil }
			return func() { store.pauses = "" }
		}},
		{"the pod", "the pod sent nothing", func(lab *mysqlShipLab) func() {
			pods := &silentPods{fakeMOCOPods: lab.pods, silent: "binlog.000004"}
			lab.adapter.SetPodStreamer(pods)
			return func() { pods.silent = "" }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.adapter.storeStallLimit = 100 * time.Millisecond
			mend := test.trouble(lab)

			err := lab.adapter.ShipBinlogs(context.Background(), lab.source)

			if !errors.Is(err, errStoodStill) || !strings.Contains(err.Error(), test.says) {
				t.Fatalf("ShipBinlogs = %v, want it to say %q", err, test.says)
			}
			// It is the run's first log: nothing at all may be counted.
			if mark, err := lab.adapter.shipMarkOf(context.Background(), lab.store, "", lab.shipped()); err != nil || mark != nil {
				t.Fatalf("a log that was not sent is counted: %+v %v", mark, err)
			}
			mend()
			lab.ship(t)
			if mark := lab.mark(t); mark.NextBinlog <= "binlog.000004" {
				t.Fatalf("the next pass did not send it: %+v", mark)
			}
		})
	}
}
