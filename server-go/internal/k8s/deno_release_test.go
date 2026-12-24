package k8s

import (
	"context"
	"testing"

	"k8s.io/client-go/kubernetes/fake"
)

const (
	oldRuntime = "excalibase/deno-runtime:1.7.1"
	newRuntime = "excalibase/deno-runtime:1.8.0"
)

func releaseSpec(image, install string, revision int) DenoRuntimeSpec {
	return DenoRuntimeSpec{Image: image, RuntimeSecret: "s", Release: ReleaseStamp{Install: install, Revision: revision}}
}

func ensured(t *testing.T, specs ...DenoRuntimeSpec) *Client {
	t.Helper()
	c := newFakeClient()
	for _, spec := range specs {
		if err := c.EnsureDenoRuntime(context.Background(), egressNS, spec); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func runtimeImages(t *testing.T, c *Client) (string, string) {
	t.Helper()
	pod := denoDeployment(t, c).Spec.Template.Spec
	return pod.Containers[0].Image, pod.InitContainers[0].Image
}

// EXC-1290: while two releases run side by side, the older one leaves the newer one's images in place.
func TestAnOlderReleaseDoesNotPutItsRuntimeImageBack(t *testing.T) {
	for name, tc := range map[string]struct {
		later DenoRuntimeSpec
		want  string
	}{
		"older revision":                     {releaseSpec(oldRuntime, "a", 4), newRuntime},
		"newer revision, a rollback":         {releaseSpec(oldRuntime, "a", 6), oldRuntime},
		"installed again, revision starts 1": {releaseSpec(oldRuntime, "b", 1), oldRuntime},
		"no revision":                        {releaseSpec(oldRuntime, "a", 0), oldRuntime},
		"no install id":                      {releaseSpec(oldRuntime, "", 4), oldRuntime},
	} {
		t.Run(name, func(t *testing.T) {
			c := ensured(t, releaseSpec(newRuntime, "a", 5), tc.later)
			if image, fence := runtimeImages(t, c); image != tc.want || fence != tc.want {
				t.Fatalf("runtime %s, fence %s, want %s", image, fence, tc.want)
			}
		})
	}
}

// An older release still puts the project's allowlist in force.
func TestAnOlderReleaseStillAppliesTheAllowlist(t *testing.T) {
	older := releaseSpec(oldRuntime, "a", 4)
	older.AllowedHosts = []string{"a.example.com"}
	c := ensured(t, releaseSpec(newRuntime, "a", 5), older)
	if hosts, _ := allowedHostsEnv(denoDeployment(t, c)); hosts != "a.example.com:443" {
		t.Fatalf("allowlist %q", hosts)
	}
}

// The newer release's mark is recorded even when it changes nothing else, without replacing the pod.
func TestANewRevisionIsRecordedWithoutARollout(t *testing.T) {
	c := ensured(t, releaseSpec(newRuntime, "a", 5))
	before := denoDeployment(t, c).Spec.Template
	c.clientset.(*fake.Clientset).ClearActions()
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, releaseSpec(newRuntime, "a", 6)); err != nil {
		t.Fatal(err)
	}
	dep := denoDeployment(t, c)
	if dep.Annotations[runtimeReleaseAnnotation] != "a/6" || dep.Spec.Template.String() != before.String() {
		t.Fatalf("mark %q, template changed %v", dep.Annotations[runtimeReleaseAnnotation], dep.Spec.Template.String() != before.String())
	}
}
