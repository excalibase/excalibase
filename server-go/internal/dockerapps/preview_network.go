package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
)

// A pull request's preview runs unreviewed code, so it never shares the project's network (EXC-660). The
// project's previews share one network of their own: it has none of the project's apps, only the edge, which routes
// to each preview by its own host, and the database only while an Admin let a preview read it. Another project's
// previews are on another bridge.

func isPreview(summary container.Summary) bool { return summary.Labels[labelPreview] == "true" }

func notAPreview(summary container.Summary) bool { return !isPreview(summary) }

// ensureAppNetwork makes the network an app of the project runs on: the project's, or a preview's own.
func (r *Runtime) ensureAppNetwork(ctx context.Context, project, database string, public, preview bool) error {
	if preview {
		return r.ensurePreviewNetwork(ctx, project, database, public)
	}
	return r.ensureProjectNetwork(ctx, project, database, public)
}

// previewNetworkOptions mark the network as a preview's, beside the project it belongs to.
func (r *Runtime) previewNetworkOptions(project string) network.CreateOptions {
	return r.networkOptionsFor(r.previewNetworkName(project),
		map[string]string{labelManaged: "true", labelProject: project, labelPreview: "true"})
}

// ensurePreviewNetwork makes the project's preview network and puts the edge on it while a preview is public. The
// edge joins with no alias: a preview is not given the platform's hostnames the way the project's apps are.
func (r *Runtime) ensurePreviewNetwork(ctx context.Context, project, database string, public bool) error {
	r.networkMu.Lock()
	defer r.networkMu.Unlock()
	name := r.previewNetworkName(project)
	inspect, err := r.engine.NetworkInspect(ctx, name, network.InspectOptions{})
	if errdefs.IsNotFound(err) {
		if _, err := r.engine.NetworkCreate(ctx, name, r.previewNetworkOptions(project)); err != nil && !errdefs.IsConflict(err) {
			return fmt.Errorf("create the previews' network: %w", err)
		}
		inspect, err = r.engine.NetworkInspect(ctx, name, network.InspectOptions{})
	}
	if err != nil {
		return fmt.Errorf("read the previews' network: %w", err)
	}
	if inspect.Labels[labelProject] != project || inspect.Labels[labelPreview] != "true" {
		return fmt.Errorf("network %s is not the previews' network of project %s", name, project)
	}
	if r.olderNetwork(inspect) {
		public = public || isMember(inspect, r.opts.EdgeContainer)
		if inspect, err = r.remakePreviewNetwork(ctx, project, inspect); err != nil {
			return err
		}
	}
	if err := r.rejoinPreviews(ctx, project, inspect); err != nil {
		return err
	}
	if err := r.syncPreviewDatabase(ctx, project, database, inspect); err != nil {
		return err
	}
	if !public {
		return nil
	}
	if err := r.joinAs(ctx, inspect, r.opts.EdgeContainer, nil); err != nil {
		return fmt.Errorf("attach the edge to the previews' network: %w", err)
	}
	return nil
}

// syncPreviewDatabase has the project's database on the previews' network exactly while a preview of the project may
// read it: its records say so, whatever containers are running.
func (r *Runtime) syncPreviewDatabase(ctx context.Context, project, database string, inspect network.Inspect) error {
	if database == "" {
		return nil
	}
	records, err := r.projectRecords(project)
	if err != nil {
		return err
	}
	wanted := slices.ContainsFunc(records, func(record *appRecord) bool { return record.Preview && record.PreviewDatabase })
	switch member := isMember(inspect, database); {
	case wanted && !member:
		if err := r.joinAs(ctx, inspect, database, nil); err != nil {
			return fmt.Errorf("put the project's database on the previews' network: %w", err)
		}
	case !wanted && member:
		if err := r.engine.NetworkDisconnect(ctx, inspect.Name, database, true); err != nil && !notMember(err) {
			return fmt.Errorf("take the project's database off the previews' network: %w", err)
		}
	}
	return nil
}

// previewApps are the project's preview containers, stopped ones too.
func (r *Runtime) previewApps(ctx context.Context, project string) ([]container.Summary, error) {
	list, err := r.listApps(ctx, labelProject, project, labelPreview, "true")
	if err != nil {
		return nil, fmt.Errorf("list the project's previews: %w", err)
	}
	return list, nil
}

// rejoinPreviews puts back any preview that is off the network: after a remake, or one interrupted at any step.
func (r *Runtime) rejoinPreviews(ctx context.Context, project string, inspect network.Inspect) error {
	previews, err := r.previewApps(ctx, project)
	if err != nil {
		return err
	}
	lives, err := r.liveSlots(project)
	if err != nil {
		return err
	}
	for id, settings := range appEndpoints(previews, lives) {
		if err := r.joinAs(ctx, inspect, id, settings); err != nil && !errdefs.IsNotFound(err) && !beingRemoved(err) {
			return fmt.Errorf("put preview container %s back on the previews' network: %w", id, err)
		}
	}
	return nil
}

