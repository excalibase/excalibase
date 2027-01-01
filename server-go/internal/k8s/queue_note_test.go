package k8s

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestTheQueuesNoteInTheCluster(t *testing.T) {
	ctx, client := context.Background(), fake.NewClientset()
	note := QueueNote{Client: client, Namespace: "ours", Missing: -1}
	see := func(want int64) {
		t.Helper()
		if got, err := note.Seen(ctx); err != nil || got != want {
			t.Errorf("seen %d, %v, want %d", got, err, want)
		}
	}
	see(-1)
	for _, step := range [][2]int64{{0, 0}, {7, 7}, {5, 7}, {9, 9}} {
		if err := note.Raise(ctx, step[0]); err != nil {
			t.Fatal(err)
		}
		see(step[1])
	}
	// another server writes 20 between our read and our write: Kubernetes refuses ours, and the higher one stays
	first := true
	client.PrependReactor("update", "configmaps", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if !first {
			return false, nil, nil
		}
		first = false
		other := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: QueueNoteName, Namespace: "ours"}, Data: map[string]string{"number": "20"}}
		_ = client.Tracker().Update(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}, other, "ours")
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, QueueNoteName, errors.New("changed"))
	})
	if err := note.Raise(ctx, 12); err != nil {
		t.Fatal(err)
	}
	see(20)
}

func TestAQueuesNoteThatCannotBeReadIsNeverMissing(t *testing.T) {
	ctx := context.Background()
	for name, data := range map[string]string{"empty": "", "a word": "many", "below zero": "-1"} {
		note := QueueNote{Client: fake.NewClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: QueueNoteName, Namespace: "ours"}, Data: map[string]string{"number": data}}), Namespace: "ours", Missing: -1}
		if n, err := note.Seen(ctx); err == nil {
			t.Errorf("%s: seen %d", name, n)
		}
		if err := note.Raise(ctx, 5); err == nil {
			t.Errorf("%s: written over", name)
		}
	}
	client := fake.NewClientset()
	client.PrependReactor("*", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, QueueNoteName, errors.New("no right"))
	})
	note := QueueNote{Client: client, Namespace: "ours", Missing: -1}
	if _, err := note.Seen(ctx); err == nil {
		t.Error("forbidden counts as missing")
	}
	if err := note.Raise(ctx, 1); err == nil {
		t.Error("forbidden counts as written")
	}
}

// isATry says whether the request asks the cluster to change nothing.
func isATry(action clienttesting.Action) bool {
	var dry []string
	switch a := action.(type) {
	case clienttesting.CreateActionImpl:
		dry = a.CreateOptions.DryRun
	case clienttesting.UpdateActionImpl:
		dry = a.UpdateOptions.DryRun
	}
	return len(dry) == 1 && dry[0] == metav1.DryRunAll
}

// The try at the start asks for both rights, to make the note and to change it, and does neither.
func TestTheTryToWriteTheNoteChangesNothing(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		verb    string
		answer  error
		refused bool
	}{
		"all well":              {verb: "none"},
		"may not make it":       {"create", apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, QueueNoteName, errors.New("no right")), true},
		"may not change it":     {"update", apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, QueueNoteName, errors.New("no right")), true},
		"it is there already":   {"create", apierrors.NewAlreadyExists(schema.GroupResource{Resource: "configmaps"}, QueueNoteName), false},
		"it is not there":       {"update", apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, QueueNoteName), false},
		"another just wrote it": {"update", apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, QueueNoteName, errors.New("changed")), false},
	} {
		client, tried := fake.NewClientset(), 0
		client.PrependReactor("*", "configmaps", func(action clienttesting.Action) (bool, runtime.Object, error) {
			if tried++; !isATry(action) {
				t.Errorf("%s: %s is no try", name, action.GetVerb())
			}
			if action.GetVerb() == c.verb {
				return true, nil, c.answer
			}
			return true, &corev1.ConfigMap{}, nil
		})
		err := QueueNote{Client: client, Namespace: "ours", Missing: -1}.MayWrite(ctx)
		if (err != nil) != c.refused || apierrors.IsForbidden(err) != c.refused {
			t.Errorf("%s: %v", name, err)
		}
		if want := 2; tried != want && c.verb != "create" {
			t.Errorf("%s: %d tries", name, tried)
		}
	}
}
