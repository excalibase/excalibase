package k8s

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// EXC-1600: CloudNativePG acts on a change of a Secret it does not own only when the Secret is labelled.
func TestUpdateReloadedSecret_LabelsItInTheSameWrite(t *testing.T) {
	owned := ownedSecret("r-source-ca")
	owned.Labels = map[string]string{"kept": "yes"}
	clientset := fake.NewSimpleClientset(owned)
	client := &Client{clientset: clientset}
	if err := client.UpdateReloadedSecret(context.Background(), "ns", "r-source-ca", map[string][]byte{"ca.crt": []byte("lasting")}); err != nil {
		t.Fatal(err)
	}
	got, err := clientset.CoreV1().Secrets("ns").Get(context.Background(), "r-source-ca", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Data["ca.crt"]) != "lasting" || got.Labels["cnpg.io/reload"] != "true" {
		t.Errorf("data %q, labels %v", got.Data["ca.crt"], got.Labels)
	}
	if got.Labels["kept"] != "yes" || len(got.OwnerReferences) != 1 {
		t.Errorf("its metadata was lost: %+v", got.ObjectMeta)
	}
	writes := 0
	for _, action := range clientset.Actions() {
		if action.GetVerb() != "get" {
			writes++
		}
	}
	if writes != 1 {
		t.Errorf("%d writes, want one", writes)
	}
}

func TestUpdateSecret_AsksForNoReload(t *testing.T) {
	clientset := fake.NewSimpleClientset(ownedSecret("plain"))
	if err := (&Client{clientset: clientset}).UpdateSecret(context.Background(), "ns", "plain", map[string][]byte{"k": []byte("v")}); err != nil {
		t.Fatal(err)
	}
	got, err := clientset.CoreV1().Secrets("ns").Get(context.Background(), "plain", metav1.GetOptions{})
	if err != nil || string(got.Data["k"]) != "v" || len(got.Labels) != 0 {
		t.Errorf("secret %+v, %v", got, err)
	}
}

// A promotion or a deletion takes the Secret away, also between the read and the write.
func TestUpdateReloadedSecret_NeverMakesAMissingSecret(t *testing.T) {
	for name, clientset := range map[string]*fake.Clientset{
		"gone before the read":  fake.NewSimpleClientset(),
		"gone before the write": fake.NewSimpleClientset(ownedSecret("r-source-ca")),
	} {
		t.Run(name, func(t *testing.T) {
			clientset.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				return false, nil, clientset.Tracker().Delete(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, "ns", "r-source-ca")
			})
			err := (&Client{clientset: clientset}).UpdateReloadedSecret(context.Background(), "ns", "r-source-ca", map[string][]byte{"ca.crt": []byte("x")})
			if !apierrors.IsNotFound(err) {
				t.Fatalf("err = %v, want not found", err)
			}
			left, err := clientset.CoreV1().Secrets("ns").List(context.Background(), metav1.ListOptions{})
			if err != nil || len(left.Items) != 0 {
				t.Errorf("the Secret was made again: %v, %v", left.Items, err)
			}
		})
	}
}

// The double answers as the cluster does.
func TestMockUpdateReloadedSecret(t *testing.T) {
	mock := NewMockClient()
	data := map[string][]byte{"ca.crt": []byte("x")}
	if err := mock.UpdateReloadedSecret(context.Background(), "ns", "s", data); !apierrors.IsNotFound(err) {
		t.Errorf("missing: %v", err)
	}
	mock.Secrets["ns/s"] = map[string][]byte{}
	mock.UpdateSecretError = apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, "s", nil)
	if err := mock.UpdateReloadedSecret(context.Background(), "ns", "s", data); !apierrors.IsConflict(err) || len(mock.Secrets["ns/s"]) != 0 {
		t.Errorf("refused: %v, %v", err, mock.Secrets["ns/s"])
	}
	mock.UpdateSecretError = nil
	if err := mock.UpdateReloadedSecret(context.Background(), "ns", "s", data); err != nil || string(mock.Secrets["ns/s"]["ca.crt"]) != "x" {
		t.Errorf("written: %v, %v", err, mock.Secrets["ns/s"])
	}
}
