package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/imageref"
)

const (
	denoRuntimeName      = "deno-runtime"
	denoEgressPolicyName = "deno-runtime-egress"
	// allowedHostsEnvName is the runtime's outbound allowlist (Deno net permission
	// list, comma-separated). Empty = the worker gets no network at all.
	allowedHostsEnvName = "ALLOWED_HOSTS"
	// egressHashAnnotation sits on the pod template so a changed allowlist
	// changes the template and the Deployment rolls (EXC-348).
	egressHashAnnotation   = "excalibase.io/egress-hash"
	provisioningURLEnvName = "EXCALIBASE_PROVISIONING_URL"
	// functionsV2EnvName turns on query/mutation/action functions, the shape
	// ctx.storage and the SDK's uploadFile are written against.
	functionsV2EnvName = "EXCALIBASE_FUNCTIONS_V2"
	// runtimeSecretFromEnvName lets the image read RUNTIME_SECRET from the environment.
	runtimeSecretFromEnvName = "RUNTIME_SECRET_FROM_ENV"
	// memoryLimitEnvName tells the runtime the memory limit it runs under, so it
	// can size its pool of per-request workers (EXC-336).
	memoryLimitEnvName = "EXCALIBASE_MEMORY_LIMIT_BYTES"
	// provisioningAPIPort is provisioning's in-cluster API, the runtime's callback target.
	provisioningAPIPort = 24005
)

// denoTierResources maps a project tier to Deno runtime pod resource requests
// and limits. Free tier is intentionally tight (minimal footprint for hobby
// projects), enterprise has more headroom. Limits are burstable, requests
// are what K8s actually reserves on the node.
//
// Free is 192Mi so that a function can call another one of its project: under gVisor the runtime reads its own
// size as 108-114 MiB, and needs room for three workers above that (EXC-1318).
func denoTierResources(tier string) (cpuReq, cpuLim, memReq, memLim string) {
	switch strings.ToUpper(tier) {
	case "ENTERPRISE":
		return "100m", "1000m", "256Mi", "512Mi"
	case "STANDARD":
		return "50m", "500m", "128Mi", "256Mi"
	default: // FREE or unknown
		return "10m", "200m", "64Mi", "192Mi"
	}
}

// EnsureDenoRuntime creates the deno-runtime Deployment + Service + egress
// NetworkPolicy in the namespace, or — when they exist — re-renders the
// project's outbound allowlist into them. Idempotent and cheap to call on
// every function deploy: an unchanged allowlist touches nothing. A changed
// one updates the pod env (which rolls the Deployment) and the NetworkPolicy
// in lock-step, so the sandbox permission and the infra backstop never
// disagree. The runtime is reachable at
// http://deno-runtime.{namespace}.svc.cluster.local:8000
//
// Callers and replicas do this at the same moment: one whose write another got
// in before reads again, builds its spec again and retries (EXC-1290). Only a
// call that first found the runtime stopped starts it again.
func (c *Client) EnsureDenoRuntime(ctx context.Context, namespace string, spec DenoRuntimeSpec) error {
	turn := ensureTurn{}
	var err error
	// OnError itself answers nil for a try that its caller's context cut off, so the try's own answer is used.
	_ = retry.OnError(retry.DefaultRetry, writtenByAnother, func() error {
		if turn.read && spec.Refresh != nil {
			spec = spec.Refresh()
		}
		err = c.ensureDenoRuntime(ctx, namespace, spec, &turn)
		return err
	})
	return err
}

// ensureTurn is what one call keeps from one attempt to the next.
type ensureTurn struct {
	read, mayRestart bool
}

// errRuntimeStopped: a deletion or suspension stopped the runtime after this call began.
var errRuntimeStopped = errors.New("the function runtime was stopped while it was being updated")

func writtenByAnother(err error) bool {
	return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
}

