package provisioner

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
)

// Tenant containers made before EXC-683 hold NET_RAW, which lets one forge another's source address or spoof ARP on the
// shared tenants bridge, where the host firewall's passes match by address. New ones drop it (capDrop); these are found
// here, and recreated only when an operator asks (netraw_recreate.go): a database is never restarted unasked.

// NetRawContainer is a tenant container that still holds NET_RAW.
type NetRawContainer struct {
	Name    string `json:"name"`
	Running bool   `json:"running"`
}

// NetRawRecreator finds the tenant containers that hold NET_RAW and recreates one without it.
type NetRawRecreator interface {
	ContainersWithNetRaw(ctx context.Context) ([]NetRawContainer, error)
	RecreateWithoutNetRaw(ctx context.Context, name string) error
}

// holdsNetRaw says whether a container keeps NET_RAW: Docker's defaults include it, so it does unless dropped.
func holdsNetRaw(host *container.HostConfig) bool {
	if host == nil {
		return true
	}
	if host.Privileged {
		return true
	}
	for _, dropped := range host.CapDrop {
		switch strings.TrimPrefix(strings.ToUpper(dropped), "CAP_") {
		case "ALL", "NET_RAW":
			return false
		}
	}
	return true
}

// joinsNetnsOf is the container whose network namespace this one runs in, by id or name; empty for one on a network.
func joinsNetnsOf(host *container.HostConfig) string {
	if host == nil {
		return ""
	}
	shared, joins := strings.CutPrefix(string(host.NetworkMode), "container:")
	if !joins {
		return ""
	}
	return shared
}

// managedContainers inspects every managed container: the provisioner's own, and only those.
func (r *RealDockerClient) managedContainers(ctx context.Context) ([]container.InspectResponse, error) {
	list, err := r.c.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("label", excalibaseLabel+"=true")),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	inspected := make([]container.InspectResponse, 0, len(list))
	for _, listed := range list {
		found, err := r.c.ContainerInspect(ctx, listed.ID)
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", listed.ID, err)
		}
		inspected = append(inspected, found)
	}
	return inspected, nil
}

func containerName(found container.InspectResponse) string {
	return strings.TrimPrefix(found.Name, "/")
}

// onTenants is a container on the tenants network, or one that runs in the network namespace of one.
func (r *RealDockerClient) onTenants(found container.InspectResponse, all []container.InspectResponse) bool {
	if r.netName == "" {
		return false
	}
	if found.NetworkSettings != nil {
		if _, joined := found.NetworkSettings.Networks[r.netName]; joined {
			return true
		}
	}
	shared := joinsNetnsOf(found.HostConfig)
	if shared == "" {
		return false
	}
	for _, other := range all {
		if (other.ID == shared || containerName(other) == shared) && other.ID != found.ID {
			return r.onTenants(other, nil)
		}
	}
	return false
}

// ContainersWithNetRaw names the managed tenant containers that hold NET_RAW, by name.
func (r *RealDockerClient) ContainersWithNetRaw(ctx context.Context) ([]NetRawContainer, error) {
	all, err := r.managedContainers(ctx)
	if err != nil {
		return nil, err
	}
	var found []NetRawContainer
	for _, one := range all {
		if !isSetAside(containerName(one)) && holdsNetRaw(one.HostConfig) && r.onTenants(one, all) {
			found = append(found, NetRawContainer{Name: containerName(one), Running: one.State != nil && one.State.Running})
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Name < found[j].Name })
	return found, nil
}

// withoutName is the containers except the one named.
func withoutName(all []container.InspectResponse, name string) []container.InspectResponse {
	return slices.DeleteFunc(slices.Clone(all), func(one container.InspectResponse) bool { return containerName(one) == name })
}
