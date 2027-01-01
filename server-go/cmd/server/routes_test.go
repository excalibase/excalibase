package main

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/k8s"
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

// Without the right to the note nothing could be removed any more, so that server does not start. A cluster that does not
// answer is no reason: it is asked again before every claim.
func TestOnlyARefusedNoteStopsTheStart(t *testing.T) {
	for name, c := range map[string]struct {
		answer error
		stops  bool
	}{
		"no right":   {apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, k8s.QueueNoteName, errors.New("no right")), true},
		"no answer":  {errors.New("connection refused"), false},
		"shuts down": {apierrors.NewServiceUnavailable("shuts down"), false},
	} {
		client := fake.NewClientset()
		client.PrependReactor("get", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, c.answer
		})
		gate := queueGate(config.AppConfig{PodNamespace: "ours"}, nil, k8s.NewClientFromInterfaces(client, nil))
		if err := noteRefused(context.Background(), gate); (err != nil) != c.stops {
			t.Errorf("%s: %v", name, err)
		}
	}
}