func (c *Client) ensureDenoRuntime(ctx context.Context, namespace string, spec DenoRuntimeSpec, turn *ensureTurn) error {
	existing, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, denoRuntimeName, metav1.GetOptions{})
	stopped := false
	if err == nil {
		_, stopped = existing.Annotations[appPausedReplicasAnnotation]
	}
	if !turn.read {
		turn.read, turn.mayRestart = true, stopped
	}
	switch {
	case err == nil:
		if stopped {
			if !turn.mayRestart {
				return errRuntimeStopped
			}
			// A cancelled project deletion left it stopped; a function deploy starts it again.
			return c.restartAndReconcile(ctx, namespace, spec, turn)
		}
		return c.reconcileDenoEgress(ctx, namespace, existing, spec)
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("check existing deployment: %w", err)
	}
	if err := imageref.RequirePinned(spec.Image); err != nil {
		return fmt.Errorf("deno runtime image: %w", err)
	}

	// The fence first: the runtime's pod must never start without it.
	if err := c.applyDenoEgressPolicy(ctx, namespace, spec); err != nil {
		return err
	}
	if err := c.applyDenoRuntimeSecret(ctx, namespace, spec.RuntimeSecret); err != nil {
		return err
	}
	dep := buildDenoDeployment(namespace, spec)
	dep.Spec.Template.Spec.Tolerations = nodeFailureTolerations(c.nodeFailureSeconds)
	stampRelease(dep, spec.Release)
	if _, err := c.clientset.AppsV1().Deployments(namespace).Create(ctx, dep, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create deno deployment: %w", err)
	}
	return c.createDenoService(ctx, namespace, dep)
}

// createDenoService makes the Service of dep's pods; one that exists is fine.
func (c *Client) createDenoService(ctx context.Context, namespace string, dep *appsv1.Deployment) error {
	svc := buildDenoService(namespace, dep.Spec.Selector.MatchLabels)
	if _, err := c.clientset.CoreV1().Services(namespace).Create(ctx, svc, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create deno service: %w", err)
	}
	return nil
}

// completeDenoService makes the Service a start that was cut off after its Deployment never got to. It follows the
// Deployment's own labels: they name the plan the runtime was made under, and never change (EXC-1543).
func (c *Client) completeDenoService(ctx context.Context, namespace string, dep *appsv1.Deployment) error {
	_, err := c.clientset.CoreV1().Services(namespace).Get(ctx, denoRuntimeName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return c.createDenoService(ctx, namespace, dep)
	}
	if err != nil {
		return fmt.Errorf("read deno service: %w", err)
	}
	return nil
}

func (c *Client) restartAndReconcile(ctx context.Context, namespace string, spec DenoRuntimeSpec, turn *ensureTurn) error {
	if err := c.RestartFunctionRuntime(ctx, namespace); err != nil {
		return err
	}
	turn.mayRestart = false
	restarted, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, denoRuntimeName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read deno deployment: %w", err)
	}
	return c.reconcileDenoEgress(ctx, namespace, restarted, spec)
}

