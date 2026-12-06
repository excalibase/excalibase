package engineproxy

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Tenant databases share one bridge, and the host firewall drops what one sends to
// another (EXC-683). What does pass is the platform's own containers on that bridge:
// provisioning, auth and graphql, and each project's CDC and document watchers, which reads its own
// database over it. Only the engine knows their addresses, so the proxy writes them down
// beside the bridges file, one line per address, "<network> <address>".

// watcherName is how provisioning names a project's watcher (provisioner.WatcherContainerName)
// and its document watcher (the docwatcher container).
var watcherName = regexp.MustCompile(`^excalibase-.+-(doc)?watcher$`)

type memberNetwork struct {
	Containers map[string]struct {
		Name        string
		IPv4Address string
		IPv6Address string
	}
}

type memberContainer struct {
	Config struct{ Image string }
}

// ResolveMembers answers a line for each platform container on each network: the ones
// TenantMembers names, and the ones named like a watcher that run an admitted watcher
// image. A network it cannot read is in the error and has no line, so the firewall
// keeps what it last had for it.
func (h *Handler) ResolveMembers(ctx context.Context, networks []string) ([]string, error) {
	var lines []string
	var problems []error
	for _, network := range networks {
		found, err := h.networkMembers(ctx, network)
		if err != nil {
			problems = append(problems, fmt.Errorf("network %s: %w", network, err))
			continue
		}
		for _, address := range found {
			lines = append(lines, network+" "+address)
		}
	}
	return lines, errors.Join(problems...)
}

func (h *Handler) networkMembers(ctx context.Context, network string) ([]string, error) {
	var listed memberNetwork
	err := h.inspect(ctx, "/networks/"+url.PathEscape(network), &listed)
	if errors.Is(err, errNoSuchThing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var addresses []string
	for id, endpoint := range listed.Containers {
		platform, err := h.isPlatformMember(ctx, id, endpoint.Name)
		if err != nil {
			return nil, err
		}
		if !platform {
			continue
		}
		for _, raw := range []string{endpoint.IPv4Address, endpoint.IPv6Address} {
			if raw == "" {
				continue
			}
			address, err := memberAddress(raw)
			if err != nil {
				return nil, err
			}
			addresses = append(addresses, address)
		}
	}
	sort.Strings(addresses)
	return addresses, nil
}

// memberAddress is the address of an endpoint's "<address>/<prefix>", as a host address.
func memberAddress(raw string) (string, error) {
	prefix, err := netip.ParsePrefix(raw)
	if err != nil {
		return "", fmt.Errorf("address %q: %w", raw, err)
	}
	return prefix.Addr().String(), nil
}

func (h *Handler) isPlatformMember(ctx context.Context, id, name string) (bool, error) {
	if slices.Contains(h.policy.TenantMembers, name) {
		return true, nil
	}
	if !watcherName.MatchString(name) || len(h.policy.CDCImages) == 0 {
		return false, nil
	}
	var found memberContainer
	if err := h.inspect(ctx, "/containers/"+url.PathEscape(id)+"/json", &found); err != nil {
		if errors.Is(err, errNoSuchThing) {
			return false, nil
		}
		return false, err
	}
	return slices.Contains(h.policy.CDCImages, strings.TrimSpace(found.Config.Image)), nil
}
