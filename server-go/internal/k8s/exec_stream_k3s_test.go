//go:build integration

package k8s

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go/modules/k3s"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/k3smirror"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1283 on a real cluster: the runtime closes an exec when the command exits and drops what a slow reader has
// not taken (kubernetes#142376). The plain exec may lose bytes; StreamExecInPod must deliver them all, or fail.
func TestK3sStreamedOutputArrivesWholeForASlowReader(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if err := imagepull.EnsureLocal(ctx, testimages.K3S1316); err != nil {
		t.Fatalf("pre-pull k3s: %v", err)
	}
	container, err := containerstart.Start(ctx, func() (*k3s.K3sContainer, error) {
		return k3s.Run(ctx, testimages.K3S1316, k3smirror.Option())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("k3s start: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	kubeconfig, err := container.GetKubeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{clientset: clientset, restConfig: config}
	runSleeper(t, ctx, clientset)

	const size = 64 << 20
	command := []string{"head", "-c", "67108864", "/dev/zero"}
	for _, pause := range []time.Duration{0, time.Millisecond, 5 * time.Millisecond} {
		for run := range 3 {
			plain, err := client.executor("default", "source", "source", command, false)
			if err != nil {
				t.Fatal(err)
			}
			bare := &slowSink{pause: pause}
			bareErr := plain.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: bare, Stderr: io.Discard})
			whole := &slowSink{pause: pause}
			started := time.Now()
			err = client.StreamExecInPod(ctx, "default", "source", "source", command, nil, whole)
			t.Logf("pause %s run %d: plain exec lost %d (%v); wrapped lost %d in %s (%v)",
				pause, run, size-bare.n, bareErr, size-whole.n, time.Since(started).Round(time.Millisecond), err)
			if err != nil || whole.n != size {
				t.Errorf("pause %s: %d of %d bytes, %v", pause, whole.n, size, err)
			}
		}
	}
}

func runSleeper(t *testing.T, ctx context.Context, clientset kubernetes.Interface) {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "source"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "source", Image: testimages.Busybox136, Command: []string{"sleep", "3600"},
		}}},
	}
	waitForStreamPod(t, "the pod is created", func() bool {
		_, err := clientset.CoreV1().Pods("default").Create(ctx, pod, metav1.CreateOptions{})
		return err == nil
	})
	waitForStreamPod(t, "the pod runs", func() bool {
		got, err := clientset.CoreV1().Pods("default").Get(ctx, pod.Name, metav1.GetOptions{})
		return err == nil && got.Status.Phase == corev1.PodRunning
	})
}
