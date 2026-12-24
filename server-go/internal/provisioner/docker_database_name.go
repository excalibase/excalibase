package provisioner

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/docker/docker/api/types/network"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// namingLimit bounds each call that takes a stopped database off a network or puts it back:
// a caller that ends between the two must not leave it off.
const namingLimit = time.Minute

// nameBeforeStart gives a stopped database <its container>.apps.internal on the project networks it is already on
// (EXC-1224). Apps search apps.internal, and on a network with no way out an Alpine app finds the database only
// under that name. A network alias is set by joining again, which cuts a running database off its apps, so it is
// done here, before a start, and never to a running one. Every start comes through here, watchers' and gateways'
// too: anything but a database is left alone. It never fails the start.
func (r *RealDockerClient) nameBeforeStart(ctx context.Context, id string) {
	inspect, err := r.c.ContainerInspect(ctx, id)
	if err != nil || inspect.ContainerJSONBase == nil || inspect.State == nil || inspect.State.Running {
		return // the start says what is wrong, if anything is
	}
	name := strings.TrimPrefix(inspect.Name, "/")
	if !isDatabaseName(name) {
		return
	}
	alias := name + "." + engineproxy.AppServiceDomain
	for _, joined := range otherNetworks(inspect, r.netName) {
		if endpoint := inspect.NetworkSettings.Networks[joined]; endpoint != nil && slices.Contains(endpoint.Aliases, alias) {
			continue
		}
		if r.isProjectNetwork(ctx, joined) {
			r.rejoinNamed(ctx, id, joined, alias)
		}
	}
}

// isDatabaseName says whether a container is a project's database, by the name apps know it by.
func isDatabaseName(name string) bool {
	return strings.HasSuffix(name, "-"+postgresContainerRole) || strings.HasSuffix(name, "-"+mysqlContainerRole)
}

// isProjectNetwork: the app runtime labels a network with its project. The engine proxy refuses even a look at
// any other, such as the watchers'.
func (r *RealDockerClient) isProjectNetwork(ctx context.Context, name string) bool {
	found, err := r.c.NetworkInspect(ctx, name, network.InspectOptions{})
	return err == nil && found.Labels[projectLabel] != ""
}

// rejoinNamed takes a stopped database off a network and puts it back under alias. A disconnect that failed may
// still have been carried out, only its answer lost, so it joins again either way.
func (r *RealDockerClient) rejoinNamed(ctx context.Context, id, networkName, alias string) {
	if err := r.namingStep(ctx, func(ctx context.Context) error {
		return r.c.NetworkDisconnect(ctx, networkName, id, true)
	}); err != nil {
		log.Printf("WARN: database %s: take it off %s: %v", id, networkName, err)
	}
	join := func(endpoint *network.EndpointSettings) error {
		return r.namingStep(ctx, func(ctx context.Context) error {
			return r.c.NetworkConnect(ctx, networkName, id, endpoint)
		})
	}
	err := join(&network.EndpointSettings{Aliases: []string{alias}})
	if err == nil {
		return
	}
	log.Printf("WARN: database %s keeps no name on %s: %v", id, networkName, err)
	if err := join(nil); err != nil && !alreadyConnected(err) {
		log.Printf("WARN: database %s is off %s until the next network pass: %v", id, networkName, err)
	}
}

// namingStep bounds one call apart from the caller's deadline and the other calls'.
func (r *RealDockerClient) namingStep(ctx context.Context, call func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), namingLimit)
	defer cancel()
	return call(ctx)
}
