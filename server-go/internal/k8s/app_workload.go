package k8s

// It renders an app (apphost.App) into a Deployment, its Service and Ingress,
// and the CiliumNetworkPolicies fencing its egress and ingress, in the project's namespace.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	// appComponentLabel marks every object one app owns, for teardown by label.
	appComponentLabel = "app"
	// appManagedByValue distinguishes rendered objects from operator/customer ones.
	appManagedByValue = "excalibase-provisioning"
	// appConfigHashAnnotation rolls the Deployment when the record changes.
	appConfigHashAnnotation = "excalibase.io/app-config-hash"
	// appEnvRevisionAnnotation rolls the Deployment on each deploy of an app
	// with secret values, which can change while the record does not.
	appEnvRevisionAnnotation = "excalibase.io/app-env-revision"
	appDeployAnnotation      = "excalibase.io/app-deploy"
	// appObjectPrefix avoids colliding with CNPG's and the platform's own objects.
	appObjectPrefix = "app-"
	// maxLabelValueLength is Kubernetes' limit; checked rather than truncated
	// since a truncated id would collide with a different app's label.
	maxLabelValueLength = 63
	dnsPortNumber       = 53
	postgresPortNumber  = 5432
	mysqlPortNumber     = 3306
)

// namespacePattern is the DNS-1123 label a project namespace must be; an
// unparseable namespace is refused rather than risk the API server accepting it as something else.
var namespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ErrRenderApp marks every refusal this renderer makes.
var ErrRenderApp = errors.New("render app workload")

// SecretKeySelector names a key inside a Kubernetes Secret; it has nowhere to put a value.
type SecretKeySelector struct {
	SecretName string
	Key        string
}

// Resolver reads, at deploy time, the values an app record only points at, so
// nothing durable in the platform's own tables holds them.
type Resolver interface {
	// ResolveReference always resolves at internal cluster scope.
	ResolveReference(projectID string, ref apphost.ResolvedReference) (string, error)
	// ResolveSecret reads the value stored at the app's own vault entry.
	ResolveSecret(projectID string, ref apphost.SecretRef) (string, error)
	// ResolveShared reads one of the project's shared variables, for a ${{ shared.NAME }} in a
	// value. A name the project has none of is apphost.ErrSharedVariableUnknown, never an empty value.
	ResolveShared(projectID, name string) (string, error)
}

// AppWorkload is one app's rendered manifests; a value, applied by nothing here.
type AppWorkload struct {
	Deployment *appsv1.Deployment
	// EnvSecret holds every secret and credential value the container reads,
	// referenced from the Deployment by key; nil when the app has none.
	EnvSecret *corev1.Secret
	// SharedValues are the project's shared values the env expanded, each once: what a report must scrub
	// even where a command prints one alone, not inside the longer variable it was part of.
	SharedValues []string
	// PullSecret authenticates the image pull; nil for a public image.
	PullSecret   *corev1.Secret
	EgressPolicy *unstructured.Unstructured
	// FencePolicy is the namespace's fence against its previews; set only for a preview, applied with its other
	// policies, and never deleted with an app (it belongs to the namespace).
	FencePolicy *unstructured.Unstructured
	Service     *corev1.Service
	// Ingress is nil exactly when Internal: an internal service has no route (EXC-525).
	Ingress       *networkingv1.Ingress
	Internal      bool
	IngressPolicy *unstructured.Unstructured
	// HostCertificate is the hostname's certificate, with the policy letting
	// the edge reach its HTTP-01 solver; nil without an issuer or a public route.
	HostCertificate  *unstructured.Unstructured
	AcmeSolverPolicy *unstructured.Unstructured
	// dropHostCertificate removes the certificate a now internal service had while public.
	dropHostCertificate bool
	// Disk is the app's persistent volume claim; nil when it has no disk.
	Disk *corev1.PersistentVolumeClaim
	// PreparedSwitch asks a runtime that stops the old copy of a disk app before the new one
	// runs to get everything else ready first (EXC-917): the new containers are created, or the
	// image pulled, while the old copy still serves. Set by the deploy, not by the renderer.
	PreparedSwitch bool
	// Limits are the plan limits the workload was rendered with; a single host
	// enforces them itself, from this.
	Limits config.PlanLimits
}