// reconcileDenoEgress updates a live runtime whose environment differs from
// the desired one: the allowlist, or the runtime settings a runtime created
// by an older provisioning lacks. The env values are the comparison key: they
// are exactly what the runtime reads. The egress policy is compared on its
// own, so a rule added by a newer provisioning reaches runtimes made before it.
func (c *Client) reconcileDenoEgress(ctx context.Context, namespace string, dep *appsv1.Deployment, spec DenoRuntimeSpec) error {
	// The fence first: a pod the update starts must not run under the old one.
	if err := c.applyDenoEgressPolicy(ctx, namespace, spec); err != nil {
		return err
	}
	if err := c.applyDenoRuntimeSecret(ctx, namespace, spec.RuntimeSecret); err != nil {
		return err
	}
	if err := c.completeDenoService(ctx, namespace, dep); err != nil {
		return err
	}
	want := workerAllowedHosts(spec)
	settings := runtimeSettingsEnv(spec)
	// A runtime made from an older image moves to the configured one, or no
	// runtime fix ever reaches a project whose runtime already exists (EXC-625).
	// A later release's image stays: this one is about to be replaced (EXC-1290).
	image := dep.Spec.Template.Spec.Containers[0].Image
	imageChanged := spec.Image != "" && spec.Image != image && !newerThan(dep, spec.Release)
	if imageChanged {
		image = spec.Image
	}
	// A runtime made before EXC-622, or fenced with an oversized request, gets the wanted fence.
	fence := denoFenceContainer(image, spec.Tier)
	initContainers, fenceChanged := withDenoFence(dep.Spec.Template.Spec.InitContainers, fence)
	// A runtime made before EXC-642 moves its secret into a Secret and drops its privileges.
	hardened := denoHardeningCurrent(dep, spec.RuntimeSecret) && sandboxedUnder(dep, denoRuntimeClass(spec))
	// A runtime made before the node-failure setting, or under another value, moves to the
	// configured one, as an app does on every deploy.
	tolerations, tolerationsChanged := withNodeFailureTolerations(dep.Spec.Template.Spec.Tolerations, c.nodeFailureSeconds)
	// A runtime made under another tier's size, or before the tier changed, takes the size of the
	// project's tier now, as it takes the tolerations.
	resources := denoResourceRequirements(spec.Tier)
	resourcesChanged := !equality.Semantic.DeepEqual(dep.Spec.Template.Spec.Containers[0].Resources, resources)
	updated := dep.DeepCopy()
	stamped := stampRelease(updated, spec.Release)
	if currentAllowedHosts(dep) == want && hasEnv(dep, settings) && !fenceChanged && !imageChanged && hardened && !tolerationsChanged && !resourcesChanged {
		if !stamped {
			return nil
		}
		// The mark alone is on the Deployment, not its pods: nothing rolls.
		if _, err := c.clientset.AppsV1().Deployments(namespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("mark deno deployment: %w", err)
		}
		return nil
	}
	hardenDeno(updated, spec.RuntimeSecret)
	// Here only, past the early return: this pod is being replaced anyway.
	serviceLinks := false
	updated.Spec.Template.Spec.EnableServiceLinks = &serviceLinks
	runtimeClass := denoRuntimeClass(spec)
	updated.Spec.Template.Spec.RuntimeClassName = &runtimeClass
	updated.Spec.Template.Spec.Containers[0].Image = image
	setAllowedHosts(updated, want)
	setEnv(updated, settings)
	limitDenoEgress(updated, spec)
	updated.Spec.Template.Spec.InitContainers = initContainers
	updated.Spec.Template.Spec.Tolerations = tolerations
	updated.Spec.Template.Spec.Containers[0].Resources = resources
	if _, err := c.clientset.AppsV1().Deployments(namespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update deno deployment: %w", err)
	}
	return nil
}

// withNodeFailureTolerations returns current with the not-ready and unreachable tolerations set to
// seconds, and whether that changed anything. Tolerations that are not those two are kept in order.
// Zero seconds keeps the cluster default, so current is returned as it is.
func withNodeFailureTolerations(current []corev1.Toleration, seconds int) ([]corev1.Toleration, bool) {
	if seconds <= 0 {
		return current, false
	}
	wanted := nodeFailureTolerations(seconds)
	ours := map[string]bool{corev1.TaintNodeNotReady: true, corev1.TaintNodeUnreachable: true}
	merged := make([]corev1.Toleration, 0, len(current)+len(wanted))
	for _, toleration := range current {
		if !ours[toleration.Key] {
			merged = append(merged, toleration)
		}
	}
	merged = append(merged, wanted...)
	return merged, !equality.Semantic.DeepEqual(merged, current)
}

// workerAllowedHosts is the worker's net permission: the project's allowlist
// plus the platform's own hosts.
func workerAllowedHosts(spec DenoRuntimeSpec) string {
	return edgefn.EgressEnvValue(edgefn.MergeEgressHosts(spec.AllowedHosts, spec.PlatformHosts))
}

