package engineproxy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

// The egress limiter (EXC-899) is a short-lived helper that sets a token-bucket
// qdisc on an app's network interface, from inside the app's network namespace,
// so the app itself never holds NET_ADMIN. It is the one container that may
// carry the capability, and only as the digest-pinned image the operator listed,
// in an app container's namespace, holding that capability and nothing else.

const netAdminCapability = "NET_ADMIN"

func (p Policy) isLimiter(image string) bool { return slices.Contains(p.LimiterImages, image) }

// joinImages are the images that may run in a managed container's network namespace.
func (p Policy) joinImages() []string {
	return append(slices.Clone(p.NetnsJoinImages), p.LimiterImages...)
}

// limiterGrant decides whether this create is the limiter holding NET_ADMIN.
// It refuses NET_ADMIN to anything else, and refuses the limiter any other right.
func (p Policy) limiterGrant(image string, hostConfig map[string]any) (bool, error) {
	value, asked := hostConfig["CapAdd"]
	if !asked || isUnset(value) {
		return false, nil
	}
	capabilities, err := stringList("CapAdd", value)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(capabilities, isNetAdmin) {
		return false, nil
	}
	if !p.isLimiter(image) {
		return false, refuse("HostConfig.CapAdd %q is not allowed", netAdminCapability)
	}
	if len(capabilities) != 1 || capabilities[0] != netAdminCapability {
		return false, refuse("the egress limiter may add NET_ADMIN and nothing else")
	}
	if err := checkLimiterShape(hostConfig); err != nil {
		return false, err
	}
	return true, nil
}

func isNetAdmin(capability string) bool {
	return strings.TrimPrefix(strings.ToUpper(capability), "CAP_") == netAdminCapability
}

// checkLimiterShape: the helper runs in another container's namespace with
// every other capability dropped and no way to gain one, under the default runtime.
func checkLimiterShape(hostConfig map[string]any) error {
	if _, joins := netnsJoin(hostConfig["NetworkMode"]); !joins {
		return refuse("the egress limiter runs only in another container's network namespace")
	}
	drop, err := stringList("CapDrop", hostConfig["CapDrop"])
	if err != nil || len(drop) != 1 || drop[0] != "ALL" {
		return refuse("the egress limiter must drop ALL capabilities")
	}
	options, err := stringList("SecurityOpt", hostConfig["SecurityOpt"])
	if err != nil || !slices.ContainsFunc(options, func(o string) bool { return strings.HasPrefix(o, "no-new-privileges") }) {
		return refuse("the egress limiter must run with no-new-privileges")
	}
	if runtime, _ := hostConfig["Runtime"].(string); runtime != "" {
		return refuse("the egress limiter runs under the default runtime")
	}
	return nil
}

// requireLimiterTarget lets the limiter join an app container and nothing else:
// not a project's database, not a platform service, whose namespace NET_ADMIN could rewire.
func (h *Handler) requireLimiterTarget(ctx context.Context, body []byte) error {
	var create struct{ Image string }
	if json.Unmarshal(body, &create) != nil || !h.policy.isLimiter(create.Image) {
		return nil
	}
	target := NetnsJoinTarget(body)
	if target == "" {
		return nil
	}
	labels, err := h.managedLabels(ctx, target)
	if err != nil {
		return err
	}
	if labels[componentLabel] != componentApp {
		return refuse("the egress limiter joins an app's network namespace, not %s's", target)
	}
	return nil
}
