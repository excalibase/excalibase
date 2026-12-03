package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// Tenant containers made before NET_RAW was dropped (EXC-683) keep it until recreated, and a customer's database is
// never restarted unasked: the platform says which ones, loudly, at every start and in the admin console, and an
// admin's request or `excalibase-provisioning tenants recreate` recreates one.

// netRawListed bounds the boot-time look at the engine.
const netRawListed = 2 * time.Minute

// tenantCapsOf is the engine client as the thing that lists and recreates tenant containers; nil where it cannot.
func tenantCapsOf(docker provisioner.DockerClient) handler.TenantCapabilities {
	caps, ok := docker.(handler.TenantCapabilities)
	if !ok {
		return nil
	}
	return caps
}

func newTenantContainersHandler(docker provisioner.DockerClient) *handler.AdminTenantContainersHandler {
	caps := tenantCapsOf(docker)
	if caps == nil {
		return nil
	}
	return handler.NewAdminTenantContainersHandler(caps)
}

// netRawWarning is the boot log's line naming the databases, or "" when none holds NET_RAW.
func netRawWarning(held []provisioner.NetRawContainer) string {
	if len(held) == 0 {
		return ""
	}
	names := make([]string, 0, len(held))
	for _, one := range held {
		names = append(names, one.Name)
	}
	return "WARNING: " + strconv.Itoa(len(held)) + " tenant container(s) still hold NET_RAW, which lets a compromised one forge another's address on the tenants network: " +
		strings.Join(names, ", ") + ". Recreate each when it suits you (admin console, or `docker exec excalibase-provisioning /bin/excalibase-provisioning tenants recreate <name>`); a database restarts only when you ask."
}

// warnTenantsHoldingNetRaw logs the databases that still hold NET_RAW; it never changes one.
func warnTenantsHoldingNetRaw(docker provisioner.DockerClient) {
	caps := tenantCapsOf(docker)
	if caps == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), netRawListed)
		defer cancel()
		held, err := caps.ContainersWithNetRaw(ctx)
		if err != nil {
			log.Printf("WARNING: could not check which tenant containers hold NET_RAW: %v", err)
			return
		}
		if line := netRawWarning(held); line != "" {
			log.Print(line)
		}
	}()
}

// tenantsPrefix starts each line the tenants command writes to stderr; tenantsStatus is its listing command.
const (
	tenantsPrefix = "tenants:"
	tenantsStatus = "status"
)

// tenantsCLI is `excalibase-provisioning tenants status|recreate <name>|recreate --all`, run inside the provisioning
// container by an operator (docker exec), through the same engine proxy the server uses.
func tenantsCLI(args []string) int {
	caps, err := tenantsCLICaps()
	if err != nil {
		fmt.Fprintln(os.Stderr, tenantsPrefix, err)
		return 1
	}
	return runTenantsCLI(context.Background(), caps, args, os.Stdout, os.Stderr)
}

func tenantsCLICaps() (handler.TenantCapabilities, error) {
	cfg := config.Load()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{
		Host:              cfg.DockerHost,
		CertPath:          cfg.DockerCertPath,
		TLSVerify:         cfg.DockerTLSVerify,
		Network:           cfg.DockerNetwork,
		FirewallContainer: cfg.HostFirewallContainer,
	})
	if err != nil {
		return nil, fmt.Errorf("no engine: %w", err)
	}
	return docker, nil
}

const tenantsUsage = "usage: excalibase-provisioning tenants status | recreate <container> | recreate --all"

func runTenantsCLI(ctx context.Context, caps handler.TenantCapabilities, args []string, out, errOut interface{ Write([]byte) (int, error) }) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, tenantsUsage)
		return 2
	}
	held, err := caps.ContainersWithNetRaw(ctx)
	if err != nil {
		fmt.Fprintln(errOut, tenantsPrefix, err)
		return 1
	}
	switch {
	case args[0] == tenantsStatus && len(args) == 1:
		if len(held) == 0 {
			fmt.Fprintln(out, "no tenant container holds NET_RAW")
			return 0
		}
		for _, one := range held {
			state := "stopped"
			if one.Running {
				state = "running"
			}
			fmt.Fprintf(out, "%s\t%s\tholds NET_RAW\n", one.Name, state)
		}
		return 3
	case args[0] == "recreate" && len(args) == 2:
		return recreateNamed(ctx, caps, held, namesToRecreate(held, args[1]), out, errOut)
	}
	fmt.Fprintln(errOut, tenantsUsage)
	return 2
}

// namesToRecreate is every listed container for --all, else the one named.
func namesToRecreate(held []provisioner.NetRawContainer, arg string) []string {
	if arg != "--all" {
		return []string{arg}
	}
	names := make([]string, 0, len(held))
	for _, one := range held {
		names = append(names, one.Name)
	}
	return names
}

// recreateNamed recreates each in turn and stops at the first failure: the platform is as it was for that one.
func recreateNamed(ctx context.Context, caps handler.TenantCapabilities, held []provisioner.NetRawContainer, names []string, out, errOut interface{ Write([]byte) (int, error) }) int {
	for _, name := range names {
		listed := false
		for _, one := range held {
			listed = listed || one.Name == name
		}
		if !listed {
			fmt.Fprintf(errOut, "%s does not hold NET_RAW, or is not a tenant container\n", name)
			return 1
		}
		fmt.Fprintf(out, "recreating %s ...\n", name)
		if err := caps.RecreateWithoutNetRaw(ctx, name); err != nil {
			fmt.Fprintln(errOut, tenantsPrefix, err)
			return 1
		}
		fmt.Fprintf(out, "%s recreated without NET_RAW\n", name)
	}
	return 0
}
