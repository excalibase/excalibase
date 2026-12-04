package k8s

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const runtimeProvisioningURL = "http://provisioning.excalibase-platform.svc.cluster.local:24005"

func containerEnv(dep *appsv1.Deployment) map[string]string {
	out := map[string]string{}
	for _, env := range dep.Spec.Template.Spec.Containers[0].Env {
		out[env.Name] = env.Value
	}
	return out
}

// A project's runtime reaches provisioning for ctx.storage and the export
// metadata callback, and runs query/mutation/action functions (EXC-518).
func TestEnsureDenoRuntime_RuntimeReachesProvisioningAndRunsFunctions(t *testing.T) {
	c := newFakeClient()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", ProvisioningURL: runtimeProvisioningURL}
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, spec); err != nil {
		t.Fatal(err)
	}
	env := containerEnv(denoDeployment(t, c))
	if env["EXCALIBASE_PROVISIONING_URL"] != runtimeProvisioningURL {
		t.Fatalf("EXCALIBASE_PROVISIONING_URL = %q", env["EXCALIBASE_PROVISIONING_URL"])
	}
	if env["EXCALIBASE_FUNCTIONS_V2"] != "1" {
		t.Fatalf("EXCALIBASE_FUNCTIONS_V2 = %q, want 1", env["EXCALIBASE_FUNCTIONS_V2"])
	}
}

// A runtime created before the runtime knew where provisioning is gets the
// address on the next deploy; nothing else about it changes.
func TestEnsureDenoRuntime_ExistingRuntimeWithoutProvisioningURLIsUpdated(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	old := buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"})
	old.Spec.Template.Spec.Containers[0].Env = old.Spec.Template.Spec.Containers[0].Env[:2] // RUNTIME_SECRET, ALLOWED_HOSTS only
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Create(ctx, old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", ProvisioningURL: runtimeProvisioningURL}
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	env := containerEnv(denoDeployment(t, c))
	if env["EXCALIBASE_PROVISIONING_URL"] != runtimeProvisioningURL || env["EXCALIBASE_FUNCTIONS_V2"] != "1" {
		t.Fatalf("existing runtime not brought up to date: %v", env)
	}
	if env["ALLOWED_HOSTS"] != "" {
		t.Fatalf("unrelated env changed: %v", env)
	}
	assertSecretByReference(t, c, denoDeployment(t, c), "s")
	if n := countActions(c, "update", "deployments"); n != 1 {
		t.Fatalf("want one deployment update, got %d", n)
	}
	if n := countActions(c, "update", "networkpolicies"); n != 0 {
		t.Fatalf("an unchanged allowlist must not touch the egress policy, got %d updates", n)
	}
}

func TestEnsureDenoRuntime_UpToDateRuntimeIsANoop(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", ProvisioningURL: runtimeProvisioningURL, AllowedHosts: []string{"a.example.com"}}
	for i := 0; i < 2; i++ {
		if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
			t.Fatal(err)
		}
	}
	if countActions(c, "update", "deployments") != 0 || countActions(c, "update", "networkpolicies") != 0 {
		t.Fatal("an up-to-date runtime must not be touched")
	}
}

// The runtime sizes its pool of per-request workers from the memory limit it
// runs under, which it cannot read from inside (Deno refuses /sys and /proc).
// The pod hands it the container's own limit through the downward API, so the
// value cannot drift from the real limit (EXC-336).
func memoryLimitEnv(t *testing.T, dep *appsv1.Deployment) corev1.EnvVar {
	t.Helper()
	for _, env := range dep.Spec.Template.Spec.Containers[0].Env {
		if env.Name == "EXCALIBASE_MEMORY_LIMIT_BYTES" {
			return env
		}
	}
	t.Fatal("EXCALIBASE_MEMORY_LIMIT_BYTES not set")
	return corev1.EnvVar{}
}

