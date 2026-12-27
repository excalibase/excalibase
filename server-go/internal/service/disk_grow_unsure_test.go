package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1244: a Postgres disk growth whose write fails is judged by what the cluster holds, so the record is
// never smaller than the disk.

var errGrowTimeout = errors.New("the write timed out")

type unsureKube struct {
	*k8s.MockClient
	taken, unreadable, gone bool
}

func (u *unsureKube) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	if u.taken {
		if err := u.MockClient.UpdateCRD(ctx, gvr, namespace, obj); err != nil {
			return err
		}
	}
	u.gone = u.unreadable
	return errGrowTimeout
}

func (u *unsureKube) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	if u.gone {
		return nil, errGrowTimeout
	}
	return u.MockClient.GetCRD(ctx, gvr, namespace, name)
}

func TestPostgresDiskGrowWithAnUnsureWrite(t *testing.T) {
	cases := map[string]struct {
		taken, unreadable, ok bool
		record                string
	}{
		"taken":                         {taken: true, ok: true, record: "5Gi"},
		"not taken":                     {record: "2Gi"},
		"taken, no answer after it":     {taken: true, unreadable: true, record: "5Gi"},
		"not taken, no answer after it": {unreadable: true, record: "5Gi"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store, mock := setupClusterChangeTest(t)
			svc.k8sClient = &unsureKube{MockClient: mock, taken: tc.taken, unreadable: tc.unreadable}
			err := svc.ResizeStorage(context.Background(), testOpsDB, "5Gi")
			if (err == nil) != tc.ok {
				t.Errorf("err = %v", err)
			}
			if inst, _ := store.FindByProjectID(testOpsDB); inst.StorageSize != tc.record {
				t.Errorf("recorded disk %s, want %s", inst.StorageSize, tc.record)
			}
		})
	}
}
