package k8s

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func ownPod(owners ...metav1.OwnerReference) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "provisioning-abc-1", Namespace: "platform", OwnerReferences: owners}}
}

func ownReplicaSet(revision string) *appsv1.ReplicaSet {
	controller := true
	return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "provisioning-abc", Namespace: "platform",
		Annotations:     map[string]string{"deployment.kubernetes.io/revision": revision},
		OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "provisioning", UID: "dep-uid", Controller: &controller}}}}
}

// EXC-1290: the release is the revision of the pod's own ReplicaSet within its own Deployment, so an upgrade
// that changes nothing in the pod changes nothing, and a new install is another one.
func TestOwnReleaseIsTheReplicaSetsRevision(t *testing.T) {
	controller := true
	owner := metav1.OwnerReference{Kind: "ReplicaSet", Name: "provisioning-abc", Controller: &controller}
	got, err := newFakeClient(ownPod(owner), ownReplicaSet("7")).OwnRelease(context.Background(), "platform", "provisioning-abc-1")
	if err != nil || got != (ReleaseStamp{Install: "dep-uid", Revision: 7}) {
		t.Fatalf("release %+v (%v)", got, err)
	}
	for name, tc := range map[string]struct {
		c    *Client
		fail bool
	}{
		"no pod":                {newFakeClient(), true},
		"a pod of its own":      {newFakeClient(ownPod()), false},
		"revision not a number": {newFakeClient(ownPod(owner), ownReplicaSet("x")), false},
	} {
		got, err := tc.c.OwnRelease(context.Background(), "platform", "provisioning-abc-1")
		if got.known() || (err != nil) != tc.fail {
			t.Errorf("%s: %+v (%v)", name, got, err)
		}
	}
}