// credentialBearingVariables must never resolve to a plain value: a
// Deployment is readable by anything that can list the namespace.
var credentialBearingVariables = map[string]bool{
	"PGPASSWORD":   true,
	"DATABASE_URL": true,
}

// AppRenderOptions are the operator settings every app workload is rendered with.
type AppRenderOptions struct {
	// RuntimeClass is the sandbox RuntimeClass every app pod runs under.
	RuntimeClass string
	// ExtraDenyCIDRs are APP_EGRESS_EXTRA_DENY_CIDRS, already validated by config.
	ExtraDenyCIDRs []string
	// ContainerID is the app's project container. Set, the app reaches every
	// database of that container across namespaces (multi-database); empty
	// keeps the one-namespace rule.
	ContainerID string
	// Edge is the public edge's pods, which the app may call on their listener ports.
	Edge  EdgePeer
	Route AppRouteOptions
	// EnvRevision is set per deploy by the deploy service; required once the
	// app has secret values, so their changes roll the pods.
	EnvRevision string
	// DeployID names the deploy on the Deployment, so a rollout watch can tell
	// its own workload from the one a previous deploy left running.
	DeployID string
	// PullAuth is the credential for the image's registry, when the project has one.
	PullAuth *RegistryAuth
	// ReusePinnedImages lets a node keep running an image named by digest
	// without asking the registry on each restart (features.AppImagePin).
	ReusePinnedImages bool
	// DiskStorageClass is the tenant storage class an app disk is made on;
	// empty is the cluster's default, as for a database.
	DiskStorageClass string
	// DiskReadWriteOncePod makes a new disk claim ReadWriteOncePod (EXC-917); the storage class must support it.
	DiskReadWriteOncePod bool
	// FastSwitchProbes probes an app with a disk every second until it serves, then every two
	// seconds, so it is routed the moment it can answer after its old copy stopped (EXC-917).
	FastSwitchProbes bool
	// TmpPercent sizes the scratch /tmp, in memory, as a percent of the app's
	// memory limit (1..100). The root filesystem is read-only, so this and the
	// disk are the only places an app can write.
	TmpPercent int
	// Limits are what the app's plan holds it to (EXC-899): a cap on everything its
	// pods send, as the bandwidth annotation the CNI enforces, and a WebSocket refusal at its routes.
	Limits config.PlanLimits
	// ImageVolumes are the VOLUME paths the image declares, read from its registry at deploy time.
	ImageVolumes []string
	// DatabaseCA gives the container the authorities of its databases; nil gives none.
	DatabaseCA *DatabaseCAOptions
	// NodeFailureTolerationSeconds is how long an app pod stays on a node that is not ready or
	// unreachable before it is evicted and rescheduled. Zero leaves the cluster's default (300s).
	NodeFailureTolerationSeconds int
}

// AppObjectName is the name the app's Deployment holds in the project namespace.
func AppObjectName(appName string) string { return appObjectPrefix + appName }

// AppEnvSecretName is the name of the Secret holding the app's secret values.
func AppEnvSecretName(appName string) string { return AppObjectName(appName) + appEnvSecretSuffix }

const appEnvSecretSuffix = "-env"

// AppEgressPolicyName is the name of the app's egress fence.
func AppEgressPolicyName(appName string) string { return appObjectPrefix + appName + "-egress" }