// runtimeSettingsEnv is the runtime's environment besides its secret and
// allowlist. An install that does not name provisioning's address leaves it
// out, and ctx.storage then says so instead of calling a guessed host.
func runtimeSettingsEnv(spec DenoRuntimeSpec) []corev1.EnvVar {
	env := []corev1.EnvVar{
		{Name: functionsV2EnvName, Value: "1"},
		// The image takes its secret from a file unless told to read the environment; the cluster hands it
		// over as a Secret-backed variable (EXC-965).
		{Name: runtimeSecretFromEnvName, Value: "1"},
		// The container's own limit, so the runtime's worker pool follows the
		// real limit whatever the tier says (EXC-336).
		{Name: memoryLimitEnvName, ValueFrom: &corev1.EnvVarSource{ResourceFieldRef: &corev1.ResourceFieldSelector{
			ContainerName: denoRuntimeName, Resource: "limits.memory", Divisor: resource.MustParse("1"),
		}}},
		// The Cache API keeps its data under TMPDIR, shared by every request,
		// function and project; with no writable TMPDIR it cannot open at all,
		// from any worker, nested ones included (EXC-336).
		{Name: "TMPDIR", Value: "/nonexistent"},
	}
	if spec.ProvisioningURL != "" {
		env = append(env, corev1.EnvVar{Name: provisioningURLEnvName, Value: spec.ProvisioningURL})
	}
	return env
}

func hasEnv(dep *appsv1.Deployment, want []corev1.EnvVar) bool {
	for _, container := range dep.Spec.Template.Spec.Containers {
		current := map[string]corev1.EnvVar{}
		for _, env := range container.Env {
			current[env.Name] = env
		}
		for _, env := range want {
			got, ok := current[env.Name]
			// The source counts as much as the value: a variable that points at
			// the wrong resource must be put right, not left because both are empty.
			if !ok || got.Value != env.Value || !equality.Semantic.DeepEqual(got.ValueFrom, env.ValueFrom) {
				return false
			}
		}
	}
	return true
}

// setEnv writes each variable on every container (there is one), replacing
// an existing value of the same name.
func setEnv(dep *appsv1.Deployment, vars []corev1.EnvVar) {
	for ci := range dep.Spec.Template.Spec.Containers {
		container := &dep.Spec.Template.Spec.Containers[ci]
		for _, desired := range vars {
			replaced := false
			for ei := range container.Env {
				if container.Env[ei].Name == desired.Name {
					container.Env[ei] = desired
					replaced = true
				}
			}
			if !replaced {
				container.Env = append(container.Env, desired)
			}
		}
	}
}

func sandboxedUnder(dep *appsv1.Deployment, class string) bool {
	current := dep.Spec.Template.Spec.RuntimeClassName
	return current != nil && *current == class
}

func currentAllowedHosts(dep *appsv1.Deployment) string {
	for _, container := range dep.Spec.Template.Spec.Containers {
		for _, env := range container.Env {
			if env.Name == allowedHostsEnvName {
				return env.Value
			}
		}
	}
	return ""
}

// setAllowedHosts writes the env on every container (there is one) and stamps
// the pod template so the change is a rollout even if a future env-less
// runtime image ignores ALLOWED_HOSTS.
func setAllowedHosts(dep *appsv1.Deployment, value string) {
	for ci := range dep.Spec.Template.Spec.Containers {
		envs := dep.Spec.Template.Spec.Containers[ci].Env
		found := false
		for ei := range envs {
			if envs[ei].Name == allowedHostsEnvName {
				envs[ei].Value = value
				found = true
			}
		}
		if !found {
			envs = append(envs, corev1.EnvVar{Name: allowedHostsEnvName, Value: value})
		}
		dep.Spec.Template.Spec.Containers[ci].Env = envs
	}
	if dep.Spec.Template.Annotations == nil {
		dep.Spec.Template.Annotations = map[string]string{}
	}
	dep.Spec.Template.Annotations[egressHashAnnotation] = egressHash(value)
}

func egressHash(allowedHosts string) string {
	sum := sha256.Sum256([]byte(allowedHosts))
	return hex.EncodeToString(sum[:8])
}

