package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The images an app build (EXC-547) runs, pinned by digest so a moved tag never
// changes what builds a user's code. Chosen and measured in the gVisor
// app-build spike (excalibase-knowledge docs/spikes/2026-10-29-gvisor-app-builds.md);
// bump them deliberately.
const (
	// DefaultAppBuildKitImage builds Dockerfiles: rootless BuildKit, run daemonless inside the build pod.
	DefaultAppBuildKitImage = "moby/buildkit:v0.34.0-rootless@sha256:65eca3c01cd1180c8f64565c4e3c5983af5145818b0e6fa863385d099eb73855"
	// DefaultAppBuilderImage is the Paketo builder whose lifecycle runs each Buildpacks phase.
	DefaultAppBuilderImage = "paketobuildpacks/ubuntu-noble-builder:0.0.203@sha256:ba79c24b55830210fc5ee06768237ab989dbaeec36adb60a986bcb8e70e4d7cd"
	// DefaultAppRunImage is the image Buildpacks builds onto, the builder's own stack.
	DefaultAppRunImage = "docker.io/paketobuildpacks/ubuntu-noble-run:0.0.138@sha256:3af16be0ed95c43c46a92e81b95ab68544ef8169c6be6026169889ad5c6d6ef0"
	// DefaultAppCraneImage fetches the run image into the build's OCI layout.
	DefaultAppCraneImage = "gcr.io/go-containerregistry/crane:v0.22.1@sha256:1f968817b95790bed063f71175aa6b8ff879fa17064020415f3e18bb6e6a36e1"
)

// AppBuildConfig is where git builds of apps (EXC-547) run and the images they run.
type AppBuildConfig struct {
	// Namespace holds every app build Job, apart from site builds; the chart creates it with features.appGitBuilds.
	Namespace     string
	BuildKitImage string
	BuilderImage  string
	RunImage      string
	CraneImage    string
	// SpoolPath is a volume of its own where a publish takes in an image, never STORAGE_PATH; required once app builds are wired.
	SpoolPath string
	// MaxPreviews is how many live pull request previews the whole install holds (EXC-660), each a running container.
	MaxPreviews int
	// PreviewTTLDays is how many days a preview may go without a push before the sweep removes it.
	PreviewTTLDays int
}

// DefaultMaxAppPreviews is the install-wide cap on previews of apps when APP_PREVIEWS_MAX is not set.
const DefaultMaxAppPreviews = 50

// DefaultAppPreviewTTLDays is how long a preview lives without a push when APP_PREVIEW_TTL_DAYS is not set.
const DefaultAppPreviewTTLDays = 14

// MaxAppPreviewTTLDays keeps the lifetime far inside what a duration holds.
const MaxAppPreviewTTLDays = 365

func loadAppBuilds() AppBuildConfig {
	return AppBuildConfig{
		Namespace:      strings.TrimSpace(envOr("APP_BUILD_NAMESPACE", "excalibase-app-builds")),
		BuildKitImage:  strings.TrimSpace(envOr("APP_BUILD_BUILDKIT_IMAGE", DefaultAppBuildKitImage)),
		BuilderImage:   strings.TrimSpace(envOr("APP_BUILD_BUILDER_IMAGE", DefaultAppBuilderImage)),
		RunImage:       strings.TrimSpace(envOr("APP_BUILD_RUN_IMAGE", DefaultAppRunImage)),
		CraneImage:     strings.TrimSpace(envOr("APP_BUILD_CRANE_IMAGE", DefaultAppCraneImage)),
		SpoolPath:      strings.TrimSpace(os.Getenv("APP_BUILD_SPOOL_PATH")),
		MaxPreviews:    positiveCap(os.Getenv("APP_PREVIEWS_MAX"), DefaultMaxAppPreviews),
		PreviewTTLDays: positiveCap(os.Getenv("APP_PREVIEW_TTL_DAYS"), DefaultAppPreviewTTLDays),
	}
}

// AppGitBuildsMissing names the settings app git builds still need; empty when they are all given. A
// single host needs no registry URL: its registry sits on its own network.
func (c AppConfig) AppGitBuildsMissing() []string {
	var missing []string
	if !c.SiteGitBuildsOn() && !c.SingleHostSiteBuilds() {
		missing = append(missing, "SITES_GIT_BUILDS_ENABLED=true (app builds run beside the site git builds)")
	}
	if c.AppRegistry.Host == "" {
		missing = append(missing, "APP_REGISTRY_HOST")
	}
	if len(c.AppRegistry.TokenKeyPEM) == 0 {
		missing = append(missing, "APP_REGISTRY_TOKEN_KEY_FILE")
	}
	if c.ProvisionerMode != provisionerModeDocker && c.AppRegistry.URL == "" {
		missing = append(missing, "APP_REGISTRY_URL")
	}
	return missing
}

// AppGitBuildsConfigured is whether every setting app git builds need is given: configured is on.
func (c AppConfig) AppGitBuildsConfigured() bool { return len(c.AppGitBuildsMissing()) == 0 }

// validateAppBuilds refuses a namespace no build could run in, once app git builds are on.
func (c AppConfig) validateAppBuilds() error {
	if !c.AppGitBuildsConfigured() {
		return nil
	}
	if !namespacePattern.MatchString(c.AppBuild.Namespace) {
		return fmt.Errorf("APP_BUILD_NAMESPACE %q is not a namespace name", c.AppBuild.Namespace)
	}
	if c.AppBuild.SpoolPath != "" && !filepath.IsAbs(c.AppBuild.SpoolPath) {
		return fmt.Errorf("APP_BUILD_SPOOL_PATH %q must be an absolute path", c.AppBuild.SpoolPath)
	}
	if c.AppBuild.MaxPreviews < 1 {
		return fmt.Errorf("APP_PREVIEWS_MAX must be a whole number above 0 (default %d)", DefaultMaxAppPreviews)
	}
	if c.AppBuild.PreviewTTLDays < 1 || c.AppBuild.PreviewTTLDays > MaxAppPreviewTTLDays {
		return fmt.Errorf("APP_PREVIEW_TTL_DAYS must be a whole number from 1 to %d (default %d)", MaxAppPreviewTTLDays, DefaultAppPreviewTTLDays)
	}
	return nil
}