func assertMemoryLimitFromContainer(t *testing.T, dep *appsv1.Deployment) {
	t.Helper()
	env := memoryLimitEnv(t, dep)
	ref := (*corev1.ResourceFieldSelector)(nil)
	if env.ValueFrom != nil {
		ref = env.ValueFrom.ResourceFieldRef
	}
	if env.Value != "" || ref == nil || ref.Resource != "limits.memory" || ref.ContainerName != dep.Spec.Template.Spec.Containers[0].Name {
		t.Fatalf("memory limit env = %+v, want a downward-API reference to the container's limits.memory", env)
	}
}

func TestEnsureDenoRuntime_RuntimeKnowsItsMemoryLimitFromThePod(t *testing.T) {
	c := newFakeClient()
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"}); err != nil {
		t.Fatal(err)
	}
	assertMemoryLimitFromContainer(t, denoDeployment(t, c))
}

// A tier change rewrites the runtime's environment; the memory limit must still
// be the container's own, not a number fixed for the old or the new tier.
func TestEnsureDenoRuntime_TierChangeKeepsTheMemoryLimitReference(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "ENTERPRISE", ProvisioningURL: runtimeProvisioningURL}); err != nil {
		t.Fatal(err)
	}
	assertMemoryLimitFromContainer(t, denoDeployment(t, c))
}

// A runtime made by the previous release carried a literal number; it moves to the reference.
func TestEnsureDenoRuntime_LiteralMemoryLimitMovesToTheReference(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	old := buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"})
	setEnv(old, []corev1.EnvVar{{Name: "EXCALIBASE_MEMORY_LIMIT_BYTES", Value: "134217728"}})
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Create(ctx, old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"}); err != nil {
		t.Fatal(err)
	}
	assertMemoryLimitFromContainer(t, denoDeployment(t, c))
}

// The Cache API stores its data under TMPDIR. Deleting the global is no
// boundary (a nested worker has fresh globals), so the runtime has no writable
// TMPDIR and the cache cannot open at all.
func TestEnsureDenoRuntime_RuntimeHasNoWritableTmpDir(t *testing.T) {
	c := newFakeClient()
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	if got := containerEnv(denoDeployment(t, c))["TMPDIR"]; got != "/nonexistent" {
		t.Fatalf("TMPDIR = %q, want /nonexistent", got)
	}
}

// A runtime whose memory-limit reference points at the wrong resource is put right:
// the comparison covers where the value comes from, not only a literal value.
func TestEnsureDenoRuntime_WrongMemoryLimitReferenceIsCorrected(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	old := buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"})
	setEnv(old, []corev1.EnvVar{{Name: "EXCALIBASE_MEMORY_LIMIT_BYTES", ValueFrom: &corev1.EnvVarSource{ResourceFieldRef: &corev1.ResourceFieldSelector{
		ContainerName: "deno-runtime", Resource: "requests.memory",
	}}}})
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Create(ctx, old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: "FREE"}); err != nil {
		t.Fatal(err)
	}
	assertMemoryLimitFromContainer(t, denoDeployment(t, c))
}

// EXC-965: the image takes its secret from a file unless told to read the environment. The cluster
// keeps handing it over as a Secret-backed variable, so it says so, on a runtime made before too.
func TestEnsureDenoRuntime_SaysTheSecretComesFromTheEnvironment(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	old := buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"})
	kept := old.Spec.Template.Spec.Containers[0].Env[:0]
	for _, env := range old.Spec.Template.Spec.Containers[0].Env {
		if env.Name != "RUNTIME_SECRET_FROM_ENV" {
			kept = append(kept, env)
		}
	}
	old.Spec.Template.Spec.Containers[0].Env = kept
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Create(ctx, old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureDenoRuntime(ctx, egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	if got := containerEnv(denoDeployment(t, c))["RUNTIME_SECRET_FROM_ENV"]; got != "1" {
		t.Fatalf("RUNTIME_SECRET_FROM_ENV = %q, want 1", got)
	}
	fresh := containerEnv(buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"}))
	if fresh["RUNTIME_SECRET_FROM_ENV"] != "1" {
		t.Fatalf("a new runtime says %q", fresh["RUNTIME_SECRET_FROM_ENV"])
	}
}