func buildDenoDeployment(namespace string, spec DenoRuntimeSpec) *appsv1.Deployment {
	labels := map[string]string{
		"app":                     denoRuntimeName,
		"excalibase.io/component": "edgefn",
		"excalibase.io/tier":      strings.ToLower(spec.Tier),
	}
	one := int32(1)
	falseVal := false
	allowed := workerAllowedHosts(spec)
	runtimeClass := denoRuntimeClass(spec)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: denoRuntimeName, Namespace: namespace, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
					Annotations: map[string]string{
						egressHashAnnotation:            egressHash(allowed),
						denoRuntimeSecretHashAnnotation: runtimeSecretHash(spec.RuntimeSecret),
					},
				},
				Spec: corev1.PodSpec{
					// Tenant code that escapes the V8 isolate must land in gVisor, not on the host kernel.
					RuntimeClassName: &runtimeClass,
					// The Deno runtime executes tenant-authored code and never calls
					// the k8s API — don't mount a service-account token it could pivot
					// with if a function escapes its isolate (EXC-322).
					AutomountServiceAccountToken: &falseVal,
					// No Kubernetes Service addresses in the environment of tenant code.
					EnableServiceLinks: &falseVal,
					// A policy controller may fence a new pod only after it starts (EXC-622).
					InitContainers: []corev1.Container{denoFenceContainer(spec.Image, spec.Tier)},
					Containers:     []corev1.Container{buildDenoContainer(spec, allowed)},
				},
			},
		},
	}
	limitDenoEgress(dep, spec)
	return dep
}

// denoRuntimeClass is the sandbox class for the runtime pod; it is never empty,
// so a spec that names none still runs sandboxed.
func denoRuntimeClass(spec DenoRuntimeSpec) string {
	if spec.RuntimeClass == "" {
		return DefaultSandboxRuntimeClass
	}
	return spec.RuntimeClass
}

func buildDenoContainer(spec DenoRuntimeSpec, allowedHosts string) corev1.Container {
	return corev1.Container{
		Name:            denoRuntimeName,
		Image:           spec.Image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Ports:           []corev1.ContainerPort{{ContainerPort: 8000, Protocol: corev1.ProtocolTCP}},
		SecurityContext: denoSecurityContext(false),
		Env: append([]corev1.EnvVar{
			runtimeSecretEnv(),
			// The project's outbound allowlist (EXC-348). Empty = no network
			// for user code, which is the default for a new project.
			{Name: allowedHostsEnvName, Value: allowedHosts},
		}, runtimeSettingsEnv(spec)...),
		Resources: denoResourceRequirements(spec.Tier),
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt(8000)},
			},
			InitialDelaySeconds: 1,
			PeriodSeconds:       3,
		},
	}
}

func denoResourceRequirements(tier string) corev1.ResourceRequirements {
	cpuReqStr, cpuLimStr, memReqStr, memLimStr := denoTierResources(tier)
	cpuReq, _ := resource.ParseQuantity(cpuReqStr)
	cpuLim, _ := resource.ParseQuantity(cpuLimStr)
	memReq, _ := resource.ParseQuantity(memReqStr)
	memLim, _ := resource.ParseQuantity(memLimStr)
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: cpuReq, corev1.ResourceMemory: memReq},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: cpuLim, corev1.ResourceMemory: memLim},
	}
}

func buildDenoService(namespace string, labels map[string]string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: denoRuntimeName, Namespace: namespace, Labels: labels},
		Spec: corev1.ServiceSpec{
			Selector: labels,
			Ports: []corev1.ServicePort{{
				Port:       8000,
				TargetPort: intstr.FromInt(8000),
				Protocol:   corev1.ProtocolTCP,
			}},
		},
	}
}

