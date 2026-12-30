package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// networkOptions: internal unless the operator gave apps egress, so a project
// network has no route off it at all (ADR 0039), and where the engine can, no
// address on the host either (EXC-676).
func (r *Runtime) networkOptions(project string) network.CreateOptions {
	return r.networkOptionsFor(r.networkName(project), map[string]string{labelManaged: "true", labelProject: project})
}

// networkOptionsFor makes any network of the runtime's the same way: the name is the bridge's.
func (r *Runtime) networkOptionsFor(name string, labels map[string]string) network.CreateOptions {
	options := network.CreateOptions{Driver: "bridge", Internal: !r.opts.Egress, Labels: labels}
	switch {
	case r.opts.Egress && r.opts.Isolate:
		options.Options = map[string]string{"isolate": "true"}
	case r.isolatedGateway():
		options.Options = IsolatedGatewayOptions()
	case !r.opts.Isolate:
		options.Options = FencedBridgeOptions(name)
	}
	return options
}

// ensureProjectNetwork makes the project's network and puts its database on
// it, and the edge while the project has a public app. Nothing else joins but
// the project's own apps, put back if a remake took them off.
func (r *Runtime) ensureProjectNetwork(ctx context.Context, project, database string, public bool) error {
	r.networkMu.Lock()
	defer r.networkMu.Unlock()
	inspect, err := r.projectNetwork(ctx, project)
	if err != nil {
		return err
	}
	others, err := r.otherDatabases(ctx, project)
	if err != nil {
		return err
	}
	if r.olderNetwork(inspect) {
		public = public || isMember(inspect, r.opts.EdgeContainer)
		if inspect, err = r.remakeProjectNetwork(ctx, project, append([]string{database}, others...), inspect); err != nil {
			return err
		}
	}
	if err := r.joinDatabase(ctx, inspect.Name, database); err != nil {
		return fmt.Errorf("attach the project's database to its network: %w", err)
	}
	if err := r.joinOthers(ctx, inspect, others); err != nil {
		return err
	}
	if err := r.rejoinApps(ctx, project, inspect); err != nil {
		return err
	}
	if !public {
		return nil
	}
	if err := r.joinEdge(ctx, inspect); err != nil {
		return fmt.Errorf("attach the edge to the project's network: %w", err)
	}
	return nil
}

// projectNetwork reads the project's network, making it when it is not there yet.
func (r *Runtime) projectNetwork(ctx context.Context, project string) (network.Inspect, error) {
	name := r.networkName(project)
	inspect, err := r.engine.NetworkInspect(ctx, name, network.InspectOptions{})
	if errdefs.IsNotFound(err) {
		if _, err := r.engine.NetworkCreate(ctx, name, r.networkOptions(project)); err != nil && !errdefs.IsConflict(err) {
			return inspect, fmt.Errorf("create the project's network: %w", err)
		}
		inspect, err = r.engine.NetworkInspect(ctx, name, network.InspectOptions{})
	}
	if err != nil {
		return inspect, fmt.Errorf("read the project's network: %w", err)
	}
	if inspect.Labels[labelProject] != project {
		return inspect, fmt.Errorf("network %s does not belong to project %s", name, project)
	}
	return inspect, nil
}

// otherDatabases are the scopes of the project container's other databases, which its apps reach too.
func (r *Runtime) otherDatabases(ctx context.Context, project string) ([]string, error) {
	if r.opts.ContainerDatabases == nil {
		return nil, nil
	}
	others, err := r.opts.ContainerDatabases.OtherDatabasesOf(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("read the other databases of project %s: %w", project, err)
	}
	return others, nil
}

// joinOthers puts the container's other databases on the network. One not built yet, or being removed, is
// skipped: the reconcile puts it on once it is there.
func (r *Runtime) joinOthers(ctx context.Context, inspect network.Inspect, others []string) error {
	for _, other := range others {
		if err := r.joinDatabase(ctx, inspect.Name, other); err != nil && !errdefs.IsNotFound(err) && !beingRemoved(err) {
			return fmt.Errorf("attach the project's database %s to its network: %w", other, err)
		}
	}
	return nil
}

