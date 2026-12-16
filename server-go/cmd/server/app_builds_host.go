package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"

	"github.com/excalibase/provisioning-poc/internal/appbuilds"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerbuilds"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

// appBuildCluster runs app builds and hands a finished one's image to the publish.
type appBuildCluster interface {
	appbuilds.Cluster
	service.AppImageCollector
}

// appBuildHost is where this install runs app builds: a cluster's Jobs or a single host's containers (EXC-677).
type appBuildHost interface {
	// appRunner checks that builds can run here and answers what runs them.
	appRunner(cfg config.AppConfig) (appBuildCluster, error)
	// place names where they run, for the boot log.
	place(cfg config.AppConfig) string
}

// appBuildHostOf follows the site builds: their single-host runner, or the cluster; nil where there is neither.
func appBuildHostOf(args siteBuildArgs, siteRunner sitebuilds.Runner) appBuildHost {
	if args.cfg.ProvisionerMode == singleHostMode {
		if single, ok := siteRunner.(*dockerbuilds.Runner); ok && single != nil {
			return singleHostBuildHost{runner: single}
		}
		return nil
	}
	if kube, ok := args.kube.(*k8s.Client); ok && kube != nil {
		return clusterBuildHost{client: kube}
	}
	return nil
}

type clusterBuildHost struct{ client *k8s.Client }

func (h clusterBuildHost) appRunner(cfg config.AppConfig) (appBuildCluster, error) {
	options := appBuildOptions(cfg)
	if err := options.Validate(); err != nil {
		return nil, err
	}
	if err := verifyAppBuildCluster(cfg, h.client); err != nil {
		return nil, err
	}
	return k8s.NewAppBuildRunner(h.client, options), nil
}

func (clusterBuildHost) place(cfg config.AppConfig) string {
	return "namespace " + cfg.AppBuild.Namespace
}

// singleHostBuildHost runs app builds in the site builds' own sandbox on this host.
type singleHostBuildHost struct{ runner *dockerbuilds.Runner }

func (h singleHostBuildHost) appRunner(cfg config.AppConfig) (appBuildCluster, error) {
	if h.runner == nil {
		return nil, errors.New("app builds on a single host run beside its site builds, which are not wired")
	}
	apps, err := dockerbuilds.NewAppRunner(h.runner, singleHostAppBuildOptions(cfg))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), siteBuildCheckTimeout)
	defer cancel()
	if err := apps.Verify(ctx); err != nil {
		return nil, fmt.Errorf("check the engine for app builds: %w", err)
	}
	if err := apps.Supports(appbuilds.BuilderDockerfile); err != nil {
		log.Printf("INFO: app git builds on this single host run Buildpacks only: %v", err)
	}
	return apps, nil
}

func (singleHostBuildHost) place(config.AppConfig) string { return "this single host's build sandbox" }

func singleHostAppBuildOptions(cfg config.AppConfig) dockerbuilds.AppOptions {
	build := cfg.AppBuild
	return dockerbuilds.AppOptions{
		ToolImage:     sitebuilds.NodeImage(cfg.SiteGit.NodeImage, sitebuilds.DefaultNodeVersion),
		BuildKitImage: build.BuildKitImage, BuilderImage: build.BuilderImage, RunImage: build.RunImage, CraneImage: build.CraneImage,
		CloneSchemes: cloneSchemes(cfg.SiteGit.WebURL),
	}
}

// cloneSchemes: https, and http only where the operator's own git host speaks it (SITES_GITHUB_WEB_URL).
func cloneSchemes(gitWebURL string) []string {
	schemes := []string{"https"}
	if parsed, err := url.Parse(gitWebURL); err == nil && parsed.Scheme == "http" {
		schemes = append(schemes, "http")
	}
	return schemes
}
