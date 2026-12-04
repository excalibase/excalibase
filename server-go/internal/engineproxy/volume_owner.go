package engineproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// A named volume belongs to the project, app or build its labels name
// (EXC-682). Every volume create must name an owner, and a container mounts a
// volume only when each owner label the volume carries is the container's
// own: an app cannot mount a sibling's disk, nor a project another's.
var OwnerLabels = []string{"excalibase.project", "excalibase.app", "excalibase.build", FunctionOwnerLabel}

// FunctionOwnerLabel names the function runtime a secret volume belongs to (EXC-965). Only that
// runtime mounts the volume, read-only, and the platform's never-started filler writes it once.
const FunctionOwnerLabel = "excalibase.function"

// componentFunctionFiller marks the container that writes a function's secret volume.
const componentFunctionFiller = "function-secret-fill"

// SharedReadOnlyLabel marks a platform-owned volume, such as the readiness probe's, that any app may
// mount read-only and none may write. SharedFillLabel on a container lets it mount such a volume
// writable, which the platform does once, to fill it, in a container it never starts.
const (
	SharedReadOnlyLabel = "excalibase.shared-readonly"
	SharedFillLabel     = "excalibase.shared-fill"
)

// requireVolumeOwner refuses a volume that names no owner.
func requireVolumeOwner(raw any) error {
	labels, _ := raw.(map[string]any)
	if shared, _ := labels[SharedReadOnlyLabel].(string); shared == "true" {
		return nil
	}
	for _, key := range OwnerLabels {
		if value, _ := labels[key].(string); value != "" {
			return nil
		}
	}
	return refuse("a volume must name its owner in one of %s", strings.Join(OwnerLabels, ", "))
}

// createVolumes is the part of a container create that names volumes.
type createVolumes struct {
	Labels map[string]string
	// Volumes are the anonymous volumes the create declares, each a path in the container.
	Volumes    map[string]json.RawMessage
	HostConfig struct {
		UsernsMode string
		Binds      []string
		Mounts     []struct {
			Type     string
			Source   string
			ReadOnly bool
		}
	}
}

// namedVolume is one named volume a create mounts, and whether it may be written through that mount.
type namedVolume struct {
	name     string
	readOnly bool
}

// named lists the named volumes the create mounts, binds first.
func (c createVolumes) named() []namedVolume {
	var named []namedVolume
	for _, bind := range c.HostConfig.Binds {
		if source, _, _ := strings.Cut(bind, ":"); source != "" {
			named = append(named, namedVolume{name: source})
		}
	}
	for _, mount := range c.HostConfig.Mounts {
		if mount.Type == "volume" && mount.Source != "" {
			named = append(named, namedVolume{name: mount.Source, readOnly: mount.ReadOnly})
		}
	}
	return named
}

// requireVolumes is requireOwnVolumes, and holds a function runtime to its own secret volume alone.
func (h *Handler) requireVolumes(ctx context.Context, create createVolumes) error {
	if err := h.requireNoAnonymousAppVolume(create); err != nil {
		return err
	}
	if err := checkFunctionRuntimeMounts(create.Labels, create.named()); err != nil {
		return err
	}
	if err := h.requireFunctionVolume(ctx, create); err != nil {
		return err
	}
	return h.requireOwnVolumes(ctx, create)
}

// requireFunctionVolume refuses a function runtime's mount of a volume that is not a function's secret
// volume, a shared read-only one among them.
func (h *Handler) requireFunctionVolume(ctx context.Context, create createVolumes) error {
	if create.Labels[componentLabel] != ComponentFunctionRuntime {
		return nil
	}
	for _, mounted := range create.named() {
		var volume struct{ Labels map[string]string }
		if err := h.inspect(ctx, volumesPath+url.PathEscape(mounted.name), &volume); err != nil && !errors.Is(err, errNoSuchThing) {
			return err
		} else if volume.Labels[FunctionOwnerLabel] == "" {
			return refuse("a function runtime mounts its own secret volume, not %q", mounted.name)
		}
	}
	return nil
}

