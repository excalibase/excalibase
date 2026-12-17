package config

import (
	"errors"
	"fmt"
	"net/url"

	"github.com/excalibase/provisioning-poc/internal/imageref"
)

// The Deno runtime checks, kept out of config.go so it stays under its size limit.

// CheckDenoRuntimeImage refuses a k8s install whose per-project function
// runtime image is missing or floating (EXC-447): customer code runs in it, so
// a push to a moving tag must not change what runs. A value set on any mode is
// checked too; there is no default.
//
// A runtime image from EXC-965 on ignores RUNTIME_SECRET unless it is told to read it: k8s pods get
// RUNTIME_SECRET_FROM_ENV=1 from this server (runtimeSecretFromEnvName), single-host containers get
// RUNTIME_SECRET_FILE and a read-only secret volume. An older server that does not send either breaks
// every runtime on the new image, so the image and the server that makes the pods move together.
func (c AppConfig) CheckDenoRuntimeImage() error {
	runsPods := c.ProvisionerMode != provisionerModeDocker && c.DenoRuntimeSecret != ""
	if c.DenoRuntimeImage == "" && !runsPods {
		return nil
	}
	if c.DenoRuntimeImage == "" {
		return errors.New("DENO_RUNTIME_IMAGE must be set to a release version or a digest: project function runtimes have no default image")
	}
	if err := imageref.RequirePinned(c.DenoRuntimeImage); err != nil {
		return fmt.Errorf("DENO_RUNTIME_IMAGE: %w", err)
	}
	return nil
}

// CheckDenoProvisioningURL refuses a k8s install that runs functions without
// naming where its per-project runtimes reach provisioning: ctx.storage would
// fail in every project, and no address is guessed in its place.
func (c AppConfig) CheckDenoProvisioningURL() error {
	if c.ProvisionerMode == provisionerModeDocker || c.DenoRuntimeSecret == "" {
		return nil
	}
	if c.DenoProvisioningURL == "" {
		return errors.New("DENO_PROVISIONING_URL must be set: project function runtimes call provisioning at this address")
	}
	parsed, err := url.Parse(c.DenoProvisioningURL)
	if err != nil || (parsed.Scheme != schemeHTTPS && parsed.Scheme != "http") || parsed.Host == "" {
		return fmt.Errorf("DENO_PROVISIONING_URL %q is not an http(s) address", c.DenoProvisioningURL)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return fmt.Errorf("DENO_PROVISIONING_URL %q must be an address without a path or query", c.DenoProvisioningURL)
	}
	return nil
}

const schemeHTTPS = "https"
