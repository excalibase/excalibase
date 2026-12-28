// Package dockerapps runs Containers (app hosting) on a single Docker or
// Podman host (EXC-575, ADR 0039). It applies the workload the Kubernetes
// renderer produces as containers, through the engine proxy: one network per
// project, the edge routing to the app's containers by name, named volumes for
// disks, and a probe binary exec'd inside each container for readiness.
package dockerapps

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/distribution/reference"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ErrUnsupportedWorkload refuses a rendered workload this runtime cannot run as rendered.
var ErrUnsupportedWorkload = k8s.ErrUnsupportedWorkload

// probeSpec is the readiness check: an HTTP GET on a path, else a TCP connect.
type probeSpec struct {
	HTTP bool   `json:"http,omitempty"`
	Port int    `json:"port"`
	Path string `json:"path,omitempty"`
}

func (p probeSpec) args() []string {
	if p.HTTP {
		return []string{"http", fmt.Sprint(p.Port), p.Path}
	}
	return []string{"tcp", fmt.Sprint(p.Port)}
}

// registryAuth is the pull credential for the image's registry.
type registryAuth struct {
	Registry, Username, Password string
}

// containerSpec is one app deploy as containers: what every replica runs.
type containerSpec struct {
	Project, AppID, AppName, DeployID, Tier string
	Image                                   string
	Args, Env                               []string
	// Port is the HTTP port the edge routes to; 0 for an internal service.
	Port     int
	Probe    probeSpec
	Replicas int
	// Preview: a pull request's preview, which runs on a network of its own, apart from the project's (EXC-660).
	Preview bool
	// PreviewDatabase: the preview may read the project's database, which joins the previews' network (EXC-660).
	PreviewDatabase bool
	// Recreate stops the old containers before the new ones start: a disk admits one writer.
	Recreate bool
	// Slot is the slot a blue-green deploy runs in ("blue" or "green"); empty for a deploy that replaces what runs.
	Slot string
	// NoAlias keeps the app's name on the project network off the copies: they are not routed yet.
	NoAlias bool
	// Prepared creates the new containers before the old ones stop (EXC-917); they start only once the old are gone.
	Prepared                       bool
	NanoCPUs, MemoryBytes          int64
	CPURequestMilli, MemoryRequest int64
	DiskClaim, DiskMountPath       string
	Pull                           *registryAuth
	// Userns is the app's own user range; nil runs it in the shared one.
	Userns *usernsRange
	// EgressBitsPerSecond is the plan's outbound cap; 0 is none. DenyWebSocket is its route rule (EXC-899).
	EgressBitsPerSecond int64
	DenyWebSocket       bool
}

