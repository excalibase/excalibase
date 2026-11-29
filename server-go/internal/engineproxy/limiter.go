package engineproxy

import (
	"context"
	"encoding/json"
	"regexp"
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

// limiterCreate is the part of a container create the limiter rules read.
type limiterCreate struct {
	Image, User, WorkingDir string
	Entrypoint, Cmd, Env    any
	Labels                  map[string]string
	HostConfig              map[string]any
}

// limiterGrant decides whether this create is the limiter holding NET_ADMIN.
// The limiter image is held to its one shape whether or not it asks for the
// capability; NET_ADMIN goes to nobody else.
func (p Policy) limiterGrant(create limiterCreate) (bool, error) {
	limiter := p.isLimiter(create.Image)
	if limiter {
		if err := checkLimiterShape(create); err != nil {
			return false, err
		}
	}
	value, asked := create.HostConfig["CapAdd"]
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
	if !limiter {
		return false, refuse("HostConfig.CapAdd %q is not allowed", netAdminCapability)
	}
	if len(capabilities) != 1 || !isNetAdmin(capabilities[0]) {
		return false, refuse("the egress limiter may add NET_ADMIN and nothing else")
	}
	return true, nil
}

// isLimiterContainer is a container made from a limiter image or marked as one:
// nothing runs in it and nothing is written to it, whatever the image holds.
func (p Policy) isLimiterContainer(container managedContainer) bool {
	return p.isLimiter(container.Image) || container.Labels[componentLabel] == limiterComponent
}

func isNetAdmin(capability string) bool {
	return strings.TrimPrefix(strings.ToUpper(capability), "CAP_") == netAdminCapability
}

var (
	limiterRate    = regexp.MustCompile(`^[1-9][0-9]{0,12}bit$`)
	limiterBurst   = regexp.MustCompile(`^[1-9][0-9]{0,9}kbit$`)
	limiterLatency = regexp.MustCompile(`^[1-9][0-9]{0,5}ms$`)
)

// limiterComponent is the label that marks a limiter, so exec and archive can be refused on it.
const limiterComponent = "egress-limiter"

// checkLimiterShape: the helper runs tc, with the one argument list that sets a
// token bucket on eth0, in another container's network namespace, as root with
// every other capability dropped, a read-only root and nothing mounted. NET_ADMIN
// then buys a qdisc and nothing else, whatever the image holds.
func checkLimiterShape(create limiterCreate) error {
	host := create.HostConfig
	if _, joins := netnsJoin(host["NetworkMode"]); !joins {
		return refuse("the egress limiter runs only in another container's network namespace")
	}
	if err := checkLimiterCommand(create); err != nil {
		return err
	}
	if create.Labels[componentLabel] != limiterComponent {
		return refuse("the egress limiter must carry %s=%s", componentLabel, limiterComponent)
	}
	if create.User != "" && create.User != "0" && create.User != "root" {
		return refuse("the egress limiter runs as root")
	}
	if !isZero(create.Env) || create.WorkingDir != "" {
		return refuse("the egress limiter takes no environment or working directory")
	}
	if readonly, _ := host["ReadonlyRootfs"].(bool); !readonly {
		return refuse("the egress limiter runs on a read-only root")
	}
	for _, field := range []string{"Tmpfs", "Mounts", "Binds", "Devices", "VolumesFrom"} {
		if !isZero(host[field]) {
			return refuse("the egress limiter takes no HostConfig.%s", field)
		}
	}
	drop, err := stringList("CapDrop", host["CapDrop"])
	if err != nil || len(drop) != 1 || drop[0] != "ALL" {
		return refuse("the egress limiter must drop ALL capabilities")
	}
	options, err := stringList("SecurityOpt", host["SecurityOpt"])
	if err != nil || !slices.ContainsFunc(options, func(o string) bool { return strings.HasPrefix(o, "no-new-privileges") }) {
		return refuse("the egress limiter must run with no-new-privileges")
	}
	if runtime, _ := host["Runtime"].(string); runtime != "" {
		return refuse("the egress limiter runs under the default runtime")
	}
	return nil
}

// checkLimiterCommand admits exactly: tc qdisc replace dev eth0 root tbf rate <n>bit burst <n>kbit latency <n>ms.
func checkLimiterCommand(create limiterCreate) error {
	entrypoint, err := stringList("Entrypoint", create.Entrypoint)
	if err != nil || len(entrypoint) != 1 || entrypoint[0] != "tc" {
		return refuse("the egress limiter's entrypoint is tc")
	}
	args, err := stringList("Cmd", create.Cmd)
	if err != nil || len(args) != 12 {
		return refuse("the egress limiter's command is the one qdisc it sets")
	}
	fixed := map[int]string{0: "qdisc", 1: "replace", 2: "dev", 3: "eth0", 4: "root", 5: "tbf", 6: "rate", 8: "burst", 10: "latency"}
	for position, want := range fixed {
		if args[position] != want {
			return refuse("the egress limiter's command is the one qdisc it sets")
		}
	}
	if !limiterRate.MatchString(args[7]) || !limiterBurst.MatchString(args[9]) || !limiterLatency.MatchString(args[11]) {
		return refuse("the egress limiter's rate, burst and latency are plain numbers with their units")
	}
	return nil
}

// requireLimiterTarget lets the limiter join an app container on its own project
// network and nothing else: not a project's database, not a platform service, not
// an app that also sits on a shared network, whose NET_ADMIN could rewire it.
func (h *Handler) requireLimiterTarget(ctx context.Context, body []byte) error {
	var create struct{ Image string }
	if json.Unmarshal(body, &create) != nil || !h.policy.isLimiter(create.Image) {
		return nil
	}
	target := NetnsJoinTarget(body)
	if target == "" {
		return nil
	}
	app, err := h.managed(ctx, target)
	if err != nil {
		return err
	}
	if app.Labels[componentLabel] != componentApp {
		return refuse("the egress limiter joins an app's network namespace, not %s's", target)
	}
	if !h.policy.onlyProjectNetworks(app.Networks) {
		return refuse("the egress limiter joins an app only on its own project network, not %s", target)
	}
	return nil
}

// onlyProjectNetworks: at least one network, every one a per-project network,
// none shared (tenants, the CDC network, the builds' proxy network).
func (p Policy) onlyProjectNetworks(networks []string) bool {
	if len(networks) == 0 || p.NetworkPrefix == "" {
		return false
	}
	return !slices.ContainsFunc(networks, func(name string) bool {
		shared := slices.Contains(p.Networks, name) || name == p.CDCNetwork || name == p.NetworkPrefix+BuildEgressNetwork
		return shared || !strings.HasPrefix(name, p.NetworkPrefix) || len(name) == len(p.NetworkPrefix)
	})
}