// requireOwnVolumes refuses a create that mounts a volume which does not
// exist, is not managed, or belongs to someone else. The engine would create
// a missing named volume unlabelled, so it is refused rather than created.
func (h *Handler) requireOwnVolumes(ctx context.Context, create createVolumes) error {
	for _, mounted := range create.named() {
		name := mounted.name
		var volume struct{ Labels map[string]string }
		err := h.inspect(ctx, volumesPath+url.PathEscape(name), &volume)
		if errors.Is(err, errNoSuchThing) {
			return refuse("volume %q does not exist; create it first", name)
		}
		if err != nil {
			return err
		}
		if volume.Labels[h.policy.ManagedLabel] != "true" {
			return refuse("volume %q is not one provisioning manages", name)
		}
		if volume.Labels[SharedReadOnlyLabel] == "true" {
			if err := CheckSharedMount(name, mounted.readOnly, create.Labels); err != nil {
				return err
			}
			if !mounted.readOnly {
				if err := h.requireUnfilled(ctx, name); err != nil {
					return err
				}
			}
			continue
		}
		if err := h.checkVolumeOwners(name, volume.Labels, create.Labels); err != nil {
			return err
		}
		if err := checkVolumeRange(name, volume.Labels, create.HostConfig.UsernsMode); err != nil {
			return err
		}
	}
	return nil
}

// requireNoAnonymousAppVolume: where app disks are kept under a noexec root, an app container declares no
// anonymous volume either, which the engine would keep as an executable directory of its own (EXC-844).
func (h *Handler) requireNoAnonymousAppVolume(create createVolumes) error {
	if h.policy.AppDiskRoot == "" || create.Labels[AppDiskLabel] == "" {
		return nil
	}
	if len(create.Volumes) > 0 {
		return refuse("an app container declares no anonymous volumes")
	}
	for _, mount := range create.HostConfig.Mounts {
		if mount.Type == "volume" && mount.Source == "" {
			return refuse("an app container mounts no anonymous volume")
		}
	}
	return nil
}

// requireAppDiskForApp: where app disks are kept under a noexec root, an app container mounts only app
// disks, which the proxy made bound under that root; any other volume would be an executable one (EXC-844).
func (h *Handler) requireAppDiskForApp(name string, volume, container map[string]string) error {
	if h.policy.AppDiskRoot != "" && container[AppDiskLabel] != "" && volume[AppDiskLabel] == "" {
		return refuse("volume %q is not an app disk; an app container mounts only app disks", name)
	}
	return nil
}

// checkVolumeOwners holds a mount to the volume's owner labels, a function's secret volume to its runtime and filler, and an app's mounts to app disks where those are kept under a noexec root.
func (h *Handler) checkVolumeOwners(name string, volume, container map[string]string) error {
	if err := CheckVolumeOwner(name, VolumeOwners(h.policy.VolumePrefix, name, volume), container); err != nil {
		return err
	}
	if err := checkFunctionVolumeMount(name, volume, container); err != nil {
		return err
	}
	return h.requireAppDiskForApp(name, volume, container)
}

// checkFunctionRuntimeMounts: a function runtime runs tenant code, so it mounts no volume but its own
// secret volume, one at most, and never writable.
func checkFunctionRuntimeMounts(container map[string]string, named []namedVolume) error {
	if container[componentLabel] != ComponentFunctionRuntime {
		return nil
	}
	if len(named) > 1 {
		return refuse("a function runtime mounts its secret volume and nothing else")
	}
	for _, mounted := range named {
		if !mounted.readOnly {
			return refuse("a function runtime mounts its secret volume read-only: %q", mounted.name)
		}
	}
	return nil
}

// checkFunctionVolumeMount admits a function's secret volume to its runtime (which requireVolumes holds
// to read-only) and to its filler, the platform's never-started container, writable.
func checkFunctionVolumeMount(name string, volume, container map[string]string) error {
	if volume[FunctionOwnerLabel] == "" {
		return nil
	}
	switch {
	case container[componentLabel] == ComponentFunctionRuntime:
		return nil
	case container[componentLabel] == componentFunctionFiller && container[SharedFillLabel] == "true":
		return nil
	}
	return refuse("volume %q is a function's secret: only that runtime mounts it, read-only, and its filler writes it", name)
}

