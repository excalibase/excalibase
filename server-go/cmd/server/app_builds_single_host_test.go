package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/client"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerbuilds"
	"github.com/excalibase/provisioning-poc/internal/testutil/appregistrytest"
)

// singleHostGitBuildConfig is a single host that builds sites itself, with appgitbuilds on.
func singleHostGitBuildConfig(t *testing.T) config.AppConfig {
	t.Helper()
	cfg := withSingleHostBuilds(withMode(gitBuildConfig(t), "docker"))
	cfg.SiteGit.EgressImage, cfg.SiteGit.PrepareImage = "docker.io/excalibase/provisioning:ci", config.DefaultSiteBuildPrepareImage
	cfg.SingleHostApps.NetworkPrefix, cfg.SingleHostApps.VolumePrefix, cfg.SingleHostApps.SandboxRuntime = "excalibase-net-", "excalibase-vol-", "runsc"
	cfg.AppBuild.BuildKitImage, cfg.AppBuild.BuilderImage = "buildkit@sha256:1", "builder@sha256:2"
	cfg.AppBuild.RunImage, cfg.AppBuild.CraneImage = "run@sha256:3", "crane@sha256:4"
	return cfg
}

// unreachableBuildRunner is a single host's build runner over an engine that does not answer.
func unreachableBuildRunner(t *testing.T, cfg config.AppConfig) *dockerbuilds.Runner {
	t.Helper()
	sdk, err := client.NewClientWithOpts(client.WithHost("tcp://127.0.0.1:1"), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	runner, err := dockerbuilds.NewRunner(sdk, singleHostBuildOptions(cfg, false))
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

// EXC-677: app builds run where the site builds do: a single host's own runner, or the cluster's.
func TestAppBuildHostOf_FollowsWhereSiteBuildsRun(t *testing.T) {
	singleHost := singleHostGitBuildConfig(t)
	single := unreachableBuildRunner(t, singleHost)
	cluster := buildCluster(testSiteBuildNamespace, testAppBuildNamespace)
	if host, ok := appBuildHostOf(siteBuildArgs{cfg: singleHost}, single).(singleHostBuildHost); !ok || host.runner != single {
		t.Errorf("a single host with its build runner: %T", appBuildHostOf(siteBuildArgs{cfg: singleHost}, single))
	}
	if host := appBuildHostOf(siteBuildArgs{cfg: singleHost, kube: cluster}, nil); host != nil {
		t.Errorf("a single host without its build runner got %T", host)
	}
	inCluster := gitBuildConfig(t)
	if host, ok := appBuildHostOf(siteBuildArgs{cfg: inCluster, kube: cluster}, nil).(clusterBuildHost); !ok || host.client != cluster {
		t.Errorf("a cluster: %T", appBuildHostOf(siteBuildArgs{cfg: inCluster, kube: cluster}, nil))
	}
	if host := appBuildHostOf(siteBuildArgs{cfg: inCluster}, nil); host != nil {
		t.Errorf("no cluster client got %T", host)
	}
}

// The single host's app builds run the install's pinned images, and clone only over what its git host speaks.
func TestSingleHostAppBuildOptions(t *testing.T) {
	cfg := singleHostGitBuildConfig(t)
	options := singleHostAppBuildOptions(cfg)
	if options.BuildKitImage != "buildkit@sha256:1" || options.BuilderImage != "builder@sha256:2" || options.RunImage != "run@sha256:3" ||
		options.CraneImage != "crane@sha256:4" || !strings.Contains(options.ToolImage, "node") {
		t.Fatalf("%+v", options)
	}
	if !slices.Equal(options.CloneSchemes, []string{"https"}) {
		t.Errorf("GitHub over https clones over %v", options.CloneSchemes)
	}
	cfg.SiteGit.WebURL = "http://git.lan:3000"
	if got := singleHostAppBuildOptions(cfg).CloneSchemes; !slices.Equal(got, []string{"https", "http"}) {
		t.Errorf("a git host on http clones over %v", got)
	}
}

// An engine that cannot run the builds stops the wiring, as a cluster without its namespace does.
func TestEnableAppBuilds_RefusesASingleHostWhoseEngineDoesNotAnswer(t *testing.T) {
	cfg := singleHostGitBuildConfig(t)
	args := appBuildTestArgs(t, cfg, appregistrytest.New(t), nil)
	err := enableAppBuilds(cfg, singleHostBuildHost{runner: unreachableBuildRunner(t, cfg)}, nil, nil, nil, args.apps)
	if err == nil || !strings.Contains(err.Error(), "engine") {
		t.Fatalf("an engine that does not answer: %v", err)
	}
	noImage := cfg
	noImage.AppBuild.BuilderImage = ""
	err = enableAppBuilds(noImage, singleHostBuildHost{runner: unreachableBuildRunner(t, cfg)}, nil, nil, nil, args.apps)
	if err == nil || !strings.Contains(err.Error(), "builder image") {
		t.Fatalf("no builder image: %v", err)
	}
}
