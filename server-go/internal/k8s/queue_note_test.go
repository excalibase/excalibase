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