// checkVolumeRange: a volume that carries its app's user range is mounted only
// by a container in exactly that range, and one that carries none only by a
// container in none, so an app is never put where another's files are owned.
func checkVolumeRange(name string, labels map[string]string, mode string) error {
	want := ""
	if label := labels[UsernsLabel]; label != "" {
		want = UsernsModeOf(label)
	}
	if mode != want {
		return refuse("volume %q is owned in user range %q; this container runs in %q", name, want, mode)
	}
	return nil
}

// legacyDatabaseSuffix ends the name of a project's MySQL data volume,
// <prefix><project>-mysql, which v1.6 created labelled managed and nothing else.
const legacyDatabaseSuffix = "-mysql"

// VolumeOwners is the owner labels a volume names. A managed volume that names
// none and is called <prefix><project>-mysql is a v1.6 MySQL data volume: the
// engine never adds a label to an existing volume, so its owner is the project
// its name encodes, the one label provisioning now creates it with. The name
// maps to exactly one project, so it admits exactly the containers the
// labelled volume would.
func VolumeOwners(prefix, name string, labels map[string]string) map[string]string {
	owners := map[string]string{}
	for _, key := range OwnerLabels {
		if value := labels[key]; value != "" {
			owners[key] = value
		}
	}
	if len(owners) > 0 || labels[ManagedLabel] != "true" || prefix == "" {
		return owners
	}
	rest, prefixed := strings.CutPrefix(name, prefix)
	project, suffixed := strings.CutSuffix(rest, legacyDatabaseSuffix)
	if prefixed && suffixed && project != "" {
		owners[OwnerLabels[0]] = project
	}
	return owners
}

// CheckVolumeOwner admits a container carrying every owner label the volume does.
func CheckVolumeOwner(name string, volume, container map[string]string) error {
	owned := false
	for _, key := range OwnerLabels {
		owner := volume[key]
		if owner == "" {
			continue
		}
		owned = true
		if container[key] != owner {
			return refuse("volume %q belongs to %s=%s; this container is not it", name, key, owner)
		}
	}
	if !owned {
		return refuse("volume %q names no owner", name)
	}
	return nil
}

// CheckSharedMount admits a shared volume read-only, and writable only to the container the
// platform labelled to fill it.
func CheckSharedMount(name string, readOnly bool, container map[string]string) error {
	if readOnly || container[SharedFillLabel] == "true" {
		return nil
	}
	return refuse("volume %q is shared and read-only; only its filler may write it", name)
}

// volumesPath is the engine API path of the volumes.
const volumesPath = "/volumes/"

// infoPath is the engine endpoint that reports its security options and daemon settings.
const infoPath = "/info"

// sharedReadySuffix ends the name of the marker volume the platform makes once a shared volume is filled.
const sharedReadySuffix = "-ready"

// requireUnfilled refuses to write a shared volume that already has its ready marker: the label
// that admits a writer is the caller's own, so the marker is what says the volume is final.
func (h *Handler) requireUnfilled(ctx context.Context, name string) error {
	var marker struct{ Name string }
	err := h.inspect(ctx, volumesPath+url.PathEscape(name+sharedReadySuffix), &marker)
	if errors.Is(err, errNoSuchThing) {
		return nil
	}
	if err != nil {
		return err
	}
	return refuse("volume %q is filled and read-only", name)
}

// requireMarkerOrphaned refuses to delete a ready marker while the volume it vouches for exists:
// without the marker a writable filler is admitted again, so the marker goes only after its volume.
func (h *Handler) requireMarkerOrphaned(ctx context.Context, name string) error {
	base, isMarker := strings.CutSuffix(name, sharedReadySuffix)
	if !isMarker || base == "" {
		return nil
	}
	var volume struct{ Name string }
	err := h.inspect(ctx, volumesPath+url.PathEscape(base), &volume)
	if errors.Is(err, errNoSuchThing) {
		return nil
	}
	if err != nil {
		return err
	}
	return refuse("volume %q is filled; its ready marker %q stays while it exists", base, name)
}
