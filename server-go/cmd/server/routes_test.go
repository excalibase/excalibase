package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestTheQueuesNoteStandsWhereTheServerRuns(t *testing.T) {
	client := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	for name, c := range map[string]struct {
		cfg    config.AppConfig
		client *k8s.Client
		file   string
	}{
		"in a cluster":          {config.AppConfig{PodNamespace: "ours"}, client, ""},
		"on a single host":      {config.AppConfig{ProvisionerMode: singleHostMode, StoragePath: "/data"}, client, "/data/queue-note"},
		"no namespace of ours":  {config.AppConfig{StoragePath: "/data"}, client, "/data/queue-note"},
		"without a cluster yet": {config.AppConfig{StoragePath: "/data"}, nil, "/data/queue-note"},
	} {
		switch note := queueGate(c.cfg, nil, c.client).Witness.(type) {
		case *duework.FileNote:
			if note.Path != c.file {
				t.Errorf("%s: %s", name, note.Path)
			}
		case k8s.QueueNote:
			if c.file != "" || note.Namespace != "ours" || note.Missing != duework.WitnessMissing {
				t.Errorf("%s: %+v", name, note)
			}
		}
	}
}

// Without the right to the note, or without its folder, nothing could be removed any more, so that server does not start: also when
// the note can be read and only writing is refused. A cluster that does not answer is no reason: it is asked again before every claim.
func TestOnlyARefusedNoteStopsTheStart(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, k8s.QueueNoteName, errors.New("no right"))
	for name, c := range map[string]struct {
		verb   string
		answer error
		stops  bool
	}{
		"no right":             {"get", forbidden, true},
		"no right to make it":  {"create", forbidden, true},
		"no right to write it": {"update", forbidden, true},
		"no answer":            {"get", errors.New("connection refused"), false},
		"no answer to a write": {"update", errors.New("connection refused"), false},
		"shuts down":           {"get", apierrors.NewServiceUnavailable("shuts down"), false},
	} {
		client := fake.NewClientset()
		client.PrependReactor("*", "configmaps", func(action clienttesting.Action) (bool, runtime.Object, error) {
			if action.GetVerb() == c.verb {
				return true, nil, c.answer
			}
			return true, &corev1.ConfigMap{Data: map[string]string{"number": "0"}}, nil
		})
		gate := &duework.Gate{Store: oneDatabase{}, Witness: k8s.QueueNote{Client: client, Namespace: "ours", Missing: duework.WitnessMissing}}
		if err := noteRefused(context.Background(), gate, time.Minute); (err != nil) != c.stops {
			t.Errorf("%s: %v", name, err)
		}
	}
	here, noFolder := t.TempDir(), filepath.Join(t.TempDir(), "gone", "queue-note")
	for path, stops := range map[string]bool{filepath.Join(here, "queue-note"): false, noFolder: true} {
		gate := &duework.Gate{Store: oneDatabase{}, Witness: &duework.FileNote{Path: path}}
		if err := noteRefused(context.Background(), gate, time.Minute); (err != nil) != stops {
			t.Errorf("a file at %s: %v", path, err)
		}
	}
}

// oneDatabase is our own database: what it gave out and what it noted.
type oneDatabase struct {
	storage.RouteStore
	last, noted int64
}

func (d oneDatabase) Numbers(context.Context) (int64, int64, error) { return d.last, d.noted, nil }

// silentNote never answers, as a cluster behind a dead line.
type silentNote struct{ asked chan struct{} }

func (n silentNote) Seen(ctx context.Context) (int64, error) {
	close(n.asked)
	<-ctx.Done()
	return 0, ctx.Err()
}
func (silentNote) Raise(context.Context, int64) error { return nil }

// A note that hangs holds the start no longer than its limit, and is no reason to stop it.
func TestANoteThatHangsDoesNotHoldTheStart(t *testing.T) {
	note, ended := silentNote{asked: make(chan struct{})}, make(chan error, 1)
	go func() {
		ended <- noteRefused(context.Background(), &duework.Gate{Store: oneDatabase{}, Witness: note}, 50*time.Millisecond)
	}()
	<-note.asked
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the start still waits for the note")
	}
	if noteAtStart > time.Minute {
		t.Errorf("the real limit is %s, longer than a new server is waited for", noteAtStart)
	}
}

// A new install beside an old note, or our database from a backup: the server starts, and its first lines say what is refused and
// where staff let it go on.
func TestTheStartSaysThatTheDatabaseIsOlder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue-note")
	if err := os.WriteFile(path, []byte("7"), 0o600); err != nil {
		t.Fatal(err)
	}
	for noted, says := range map[int64]bool{0: true, 7: false} {
		var said bytes.Buffer
		log.SetOutput(&said)
		err := noteRefused(context.Background(), &duework.Gate{Store: oneDatabase{last: noted, noted: noted}, Witness: &duework.FileNote{Path: path}}, time.Minute)
		log.SetOutput(os.Stderr)
		if err != nil || strings.Contains(said.String(), "/api/admin/queue/accept") != says {
			t.Errorf("noted %d: %v, said %q", noted, err, said.String())
		}
	}
}