// specFromWorkload reads what Kubernetes would run from the rendered objects;
// anything it cannot carry over is refused rather than dropped.
func specFromWorkload(workload *k8s.AppWorkload) (containerSpec, error) {
	if workload == nil || workload.Deployment == nil {
		return containerSpec{}, domain.Refuse(ErrUnsupportedWorkload, "no deployment was rendered")
	}
	dep := workload.Deployment
	pod := dep.Spec.Template.Spec
	if len(pod.Containers) != 1 || len(pod.InitContainers) != 0 {
		return containerSpec{}, domain.Refuse(ErrUnsupportedWorkload, "exactly one container is run")
	}
	container := pod.Containers[0]
	spec := containerSpec{
		Project: dep.Labels[k8s.AppLabelProject], AppID: dep.Labels[k8s.AppLabelApp],
		AppName: dep.Labels[k8s.AppLabelName], Tier: dep.Labels[k8s.AppLabelTier],
		DeployID:            dep.Annotations[k8s.AppDeployAnnotation],
		Preview:             dep.Labels[k8s.AppLabelPreview] == "true",
		PreviewDatabase:     dep.Labels[k8s.AppLabelPreviewDatabase] == "true",
		Args:                append([]string(nil), container.Args...),
		Recreate:            dep.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType,
		Prepared:            workload.PreparedSwitch,
		EgressBitsPerSecond: workload.Limits.EgressBitsPerSecond, DenyWebSocket: workload.Limits.DenyWebSocket,
	}
	for what, value := range map[string]string{"project": spec.Project, "app": spec.AppID, "app name": spec.AppName, "deploy": spec.DeployID} {
		if value == "" {
			return containerSpec{}, domain.Refuse(ErrUnsupportedWorkload, "the workload names no %s", what)
		}
	}
	if dep.Spec.Replicas == nil {
		return containerSpec{}, domain.Refuse(ErrUnsupportedWorkload, "the workload states no replica count")
	}
	spec.Replicas = int(*dep.Spec.Replicas)
	steps := []func(*containerSpec) error{
		func(s *containerSpec) (err error) { s.Image, err = qualifiedImage(container.Image); return err },
		func(s *containerSpec) (err error) {
			s.Env, err = containerEnv(container.Env, workload.EnvSecret)
			s.Args = expandArgs(s.Args, s.Env)
			return err
		},
		func(s *containerSpec) error { return s.readPorts(container, workload.Internal) },
		func(s *containerSpec) error { return s.readResources(container.Resources) },
		func(s *containerSpec) error { return s.readDisk(workload.Disk, diskMounts(container.VolumeMounts)) },
		func(s *containerSpec) (err error) { s.Pull, err = pullAuth(workload.PullSecret); return err },
	}
	for _, step := range steps {
		if err := step(&spec); err != nil {
			return containerSpec{}, err
		}
	}
	return spec, nil
}

// qualifiedImage names the registry: Podman will not guess one for a short name.
func qualifiedImage(image string) (string, error) {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return "", domain.Refuse(ErrUnsupportedWorkload, "image %q cannot be read", image)
	}
	return named.String(), nil
}

func containerEnv(vars []corev1.EnvVar, secret *corev1.Secret) ([]string, error) {
	env := make([]string, 0, len(vars))
	for _, variable := range vars {
		if variable.ValueFrom == nil {
			env = append(env, variable.Name+"="+variable.Value)
			continue
		}
		ref := variable.ValueFrom.SecretKeyRef
		if ref == nil || secret == nil || ref.Name != secret.Name {
			return nil, domain.Refuse(ErrUnsupportedWorkload, "variable %q is not read from the app's own secret", variable.Name)
		}
		value, ok := secret.Data[ref.Key]
		if !ok {
			return nil, domain.Refuse(ErrUnsupportedWorkload, "variable %q has no value in the app's secret", variable.Name)
		}
		env = append(env, variable.Name+"="+string(value))
	}
	return env, nil
}

// expandArgs gives $(VAR) in arguments the kubelet's meaning: the variable's
// value, $$ for a literal $, and an unknown name left as written.
func expandArgs(args, env []string) []string {
	if len(args) == 0 {
		return args
	}
	values := make(map[string]string, len(env))
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = expandArg(arg, values)
	}
	return out
}

func expandArg(arg string, values map[string]string) string {
	var b strings.Builder
	for i := 0; i < len(arg); i++ {
		if arg[i] != '$' || i+1 == len(arg) {
			b.WriteByte(arg[i])
			continue
		}
		next := arg[i+1]
		end := strings.IndexByte(arg[i+1:], ')')
		switch {
		case next == '$':
			b.WriteByte('$')
			i++
		case next == '(' && end > 0:
			name := arg[i+2 : i+1+end]
			if value, ok := values[name]; ok {
				b.WriteString(value)
			} else {
				b.WriteString("$(" + name + ")")
			}
			i += 1 + end
		default:
			b.WriteByte('$')
		}
	}
	return b.String()
}

