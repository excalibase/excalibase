package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/config"
)

const (
	appRegistryPrefix = "app-registry:"
	appRegistryUsage  = "usage: excalibase-provisioning app-registry keys <key file> <public file> | check"
	// appRegistryCheckTimeout bounds the whole check; a registry that does not answer fails it at once.
	appRegistryCheckTimeout = time.Minute
)

// appRegistryCLI is `excalibase-provisioning app-registry keys|check` on a single host (EXC-677): keys is the
// one-shot that makes the registry's signing key before zot and provisioning start; check is run by an
// operator inside the provisioning container (docker exec), with the settings and key the server runs on.
func appRegistryCLI(args []string) int {
	var registry config.AppRegistryConfig
	if len(args) > 0 && args[0] == "check" {
		registry = config.Load().AppRegistry
	}
	return runAppRegistryCLI(context.Background(), registry, args, os.Stdout, os.Stderr)
}

func runAppRegistryCLI(ctx context.Context, registry config.AppRegistryConfig, args []string, out, errOut io.Writer) int {
	var err error
	switch {
	case len(args) == 3 && args[0] == "keys":
		err = makeAppRegistryKey(args[1], args[2], out)
	case len(args) == 1 && args[0] == "check":
		err = checkAppRegistry(ctx, registry, out)
	default:
		fmt.Fprintln(errOut, appRegistryUsage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(errOut, appRegistryPrefix, err)
		return 1
	}
	return 0
}

// makeAppRegistryKey makes the signing key once and writes its public half; neither is printed.
func makeAppRegistryKey(keyPath, publicPath string, out io.Writer) error {
	if err := appregistry.EnsureTokenKey(keyPath, publicPath); err != nil {
		return err
	}
	fmt.Fprintln(out, appRegistryPrefix, "the token key is at", keyPath, "and its public half at", publicPath)
	return nil
}

// checkAppRegistry pushes a probe image to the install's registry, reads it back and removes it.
func checkAppRegistry(ctx context.Context, registry config.AppRegistryConfig, out io.Writer) error {
	switch {
	case registry.Host == "":
		return errors.New("APP_REGISTRY_HOST is not set: this install has no registry (init.sh --app-registry)")
	case len(registry.TokenKeyPEM) == 0:
		return errors.New("APP_REGISTRY_TOKEN_KEY_FILE names no readable key: the registry trusts only tokens signed with it")
	}
	issuer, err := appregistry.NewIssuer(registry.TokenKeyPEM, registry.Host)
	if err != nil {
		return err
	}
	client, err := appregistry.NewClient(registry.URL, issuer)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "app-registry-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, appRegistryCheckTimeout)
	defer cancel()
	digest, err := client.SelfCheck(ctx, dir, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintln(out, appRegistryPrefix, "ok:", registry.URL, "took a push, gave it back and removed it:", digest)
	return nil
}
