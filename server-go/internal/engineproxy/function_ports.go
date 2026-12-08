package engineproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// EXC-965: under gVisor a function's own permissions are the only per-port limit, so the host firewall
// holds each function runtime's network to the TCP ports of its allowlist, as the cluster's NetworkPolicy
// does. The network carries its ports in a label, and the proxy writes them beside the bridges file, one
// line per network, "<bridge> <port,...>"; a function bridge with no line reaches no port off the host.

// FunctionBridgePrefix starts the bridge of every function runtime's network. It is under
// ProjectBridgePrefix, so every project-bridge rule holds for it too, and no project bridge is under it:
// those continue with a hex digit.
const FunctionBridgePrefix = ProjectBridgePrefix + "z"

// FunctionEgressPortsLabel names, on a function runtime's network, the TCP ports its allowlist reaches.
const FunctionEgressPortsLabel = "excalibase.egress-ports"

// maxEgressPorts is the allowlist's own limit on entries, so on distinct ports.
const maxEgressPorts = 64

// FunctionPortsFileName is written in the bridges file's directory, which the firewall mounts.
const FunctionPortsFileName = "functions"

// FunctionBridgeName is the interface of a function runtime's network: 15 characters, the kernel's limit. The
// ports are in it, so a network remade for another allowlist is a new bridge, which the firewall holds closed until
// its line is written, never one that keeps the old ports a moment longer.
func FunctionBridgeName(network, ports string) string {
	sum := sha256.Sum256([]byte(network + "|" + ports))
	return FunctionBridgePrefix + hex.EncodeToString(sum[:])[:9]
}

// bridgeNameFor is the one bridge a network under the prefix, with these labels, may name.
func (p Policy) bridgeNameFor(network string, labels map[string]string) string {
	if p.isFunctionNetwork(network) {
		return FunctionBridgeName(network, labels[FunctionEgressPortsLabel])
	}
	return ProjectBridgeName(network)
}

// ParseEgressPorts reads the label: distinct ports in ascending order, comma-separated, each written plainly.
func ParseEgressPorts(raw string) ([]int, error) {
	fields := strings.Split(raw, ",")
	if len(fields) > maxEgressPorts {
		return nil, fmt.Errorf("egress ports: more than %d", maxEgressPorts)
	}
	ports := make([]int, 0, len(fields))
	for _, field := range fields {
		port, err := strconv.Atoi(field)
		if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != field {
			return nil, fmt.Errorf("egress ports: %q is not a port", field)
		}
		if len(ports) > 0 && port <= ports[len(ports)-1] {
			return nil, fmt.Errorf("egress ports: %q is not ascending and distinct", raw)
		}
		ports = append(ports, port)
	}
	return ports, nil
}

// FormatEgressPorts writes ports as the label and the firewall's file read them.
func FormatEgressPorts(ports []int) string {
	fields := make([]string, len(ports))
	for i, port := range ports {
		fields[i] = strconv.Itoa(port)
	}
	return strings.Join(fields, ",")
}

// checkEgressPortsLabel: only a function network carries ports, and only ports the firewall can read.
func (p Policy) checkEgressPortsLabel(name string, raw any) error {
	labels, _ := raw.(map[string]any)
	value, present := labels[FunctionEgressPortsLabel]
	if !present {
		return nil
	}
	if !p.isFunctionNetwork(name) {
		return refuse("network %q: only a function runtime's network carries %s", name, FunctionEgressPortsLabel)
	}
	text, _ := value.(string)
	if _, err := ParseEgressPorts(text); err != nil {
		return refuse("network %q: %v", name, err)
	}
	return nil
}

type listedNetwork struct {
	Name    string
	Options map[string]string
	Labels  map[string]string
}

// ResolveFunctionPorts answers a line for each function runtime network on its own function bridge that
// has ports. One on any other bridge gets none: the firewall's wildcard does not hold it to ports, and
// beforeStart starts nothing on it. A label that cannot be read is in the error and gets no line.
func (h *Handler) ResolveFunctionPorts(ctx context.Context) ([]string, error) {
	var networks []listedNetwork
	if err := h.inspect(ctx, "/networks", &networks); err != nil {
		return nil, err
	}
	var lines []string
	var problems []error
	for _, network := range networks {
		raw := network.Labels[FunctionEgressPortsLabel]
		if raw == "" || !h.isFunctionRuntimeNetwork(network) {
			continue
		}
		bridge := network.Options[bridgeNameOption]
		if bridge != FunctionBridgeName(network.Name, raw) {
			continue
		}
		ports, err := ParseEgressPorts(raw)
		if err != nil {
			problems = append(problems, fmt.Errorf("function network %s: %w", network.Name, err))
			continue
		}
		lines = append(lines, bridge+" "+FormatEgressPorts(ports))
	}
	sort.Strings(lines)
	return lines, errors.Join(problems...)
}

func (h *Handler) isFunctionRuntimeNetwork(network listedNetwork) bool {
	return h.policy.isFunctionNetwork(network.Name) && network.Labels[h.policy.ManagedLabel] == "true" &&
		network.Labels[componentLabel] == ComponentFunctionRuntime
}

// stringLabels reads a create body's labels; one that is not a string is none.
func stringLabels(raw any) map[string]string {
	labels, _ := raw.(map[string]any)
	read := make(map[string]string, len(labels))
	for key, value := range labels {
		if text, ok := value.(string); ok {
			read[key] = text
		}
	}
	return read
}