// RenderAppWorkload renders the app into the project's namespace. Every input
// is checked and nothing is defaulted; the output is a pure function of its arguments.
func RenderAppWorkload(namespace string, app *apphost.App, resolver Resolver, opts AppRenderOptions) (*AppWorkload, error) {
	if err := validateRenderInputs(namespace, app, opts); err != nil {
		return nil, err
	}
	tier, err := config.GetAppTierConfig(app.Tier)
	if err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrRenderApp, err)
	}

	envRenderer := newEnvRenderer(app, resolver)
	env, err := envRenderer.renderAll()
	if err != nil {
		return nil, err
	}
	env, hasDatabaseCA, err := envRenderer.addDatabaseCA(env, opts)
	if err != nil {
		return nil, err
	}
	envSecret := envRenderer.secret(namespace)
	if envSecret != nil && opts.EnvRevision == "" {
		return nil, fmt.Errorf("%w: an app with secret values needs an env revision", ErrRenderApp)
	}
	resources, err := appResourceRequirements(tier)
	if err != nil {
		return nil, err
	}

	deployment, err := buildAppDeployment(namespace, app, env, resources, opts.RuntimeClass, appPullPolicy(app.Image, opts.ReusePinnedImages))
	if err != nil {
		return nil, err
	}
	if envSecret != nil {
		deployment.Spec.Template.Annotations[appEnvRevisionAnnotation] = opts.EnvRevision
	}
	deployment.Annotations = map[string]string{appDeployAnnotation: opts.DeployID}
	deployment.Spec.Template.Spec.Tolerations = nodeFailureTolerations(opts.NodeFailureTolerationSeconds)
	limitEgress(deployment, opts.Limits)
	disk, err := buildAppDisk(namespace, app, opts.DiskStorageClass, DiskAccessMode(opts.DiskReadWriteOncePod))
	if err != nil {
		return nil, err
	}
	if disk != nil {
		mountAppDisk(deployment, disk, app.Disk.MountPath)
		if opts.FastSwitchProbes {
			if err := useFastSwitchProbes(deployment); err != nil {
				return nil, err
			}
		}
	}
	diskPath := ""
	if disk != nil {
		diskPath = app.Disk.MountPath
	}
	if err := mountAppScratch(deployment, resources, opts.TmpPercent, opts.ImageVolumes, diskPath); err != nil {
		return nil, err
	}
	if hasDatabaseCA {
		mountDatabaseCA(&deployment.Spec.Template.Spec, envSecret.Name)
	}
	pullSecret, err := buildAppPullSecret(namespace, app, opts.PullAuth)
	if err != nil {
		return nil, err
	}
	if pullSecret != nil {
		deployment.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: pullSecret.Name}}
	}
	policy, err := buildAppEgressPolicy(namespace, app, opts.ExtraDenyCIDRs, opts.Edge, opts.ContainerID)
	if err != nil {
		return nil, err
	}
	fence, err := buildPreviewFence(namespace, app)
	if err != nil {
		return nil, err
	}
	routeOptions := opts.Route
	routeOptions.DenyWebSocket = opts.Limits.DenyWebSocket
	routeOptions.EgressBitsPerSecond = opts.Limits.EgressBitsPerSecond
	route, err := buildAppRoute(namespace, app, routeOptions)
	if err != nil {
		return nil, err
	}
	return &AppWorkload{
		Deployment: deployment, EnvSecret: envSecret, PullSecret: pullSecret, EgressPolicy: policy, FencePolicy: fence,
		Service: route.service, Ingress: route.ingress, IngressPolicy: route.policy, Internal: app.Internal, Disk: disk,
		HostCertificate: route.certificate, AcmeSolverPolicy: route.solverPolicy, dropHostCertificate: route.dropCertificate,
		Limits: opts.Limits, SharedValues: envRenderer.sharedValues,
	}, nil
}

func validateRenderInputs(namespace string, app *apphost.App, opts AppRenderOptions) error {
	if app == nil {
		return fmt.Errorf("%w: no app", ErrRenderApp)
	}
	if opts.RuntimeClass == "" {
		return fmt.Errorf("%w: no sandbox runtime class", ErrRenderApp)
	}
	if opts.DeployID == "" {
		return fmt.Errorf("%w: no deploy id", ErrRenderApp)
	}
	if opts.TmpPercent < 1 || opts.TmpPercent > 100 {
		return fmt.Errorf("%w: tmp percent %d is outside 1..100", ErrRenderApp, opts.TmpPercent)
	}
	if !namespacePattern.MatchString(namespace) {
		return fmt.Errorf("%w: %q is not a project namespace", ErrRenderApp, namespace)
	}
	if err := app.Validate(); err != nil {
		// Validate reads nothing but the app: its words name the customer's own setting.
		return fmt.Errorf("%w: %w: %w", ErrRenderApp, domain.Say(err.Error()), err)
	}
	for what, value := range map[string]string{"app id": app.ID, "project id": app.ProjectID} {
		if len(value) > maxLabelValueLength {
			return fmt.Errorf("%w: %s %q exceeds %d characters and cannot be a label",
				ErrRenderApp, what, value, maxLabelValueLength)
		}
	}
	return nil
}