// joinDatabase puts a database on a network under <its container>.apps.internal beside its own name. Apps search
// apps.internal first, and on a network with no way out that lookup fails in a way musl does not look past, so the
// bare name resolves only if the database answers there too (EXC-1224). One already on the network is never moved:
// that cuts it off its apps, for up to a minute on a busy engine. The provisioner names it when it next starts it.
func (r *Runtime) joinDatabase(ctx context.Context, networkName, database string) error {
	// The database is known by its container id; apps know it by its container name.
	inspect, err := r.engine.ContainerInspect(ctx, database)
	if err != nil {
		return err
	}
	alias := strings.TrimPrefix(inspect.Name, "/") + "." + engineproxy.AppServiceDomain
	if inspect.NetworkSettings != nil {
		if endpoint := inspect.NetworkSettings.Networks[networkName]; endpoint != nil {
			if !slices.Contains(endpoint.Aliases, alias) {
				r.unnamed.Store(database, true)
			}
			return nil
		}
	}
	err = r.connect(ctx, networkName, database, &network.EndpointSettings{Aliases: []string{alias}})
	if err == nil {
		return nil
	}
	// Without the name it still belongs on the network.
	return errors.Join(err, r.connect(ctx, networkName, database, nil))
}

// reportUnnamed tells the install's owner what an app on Alpine cannot find yet. With a way out, and on Podman, the
// database's own name resolves without the alias.
func (r *Runtime) reportUnnamed() {
	count := 0
	r.unnamed.Range(func(_, _ any) bool { count++; return true })
	if r.opts.Egress || r.opts.Isolate || count == 0 {
		return
	}
	log.Printf("WARN: app networks: %d database(s) do not have the name Alpine apps need, so such an app cannot resolve its "+
		"database; pause and resume each project to give it the name", count)
}

// projectEdgeSettings are how the edge joins a project's network: under the platform's hostnames.
func (r *Runtime) projectEdgeSettings() *network.EndpointSettings {
	return &network.EndpointSettings{Aliases: slices.Clone(r.opts.EdgeAliases)}
}

// joinEdge puts the edge on the network under the platform's hostnames, so apps reach them through it.
func (r *Runtime) joinEdge(ctx context.Context, inspect network.Inspect) error {
	if isMember(inspect, r.opts.EdgeContainer) {
		return nil
	}
	return r.connect(ctx, inspect.Name, r.opts.EdgeContainer, r.projectEdgeSettings())
}

func (r *Runtime) joinAs(ctx context.Context, inspect network.Inspect, container string, settings *network.EndpointSettings) error {
	if isMember(inspect, container) {
		return nil
	}
	return r.connect(ctx, inspect.Name, container, settings)
}

func isMember(inspect network.Inspect, container string) bool {
	for id, member := range inspect.Containers {
		if id == container || member.Name == container {
			return true
		}
	}
	return false
}

func (r *Runtime) connect(ctx context.Context, networkName, container string, settings *network.EndpointSettings) error {
	err := r.engine.NetworkConnect(ctx, networkName, container, settings)
	if err != nil && !alreadyMember(err) {
		return err
	}
	return nil
}

// alreadyMember: a stopped container is not listed among a network's members
// but is still configured on it, and the engines refuse to add it twice.
func alreadyMember(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "already exists") || strings.Contains(message, "already connected") ||
		strings.Contains(message, "already attached")
}

