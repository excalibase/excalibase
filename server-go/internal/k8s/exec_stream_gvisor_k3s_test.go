//go:build live

package k8s

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// The disk and build pods run under gVisor, which has its own /dev/fd and pipes: the stream wrapper is checked
// there too, as a user that owns nothing on a read-only root.
func TestK3sStreamWrapperUnderGVisor(t *testing.T) {
	g := startGVisorK3s(t, gvisorPlatformSystrap)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	runtimeClass, user, readOnly := gvisorRuntimeClass, int64(65534), true
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "reader", Namespace: "default"},
		Spec: corev1.PodSpec{RuntimeClassName: &runtimeClass, Containers: []corev1.Container{{
			Name: "reader", Image: testimages.Busybox136, Command: []string{"sleep", "3600"},
			SecurityContext: &corev1.SecurityContext{RunAsUser: &user, ReadOnlyRootFilesystem: &readOnly},
		}}},
	}
	waitForStreamPod(t, "the pod is created", func() bool {
		_, err := g.clientset.CoreV1().Pods("default").Create(ctx, pod, metav1.CreateOptions{})
		return err == nil
	})
	waitForStreamPod(t, "the pod runs", func() bool {
		got, err := g.clientset.CoreV1().Pods("default").Get(ctx, pod.Name, metav1.GetOptions{})
		return err == nil && got.Status.Phase == corev1.PodRunning
	})
	got := &slowSink{pause: time.Millisecond}
	err := g.client.StreamExecInPod(ctx, "default", "reader", "reader", []string{"head", "-c", "67108864", "/dev/zero"}, nil, got)
	if err != nil || got.n != 64<<20 {
		t.Fatalf("%d bytes, %v", got.n, err)
	}
}