// appLabels identify and clean up everything one app owns; app id is the stable key.
func appLabels(app *apphost.App) map[string]string {
	labels := map[string]string{
		"app.kubernetes.io/name":       app.Name,
		"app.kubernetes.io/component":  appComponentLabel,
		"app.kubernetes.io/managed-by": appManagedByValue,
		"excalibase.io/component":      appComponentLabel,
		"excalibase.io/app":            app.ID,
		"excalibase.io/project":        app.ProjectID,
		"excalibase.io/tier":           strings.ToLower(string(app.Tier)),
	}
	if app.PreviewOf != "" {
		labels[previewLabelKey] = "true"
		if app.PreviewDatabase {
			labels[previewDatabaseLabelKey] = "true"
		}
	}
	return labels
}

// previewLabelKey marks the pods of a pull request's preview (EXC-660). The project's app network and the
// namespace's fence policy read it; it is never part of a Deployment's selector, which cannot change.
const previewLabelKey = "excalibase.io/preview"

// previewDatabaseLabelKey marks a preview the Admin let read the project's database (EXC-660): its pods may reach the
// database pods and nothing else of the project.
const previewDatabaseLabelKey = "excalibase.io/preview-database"

// appSelectorLabels is the app's identity only: a Deployment's selector is
// immutable, so the tier (unlike Deno's renderer) must stay out of it.
func appSelectorLabels(app *apphost.App) map[string]string {
	return map[string]string{
		"excalibase.io/component": appComponentLabel,
		"excalibase.io/app":       app.ID,
	}
}

func appResourceRequirements(tier config.AppTierConfig) (corev1.ResourceRequirements, error) {
	parsed := map[string]resource.Quantity{}
	for field, value := range map[string]string{
		"cpu request": tier.CPURequest, "cpu limit": tier.CPULimit,
		"memory request": tier.MemoryRequest, "memory limit": tier.MemoryLimit,
		"ephemeral storage request": tier.EphemeralStorageRequest, "ephemeral storage limit": tier.EphemeralStorageLimit,
	} {
		quantity, err := resource.ParseQuantity(value)
		if err != nil {
			return corev1.ResourceRequirements{}, fmt.Errorf("%w: tier %s %q: %w", ErrRenderApp, field, value, err)
		}
		parsed[field] = quantity
	}
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:              parsed["cpu request"],
			corev1.ResourceMemory:           parsed["memory request"],
			corev1.ResourceEphemeralStorage: parsed["ephemeral storage request"],
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:              parsed["cpu limit"],
			corev1.ResourceMemory:           parsed["memory limit"],
			corev1.ResourceEphemeralStorage: parsed["ephemeral storage limit"],
		},
	}, nil
}

// envRenderer walks variables in authored order so the rendered list is
// stable, collecting every value that must not sit in the Deployment into the
// app's env Secret.
type envRenderer struct {
	app        *apphost.App
	resolver   Resolver
	secretName string
	secretData map[string][]byte
	// sharedValues are the distinct shared values expanded so far.
	sharedValues []string
}

func newEnvRenderer(app *apphost.App, resolver Resolver) *envRenderer {
	return &envRenderer{
		app: app, resolver: resolver,
		secretName: AppEnvSecretName(app.Name),
		secretData: map[string][]byte{},
	}
}

func (r *envRenderer) renderAll() ([]corev1.EnvVar, error) {
	if len(r.app.Env) == 0 {
		return nil, nil
	}
	out := make([]corev1.EnvVar, 0, len(r.app.Env))
	for _, declared := range r.app.Env {
		rendered, err := r.render(declared)
		if err != nil {
			return nil, err
		}
		out = append(out, rendered)
	}
	return out, nil
}

// render re-checks payload presence even after App.Validate: tenant-supplied
// data must be refused, never panic the control plane.
func (r *envRenderer) render(declared apphost.EnvVar) (corev1.EnvVar, error) {
	switch declared.Kind {
	case apphost.KindLiteral:
		if declared.Value == nil {
			return corev1.EnvVar{}, missingPayload(declared)
		}
		if apphost.HasSharedRef(*declared.Value) {
			return r.renderShared(declared)
		}
		// The empty string is a legitimate value and is rendered as one.
		return corev1.EnvVar{Name: declared.Name, Value: *declared.Value}, nil
	case apphost.KindSecret:
		if declared.Secret == nil {
			return corev1.EnvVar{}, missingPayload(declared)
		}
		return r.renderSecret(declared)
	case apphost.KindReference:
		if declared.Reference == nil {
			return corev1.EnvVar{}, missingPayload(declared)
		}
		return r.renderReference(declared)
	default:
		return corev1.EnvVar{}, domain.Refuse(ErrRenderApp, "variable %q has an unknown kind %q",
			declared.Name, declared.Kind)
	}
}

