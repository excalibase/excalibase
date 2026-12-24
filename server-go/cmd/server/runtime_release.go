package main

import (
	"context"
	"os"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// releaseReader is a cluster that can tell a pod its release.
type releaseReader interface {
	OwnRelease(ctx context.Context, namespace, pod string) (k8s.ReleaseStamp, error)
}

var _ releaseReader = (*k8s.Client)(nil)

// runtimeRelease reads the release the function runtimes are set by (EXC-1290); nil outside a pod.
func runtimeRelease(cluster k8s.KubeClient) handler.ReleaseSource {
	reader, ok := cluster.(releaseReader)
	namespace := os.Getenv("POD_NAMESPACE")
	pod, err := os.Hostname()
	if !ok || namespace == "" || err != nil {
		return nil
	}
	return func(ctx context.Context) (k8s.ReleaseStamp, error) { return reader.OwnRelease(ctx, namespace, pod) }
}