// platformNamespace is the namespace provisioning itself runs in — the peer the
// Deno runtime's metadata callback targets. Read from the pod's own
// serviceaccount namespace file (provisioning is the one component that keeps
// its k8s token), overridable via POD_NAMESPACE, defaulting to the chart's value.
func platformNamespace() string {
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" {
		return ns
	}
	if b, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if ns := strings.TrimSpace(string(b)); ns != "" {
			return ns
		}
	}
	return "excalibase-platform"
}

// applyDenoEgressPolicy creates the runtime's egress fence, or rewrites a live
// one that differs from it; an identical one is left untouched.
func (c *Client) applyDenoEgressPolicy(ctx context.Context, namespace string, spec DenoRuntimeSpec) error {
	if spec.CiliumFQDN {
		return c.applyDenoCiliumFence(ctx, namespace, spec)
	}
	policy := buildDenoEgressPolicy(namespace, spec.AllowedHosts, spec.Edge, spec.ExtraDenyCIDRs)
	policies := c.clientset.NetworkingV1().NetworkPolicies(namespace)
	existing, err := policies.Get(ctx, policy.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := policies.Create(ctx, policy, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create deno egress policy: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("get deno egress policy: %w", err)
	}
	if equality.Semantic.DeepEqual(existing.Spec, policy.Spec) && equality.Semantic.DeepEqual(existing.Labels, policy.Labels) {
		return nil
	}
	policy.ResourceVersion = existing.ResourceVersion
	if _, err := policies.Update(ctx, policy, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update deno egress policy: %w", err)
	}
	return nil
}

// buildDenoEgressPolicy fences the Deno runtime's egress (EXC-330).
//
// The runtime executes tenant-authored code. Deno permissions already deny the
// worker net access beyond its allowlist (DB I/O is brokered by the main
// thread), but the *pod* still opens the Postgres pool — so an escape from the
// isolate would otherwise have the pod's full network reach. This policy is
// the infra backstop under the Deno sandbox: egress is allowed ONLY to DNS,
// to this project's own database pods, to provisioning's API, to
// the public edge's pods (where the platform's own public hosts land, EXC-558)
// and — when the project has an allowlist — to public internet addresses on
// the allowlisted ports. Everything else is denied by omission — cloud metadata
// (169.254.169.254), Vault / platform-db in the platform namespace, the k8s
// API, and every other tenant's namespace. A NetworkPolicy cannot match
// hostnames, so the per-host part of the allowlist is enforced by the Deno
// permission alone; the policy fences the address space and ports around it.
// Where Cilium runs, DenoRuntimeSpec.CiliumFQDN replaces this policy with one
// that admits the allowlist by name (buildDenoCiliumEgressPolicy).
//
// Egress-only: ingress is untouched so provisioning can still reach /deploy and
// /invoke. Requires a NetworkPolicy-enforcing CNI (Calico/Cilium); with a CNI
// that ignores policies the object is created but not enforced.
func buildDenoEgressPolicy(namespace string, allowedHosts []string, edge EdgePeer, extraDenyCIDRs []string) *networkingv1.NetworkPolicy {
	rules := []networkingv1.NetworkPolicyEgressRule{
		denoDNSRule(), denoOwnPostgresRule(), denoOwnMySQLRule(), denoProvisioningRule(),
	}
	rules = append(rules, edge.networkPolicyEgressRules()...)
	if len(allowedHosts) > 0 {
		rules = append(rules, denoInternetRule(edgefn.EgressHostPorts(allowedHosts), extraDenyCIDRs))
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      denoEgressPolicyName,
			Namespace: namespace,
			Labels:    map[string]string{"excalibase.io/component": "edgefn"},
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": denoRuntimeName}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			Egress:      rules,
		},
	}
}

func tcpPort(n int) networkingv1.NetworkPolicyPort {
	tcp := corev1.ProtocolTCP
	port := intstr.FromInt(n)
	return networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &port}
}

// denoDNSRule allows resolution via kube-dns / CoreDNS.
func denoDNSRule() networkingv1.NetworkPolicyEgressRule {
	udp := corev1.ProtocolUDP
	dnsPort := intstr.FromInt(53)
	return networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{{
			NamespaceSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"},
			},
		}},
		Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp, Port: &dnsPort}, tcpPort(53)},
	}
}