func (s *containerSpec) readPorts(container corev1.Container, internal bool) error {
	for _, port := range container.Ports {
		if port.Name == k8s.AppHTTPPortName {
			s.Port = int(port.ContainerPort)
		}
	}
	if !internal && s.Port == 0 {
		return domain.Refuse(ErrUnsupportedWorkload, "a public app names no HTTP port")
	}
	if internal {
		s.Port = 0
	}
	probe := container.ReadinessProbe
	switch {
	case probe != nil && probe.HTTPGet != nil:
		s.Probe = probeSpec{HTTP: true, Port: probe.HTTPGet.Port.IntValue(), Path: probe.HTTPGet.Path}
	case probe != nil && probe.TCPSocket != nil:
		s.Probe = probeSpec{Port: probe.TCPSocket.Port.IntValue()}
	default:
		return domain.Refuse(ErrUnsupportedWorkload, "the workload has no readiness check")
	}
	if s.Probe.Port < 1 || s.Probe.Port > 65535 || (s.Probe.HTTP && !strings.HasPrefix(s.Probe.Path, "/")) {
		return domain.Refuse(ErrUnsupportedWorkload, "the readiness check %+v cannot be run", s.Probe)
	}
	return nil
}

func (s *containerSpec) readResources(resources corev1.ResourceRequirements) error {
	cpu, memory := resources.Limits.Cpu(), resources.Limits.Memory()
	if cpu.IsZero() || memory.IsZero() {
		return domain.Refuse(ErrUnsupportedWorkload, "the workload has no CPU or memory limit")
	}
	s.NanoCPUs = cpu.MilliValue() * 1_000_000
	s.MemoryBytes = memory.Value()
	s.CPURequestMilli = resources.Requests.Cpu().MilliValue()
	s.MemoryRequest = resources.Requests.Memory().Value()
	return nil
}

// diskMounts drops the scratch mounts the cluster render adds (/tmp, /var/cache, /var/run): a
// single host gives every container its own capped tmpfs instead.
func diskMounts(mounts []corev1.VolumeMount) []corev1.VolumeMount {
	kept := make([]corev1.VolumeMount, 0, len(mounts))
	for _, mount := range mounts {
		if mount.MountPath != "/tmp" && !apphost.IsSystemScratchPath(mount.MountPath) {
			kept = append(kept, mount)
		}
	}
	return kept
}

func (s *containerSpec) readDisk(claim *corev1.PersistentVolumeClaim, mounts []corev1.VolumeMount) error {
	if claim == nil {
		if len(mounts) != 0 {
			return domain.Refuse(ErrUnsupportedWorkload, "a volume is mounted without a disk")
		}
		return nil
	}
	if len(mounts) != 1 || mounts[0].MountPath == "" {
		return domain.Refuse(ErrUnsupportedWorkload, "the disk is not mounted once")
	}
	s.DiskClaim, s.DiskMountPath = claim.Name, mounts[0].MountPath
	return nil
}

// pullAuth reads the one registry login back out of the rendered pull secret.
func pullAuth(secret *corev1.Secret) (*registryAuth, error) {
	if secret == nil {
		return nil, nil
	}
	var config struct {
		Auths map[string]struct{ Username, Password string } `json:"auths"`
	}
	if err := json.Unmarshal(secret.Data[corev1.DockerConfigJsonKey], &config); err != nil {
		return nil, domain.Refuse(ErrUnsupportedWorkload, "the pull secret cannot be read")
	}
	for registry, login := range config.Auths {
		if strings.Contains(registry, "://") {
			continue // Docker Hub's legacy key; the plain host carries the same login
		}
		return &registryAuth{Registry: registry, Username: login.Username, Password: login.Password}, nil
	}
	return nil, domain.Refuse(ErrUnsupportedWorkload, "the pull secret names no registry")
}

// header is the X-Registry-Auth value the engine pulls with.
func (a *registryAuth) header() string {
	if a == nil {
		return ""
	}
	encoded, _ := json.Marshal(map[string]string{"username": a.Username, "password": a.Password, "serveraddress": a.Registry})
	return base64.URLEncoding.EncodeToString(encoded)
}