func missingPayload(declared apphost.EnvVar) error {
	return domain.Refuse(ErrRenderApp, "variable %q is declared %s and carries no %s payload",
		declared.Name, declared.Kind, declared.Kind)
}

func (r *envRenderer) renderSecret(declared apphost.EnvVar) (corev1.EnvVar, error) {
	if r.resolver == nil {
		return corev1.EnvVar{}, domain.Refuse(ErrRenderApp, "%q is a secret and no resolver was given",
			declared.Name)
	}
	value, err := r.resolver.ResolveSecret(r.app.ProjectID, *declared.Secret)
	if err != nil {
		return corev1.EnvVar{}, refuseVariable(err, "resolve secret for %q", declared.Name)
	}
	if value == "" {
		return corev1.EnvVar{}, domain.Refuse(ErrRenderApp, "resolve secret for %q: no value is stored", declared.Name)
	}
	if apphost.HasSharedRef(value) {
		if value, err = r.expandShared(declared.Name, value); err != nil {
			return corev1.EnvVar{}, err
		}
	}
	return r.hide(declared.Name, value)
}

// renderShared fills in the shared variables a literal names. The result holds values the project keeps
// as secrets, so it reaches the container only through the env Secret, never the Deployment.
func (r *envRenderer) renderShared(declared apphost.EnvVar) (corev1.EnvVar, error) {
	value, err := r.expandShared(declared.Name, *declared.Value)
	if err != nil {
		return corev1.EnvVar{}, err
	}
	return r.hide(declared.Name, value)
}

// expandShared resolves every ${{ shared.NAME }} in a value. An unknown or malformed one fails the render:
// a deploy never runs with an empty value in its place.
func (r *envRenderer) expandShared(name, value string) (string, error) {
	if r.app.PreviewOf != "" {
		return "", refuseVariable(apphost.ErrPreviewVariableNotShareable, "variable %q", name)
	}
	if r.resolver == nil {
		return "", domain.Refuse(ErrRenderApp, "%q uses a shared variable and no resolver was given", name)
	}
	expanded, err := apphost.ExpandShared(value, func(shared string) (string, error) {
		resolved, err := r.resolver.ResolveShared(r.app.ProjectID, shared)
		if err == nil && resolved != "" && !slices.Contains(r.sharedValues, resolved) {
			r.sharedValues = append(r.sharedValues, resolved)
		}
		return resolved, err
	})
	if err != nil {
		return "", refuseVariable(err, "variable %q", name)
	}
	return expanded, nil
}

// renderReference resolves to the internal cluster address; unresolvable or
// empty is fatal here, never an empty container variable, and a credential
// only ever reaches the container through the env Secret.
func (r *envRenderer) renderReference(declared apphost.EnvVar) (corev1.EnvVar, error) {
	if r.resolver == nil {
		return corev1.EnvVar{}, domain.Refuse(ErrRenderApp, "%q is a reference and no resolver was given",
			declared.Name)
	}
	reference := apphost.ResolvedReference{
		Name:   declared.Name,
		Target: *declared.Reference,
		Scope:  apphost.ScopeInternal,
	}
	value, err := r.resolver.ResolveReference(r.app.ProjectID, reference)
	if err != nil {
		return corev1.EnvVar{}, refuseVariable(err, "resolve %q (%s)", declared.Name, reference.Target)
	}
	if value == "" {
		return corev1.EnvVar{}, domain.Refuse(ErrRenderApp, "resolve %q (%s): resolved to an empty value",
			declared.Name, reference.Target)
	}
	if credentialBearingVariables[declared.Reference.Variable] {
		return r.hide(declared.Name, value)
	}
	return corev1.EnvVar{Name: declared.Name, Value: value}, nil
}

func (r *envRenderer) hide(name, value string) (corev1.EnvVar, error) {
	r.secretData[name] = []byte(value)
	return secretEnvVar(name, SecretKeySelector{SecretName: r.secretName, Key: name})
}

