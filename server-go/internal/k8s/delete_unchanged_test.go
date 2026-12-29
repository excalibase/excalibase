package k8s

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// EXC-1395: the delete names the identity and version it was read at.
func TestClientDeleteCRDUnchanged(t *testing.T) {
	read := &unstructured.Unstructured{}
	read.SetName("c1")
	read.SetUID("uid-1")
	read.SetResourceVersion("7")
	refused := errors.New("refused")
	answers := map[string]struct {
		answer error
		want   error
	}{
		"deleted": {},
		"gone":    {answer: apierrors.NewNotFound(schema.GroupResource{}, "c1")},
		"refused": {answer: refused, want: refused},
	}
	for name, c := range answers {
		t.Run(name, func(t *testing.T) {
			dynamic := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			var asked k8stesting.DeleteActionImpl
			dynamic.PrependReactor("delete", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
				asked, _ = action.(k8stesting.DeleteActionImpl)
				return true, nil, c.answer
			})
			client := &Client{dynamicClient: dynamic}
			err := client.DeleteCRDUnchanged(context.Background(), MOCOClusterGVR, "ns", read)
			if !errors.Is(err, c.want) {
				t.Fatalf("answer %v", err)
			}
			held := asked.DeleteOptions.Preconditions
			if held == nil || *held.UID != "uid-1" || *held.ResourceVersion != "7" {
				t.Fatalf("preconditions %+v", held)
			}
		})
	}
}