// removeProjectNetwork takes the database and the edge off the network first:
// a stopped database still configured on a removed network would never start.
func (r *Runtime) removeProjectNetwork(ctx context.Context, project, database string) error {
	r.networkMu.Lock()
	defer r.networkMu.Unlock()
	name := r.networkName(project)
	inspect, err := r.engine.NetworkInspect(ctx, name, network.InspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the project's network: %w", err)
	}
	configured, err := r.configuredMembers(ctx, name)
	if err != nil {
		return err
	}
	var errs []error
	for _, member := range r.memberRefs(inspect, append([]string{database, r.opts.EdgeContainer}, configured...)...) {
		if err := r.engine.NetworkDisconnect(ctx, name, member, true); err != nil && !notMember(err) {
			errs = append(errs, fmt.Errorf("take %s off the project's network: %w", member, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := r.engine.NetworkRemove(ctx, name); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove the project's network: %w", err)
	}
	return nil
}

// configuredMembers are the managed containers configured on a network, stopped ones too, which the
// network's inspect does not list: one left on a removed network would never start again.
func (r *Runtime) configuredMembers(ctx context.Context, networkName string) ([]string, error) {
	filter := labelFilter()
	filter.Add("network", networkName)
	list, err := r.engine.ContainerList(ctx, container.ListOptions{All: true, Filters: filter})
	if err != nil {
		return nil, fmt.Errorf("list the containers on %s: %w", networkName, err)
	}
	ids := make([]string, 0, len(list))
	for _, found := range list {
		ids = append(ids, found.ID)
	}
	return ids, nil
}

func notMember(err error) bool {
	message := strings.ToLower(err.Error())
	return errdefs.IsNotFound(err) || beingRemoved(err) || strings.Contains(message, "is not connected") || strings.Contains(message, "not attached")
}

// beingRemoved: a deploy, a pause or a delete is removing the container, and the engine refuses to
// connect or disconnect it. Whatever lists containers cannot know in advance, so the engine's word is read.
func beingRemoved(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "marked for removal")
}

// Reconcile puts each serving project's database, and the edge where a route
// is public, back on the project's network: a recreated container (an upgrade)
// comes back on none of them.
func (r *Runtime) Reconcile(ctx context.Context) error {
	// Apart from the networks: a record that cannot be read must not stop the count of executable disks.
	return errors.Join(r.scanExecDisks(ctx), r.reconcileNetworks(ctx))
}

func (r *Runtime) reconcileNetworks(ctx context.Context) error {
	records, err := r.projectRecords("")
	if err != nil {
		return err
	}
	public, previewPublic := map[string]bool{}, map[string]bool{}
	var errs []error
	for _, record := range records {
		routed := public
		if record.Preview {
			routed = previewPublic
		}
		rendered, err := r.renderRoute(record)
		if err != nil {
			// The others' bridges still get remade; this one's route is read as public, which only keeps the edge on.
			errs = append(errs, fmt.Errorf("project %s: %w", record.Project, err))
			routed[record.Project] = true
			continue
		}
		routed[record.Project] = routed[record.Project] || rendered != ""
	}
	for project, routed := range previewPublic {
		// A project that is gone has no database to put on the network; its previews are still seen to. One that
		// cannot be looked up says nothing, so its database is left to the next pass and the failure reported.
		database, err := r.opts.Projects.NamespaceOf(project)
		if errors.Is(err, storage.ErrReadFailed) {
			errs = append(errs, fmt.Errorf("project %s: %w", project, err))
		}
		if err := r.ensurePreviewNetwork(ctx, project, database, routed); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", project, err))
		}
	}
	errs = append(errs, r.sweepPreviewNetworks(ctx))
	for project, routed := range public {
		database, err := r.opts.Projects.NamespaceOf(project)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := r.ensureProjectNetwork(ctx, project, database, routed); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", project, err))
		}
	}
	errs = append(errs, r.sweepPreDeploys(ctx))
	return errors.Join(append(errs, r.remakeLeftover(ctx, public))...)
}

// remakeLeftover remakes an older project network with no app record, which DeleteAppWorkload's
// removal, interrupted, leaves: its database is attached to it, and may not start on an older bridge.
func (r *Runtime) remakeLeftover(ctx context.Context, walked map[string]bool) error {
	networks, err := r.engine.NetworkList(ctx, network.ListOptions{Filters: labelFilter()})
	if err != nil {
		return fmt.Errorf("list the project networks: %w", err)
	}
	var errs []error
	for _, listed := range networks {
		project := listed.Labels[labelProject]
		if _, seen := walked[project]; seen || project == "" || listed.Name != r.networkName(project) || !r.olderNetwork(listed) {
			continue
		}
		database, err := r.opts.Projects.NamespaceOf(project)
		if err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", project, err))
			continue
		}
		if err := r.ensureProjectNetwork(ctx, project, database, false); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", project, err))
		}
	}
	return errors.Join(errs...)
}

// KeepReconciled runs Reconcile every interval until ctx ends.
func (r *Runtime) KeepReconciled(ctx context.Context, interval time.Duration, report func(error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for first := true; ; first = false {
		if err := r.Reconcile(ctx); err != nil {
			report(err)
		}
		if first {
			r.reportUnnamed()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