// secret is the app's env Secret, or nil when no variable needed one.
func (r *envRenderer) secret(namespace string) *corev1.Secret {
	if len(r.secretData) == 0 {
		return nil
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      r.secretName,
			Namespace: namespace,
			Labels:    appLabels(r.app),
		},
		Type: corev1.SecretTypeOpaque,
		Data: r.secretData,
	}
}

func secretEnvVar(name string, selector SecretKeySelector) (corev1.EnvVar, error) {
	if selector.SecretName == "" || selector.Key == "" {
		return corev1.EnvVar{}, domain.Refuse(ErrRenderApp, "%q resolved to an incomplete secret reference", name)
	}
	return corev1.EnvVar{
		Name: name,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: selector.SecretName},
				Key:                  selector.Key,
			},
		},
	}, nil
}

func buildAppDeployment(
	namespace string,
	app *apphost.App,
	env []corev1.EnvVar,
	resources corev1.ResourceRequirements,
	runtimeClass string,
	pull corev1.PullPolicy,
) (*appsv1.Deployment, error) {
	container := buildAppContainer(app, env, resources, pull)
	hash, err := appConfigHash(container)
	if err != nil {
		return nil, err
	}
	// Zero included: an absent count means one to Kubernetes, restarting a stopped app.
	replicas := int32(app.Replicas)
	// No Kubernetes Service addresses in the environment of customer code.
	automount, serviceLinks := false, false
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      AppObjectName(app.Name),
			Namespace: namespace,
			Labels:    appLabels(app),
		},
		Spec: appsv1.DeploymentSpec{
			Replicas:        &replicas,
			MinReadySeconds: appMinReadySeconds,
			Strategy:        appRolloutStrategy(),
			Selector:        &metav1.LabelSelector{MatchLabels: appSelectorLabels(app)},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      withSlotLabel(appLabels(app), SlotBlue),
					Annotations: map[string]string{appConfigHashAnnotation: hash},
				},
				Spec: corev1.PodSpec{
					RuntimeClassName: &runtimeClass,
					// Customer code that escapes must not find a cluster API token beside it.
					AutomountServiceAccountToken: &automount,
					EnableServiceLinks:           &serviceLinks,
					SecurityContext:              podSecurityContext(),
					Containers:                   []corev1.Container{container},
				},
			},
		},
	}, nil
}

// appRolloutStrategy starts a new pod before stopping an old one, so a redeploy never drops below the asked-for count.
func appRolloutStrategy() appsv1.DeploymentStrategy {
	maxUnavailable := intstr.FromInt(0)
	maxSurge := intstr.FromInt(1)
	return appsv1.DeploymentStrategy{
		Type: appsv1.RollingUpdateDeploymentStrategyType,
		RollingUpdate: &appsv1.RollingUpdateDeployment{
			MaxUnavailable: &maxUnavailable,
			MaxSurge:       &maxSurge,
		},
	}
}

// podSecurityContext leaves the uid to the image: the sandbox runtime, not the uid, is the boundary.
func podSecurityContext() *corev1.PodSecurityContext {
	return &corev1.PodSecurityContext{
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

// appCapabilities is the standard container set minus NET_RAW, so ordinary root images run unchanged.
var appCapabilities = []corev1.Capability{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "SETUID", "SETGID",
	"SETPCAP", "SETFCAP", "KILL", "NET_BIND_SERVICE", "SYS_CHROOT", "MKNOD", "AUDIT_WRITE"}

// containerSecurityContext makes the root filesystem read-only: an app writes
// to its scratch /tmp (mountAppTmp) or its disk, both of which are capped.
func containerSecurityContext() *corev1.SecurityContext {
	noEscalation := false
	readOnlyRoot := true
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: &noEscalation,
		ReadOnlyRootFilesystem:   &readOnlyRoot,
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
			Add:  slices.Clone(appCapabilities),
		},
	}
}

// appPullPolicy is Always, except for an image named by digest when the
// install asked to reuse those (EXC-839): a digest never changes, so a node
// that holds it has no reason to ask the registry again on a restart.
func appPullPolicy(image string, reusePinned bool) corev1.PullPolicy {
	if reusePinned && strings.Contains(image, "@sha256:") {
		return corev1.PullIfNotPresent
	}
	return corev1.PullAlways
}