// denoOwnPostgresRule allows this project's own database pods only. No
// NamespaceSelector means "pods in this namespace", so it cannot reach another
// tenant's database.
func denoOwnPostgresRule() networkingv1.NetworkPolicyEgressRule {
	return networkingv1.NetworkPolicyEgressRule{
		To:    []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: databasePodLabels()}}},
		Ports: []networkingv1.NetworkPolicyPort{tcpPort(5432)},
	}
}

// denoOwnMySQLRule allows this project's own MySQL pods on 3306 (ADR 0041).
func denoOwnMySQLRule() networkingv1.NetworkPolicyEgressRule {
	return networkingv1.NetworkPolicyEgressRule{
		To:    []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: mysqlPodLabels()}}},
		Ports: []networkingv1.NetworkPolicyPort{tcpPort(mysqlPortNumber)},
	}
}

// denoProvisioningRule lets the runtime post captured v2 export metadata back
// to provisioning (EXCALIBASE_PROVISIONING_URL → /internal/runtime/...). That
// callback is fire-and-forget, so without this rule an enforcing CNI would
// drop it *silently*. Scoped to the platform namespace's provisioning pod on
// its API port only.
func denoProvisioningRule() networkingv1.NetworkPolicyEgressRule {
	return networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{{
			NamespaceSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/metadata.name": platformNamespace()},
			},
			PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "provisioning"}},
		}},
		Ports: []networkingv1.NetworkPolicyPort{tcpPort(provisioningAPIPort)},
	}
}

// privateRanges are never reachable through the allowlist rule, whatever the
// project lists: RFC-1918, loopback, link-local (cloud metadata), CGNAT and
// this-network — the same classes edgefn.ParseEgressHosts refuses by literal,
// enforced here for names that resolve into them.
var privateRanges = []string{
	thisNetworkRange, rfc1918Range10, cgnatRange, loopbackRange,
	linkLocalRange, rfc1918Range172, rfc1918Range192,
}

// Ranges the egress fence excepts from public IPv4 space, never targets.
const (
	thisNetworkRange = "0.0.0.0/8"
	rfc1918Range10   = "10.0.0.0/8"    // NOSONAR: blocked egress range (RFC 1918 private)
	cgnatRange       = "100.64.0.0/10" // NOSONAR: blocked egress range (CGNAT, Alibaba metadata)
	loopbackRange    = "127.0.0.0/8"
	linkLocalRange   = "169.254.0.0/16" // NOSONAR: blocked egress range (link-local, cloud metadata)
	rfc1918Range172  = "172.16.0.0/12"  // NOSONAR: blocked egress range (RFC 1918 private)
	rfc1918Range192  = "192.168.0.0/16" // NOSONAR: blocked egress range (RFC 1918 private)
)

// denoInternetRule opens public IPv4 space on the allowlisted TCP ports, except the private ranges
// and the install's own off-cluster ranges (a name the customer owns may point at a node).
func denoInternetRule(ports []int, extraDenyCIDRs []string) networkingv1.NetworkPolicyEgressRule {
	policyPorts := make([]networkingv1.NetworkPolicyPort, 0, len(ports))
	for _, n := range ports {
		policyPorts = append(policyPorts, tcpPort(n))
	}
	return networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{{
			IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0", Except: append(append([]string{}, privateRanges...), extraDenyCIDRs...)},
		}},
		Ports: policyPorts,
	}
}

// DenoTierLimits is the CPU (in nano-CPUs) and memory (bytes) a project's runtime may use on a
// host with no scheduler, the same limits the cluster's pod gets.
func DenoTierLimits(tier string) (nanoCPUs, memoryBytes int64) {
	_, cpuLimit, _, memoryLimit := denoTierResources(tier)
	cpu, memory := resource.MustParse(cpuLimit), resource.MustParse(memoryLimit)
	return cpu.MilliValue() * 1_000_000, memory.Value()
}