// remakePreviewNetwork replaces a preview network an older release made, as remakeProjectNetwork does the project's.
func (r *Runtime) remakePreviewNetwork(ctx context.Context, project string, older network.Inspect) (network.Inspect, error) {
	previews, err := r.previewApps(ctx, project)
	if err != nil {
		return network.Inspect{}, err
	}
	lives, err := r.liveSlots(project)
	if err != nil {
		return network.Inspect{}, err
	}
	endpoints := appEndpoints(previews, lives)
	members := r.memberRefs(older, slices.Collect(maps.Keys(endpoints))...)
	for _, member := range members {
		if err := r.engine.NetworkDisconnect(ctx, older.Name, member, true); err != nil && !notMember(err) {
			return network.Inspect{}, errors.Join(fmt.Errorf("take %s off the older previews' network: %w", member, err),
				r.restoreMembers(ctx, older, members, endpoints, nil))
		}
	}
	if err := r.engine.NetworkRemove(ctx, older.Name); err != nil && !errdefs.IsNotFound(err) {
		return network.Inspect{}, errors.Join(fmt.Errorf("remove the older previews' network: %w", err),
			r.restoreMembers(ctx, older, members, endpoints, nil))
	}
	if _, err := r.engine.NetworkCreate(ctx, older.Name, r.previewNetworkOptions(project)); err != nil && !errdefs.IsConflict(err) {
		return network.Inspect{}, fmt.Errorf("make the previews' network again: %w", err)
	}
	return r.engine.NetworkInspect(ctx, older.Name, network.InspectOptions{})
}

// removePreviewNetwork takes the edge off the project's preview network and removes it. With onlyIfUnused it stays
// while a preview container or record of the project remains; a project teardown removes it regardless.
func (r *Runtime) removePreviewNetwork(ctx context.Context, project string, onlyIfUnused bool) error {
	r.networkMu.Lock()
	defer r.networkMu.Unlock()
	if onlyIfUnused {
		inUse, err := r.previewsRemain(ctx, project)
		if err != nil {
			return err
		}
		if inUse {
			return r.leavePreviewDatabaseUnlessRead(ctx, project)
		}
	}
	name := r.previewNetworkName(project)
	inspect, err := r.engine.NetworkInspect(ctx, name, network.InspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the previews' network: %w", err)
	}
	if inspect.Labels[labelProject] != project || inspect.Labels[labelPreview] != "true" {
		return fmt.Errorf("network %s is not the previews' network of project %s", name, project)
	}
	var errs []error
	for _, member := range r.memberRefs(inspect) {
		if err := r.engine.NetworkDisconnect(ctx, name, member, true); err != nil && !notMember(err) {
			errs = append(errs, fmt.Errorf("take %s off the previews' network: %w", member, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := r.engine.NetworkRemove(ctx, name); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove the previews' network: %w", err)
	}
	return nil
}

// leavePreviewDatabaseUnlessRead takes the database off a previews' network that stays, once no preview reads it.
func (r *Runtime) leavePreviewDatabaseUnlessRead(ctx context.Context, project string) error {
	database, err := r.opts.Projects.NamespaceOf(project)
	if err != nil {
		return nil // a project that is gone has no database left to take off
	}
	inspect, err := r.engine.NetworkInspect(ctx, r.previewNetworkName(project), network.InspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the previews' network: %w", err)
	}
	return r.syncPreviewDatabase(ctx, project, database, inspect)
}

// previewsRemain is whether a preview of the project still has a container or a record.
func (r *Runtime) previewsRemain(ctx context.Context, project string) (bool, error) {
	previews, err := r.previewApps(ctx, project)
	if err != nil || len(previews) > 0 {
		return len(previews) > 0, err
	}
	records, err := r.projectRecords(project)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(records, func(record *appRecord) bool { return record.Preview }), nil
}

// sweepPreviewNetworks removes a preview network no preview uses: what a removal stopped part-way leaves behind.
func (r *Runtime) sweepPreviewNetworks(ctx context.Context) error {
	networks, err := r.engine.NetworkList(ctx, network.ListOptions{Filters: labelFilter(labelPreview, "true")})
	if err != nil {
		return fmt.Errorf("list the previews' networks: %w", err)
	}
	var errs []error
	for _, listed := range networks {
		project := listed.Labels[labelProject]
		if project == "" || listed.Labels[labelPreview] != "true" || listed.Name != r.previewNetworkName(project) {
			continue
		}
		errs = append(errs, r.removePreviewNetwork(ctx, project, true))
	}
	return errors.Join(errs...)
}