// buildAppContainer pulls as pull says (appPullPolicy): a node may hold a different build under the
// same tag, or another tenant's private image, and only the registry can say
// whether this pod's credentials may have it.
func buildAppContainer(app *apphost.App, env []corev1.EnvVar, resources corev1.ResourceRequirements, pull corev1.PullPolicy) corev1.Container {
	return corev1.Container{
		Name: app.Name,
		// Used exactly as recorded; EXC-386 fills App.ResolvedDigest once one exists.
		Image:           app.Image,
		ImagePullPolicy: pull,
		// Args only: the image's entrypoint always runs; $(NAME) is filled from Env by the kubelet.
		Args:            slices.Clone(app.Args),
		Ports:           appContainerPorts(app),
		Env:             env,
		Resources:       resources,
		ReadinessProbe:  appReadinessProbe(app),
		Lifecycle:       appLifecycle(),
		SecurityContext: containerSecurityContext(),
	}
}

// appContainerPorts names every port, since the project's private network
// policy admits ports by name (EXC-524, EXC-525).
func appContainerPorts(app *apphost.App) []corev1.ContainerPort {
	ports := []corev1.ContainerPort{}
	if !app.Internal {
		ports = append(ports, corev1.ContainerPort{Name: appServicePortName, ContainerPort: int32(app.Port), Protocol: corev1.ProtocolTCP})
	}
	for slot, internal := range app.InternalPorts {
		ports = append(ports, corev1.ContainerPort{
			Name: internalPortName(slot), ContainerPort: int32(internal.Port), Protocol: corev1.ProtocolTCP,
		})
	}
	return ports
}

// appDrainSeconds keeps a stopping pod serving until the ingress controller has
// dropped it from its endpoints; a kubelet sleep, so the image needs no sleep binary.
const appDrainSeconds = 10

func appLifecycle() *corev1.Lifecycle {
	return &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Sleep: &corev1.SleepAction{Seconds: appDrainSeconds}}}
}

// appMinReadySeconds: a pod must stay ready this long to count, so an app that
// crashes right after opening its port does not read as deployed.
const appMinReadySeconds = 10

// appProbePort is the HTTP port, or an internal service's first internal port;
// validation guarantees an internal service has one.
func appProbePort(app *apphost.App) int {
	if app.Internal {
		return app.InternalPorts[0].Port
	}
	return app.Port
}

// appReadinessProbe checks the declared port when no health path is given, never an invented path;
// a health path is fetched over HTTP on the probe port.
func appReadinessProbe(app *apphost.App) *corev1.Probe {
	handler := corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(appProbePort(app))}}
	if app.HealthCheckPath != "" {
		handler = corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: app.HealthCheckPath, Port: intstr.FromInt(appProbePort(app))}}
	}
	return &corev1.Probe{
		ProbeHandler:        handler,
		InitialDelaySeconds: 5,
		PeriodSeconds:       10,
		TimeoutSeconds:      3,
		FailureThreshold:    3,
	}
}

// appConfigHash rolls the Deployment on a changed record; JSON encoding of the
// container is deterministic, so the hash is a function of the rendered output alone.
func appConfigHash(container corev1.Container) (string, error) {
	encoded, err := json.Marshal(container)
	if err != nil {
		return "", fmt.Errorf("%w: hash container: %w", ErrRenderApp, err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:8]), nil
}

// referencesDatabase decides whether the egress fence opens 5432 at all.
func referencesDatabase(app *apphost.App) bool {
	for _, reference := range app.Resolutions() {
		if reference.Target.SourceKind == apphost.SourceDatabase {
			return true
		}
	}
	return false
}

// nodeFailureTolerations lets a pod leave a node that is not ready or unreachable
// after seconds. Kubernetes gives every pod without its own entry for these two
// taints 300 seconds, so an app on a dead node stayed down that long. Zero
// renders nothing, which leaves the cluster's default.
func nodeFailureTolerations(seconds int) []corev1.Toleration {
	if seconds <= 0 {
		return nil
	}
	held := int64(seconds)
	tolerations := make([]corev1.Toleration, 0, 2)
	for _, key := range []string{corev1.TaintNodeNotReady, corev1.TaintNodeUnreachable} {
		tolerations = append(tolerations, corev1.Toleration{
			Key: key, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &held,
		})
	}
	return tolerations
}
