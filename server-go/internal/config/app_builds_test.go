package config

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestLoadAppBuilds_DefaultsToThePinnedImagesAndItsOwnNamespace(t *testing.T) {
	builds := loadAppBuilds()
	if builds.Namespace != "excalibase-app-builds" || builds.BuildKitImage != DefaultAppBuildKitImage || builds.BuilderImage != DefaultAppBuilderImage ||
		builds.RunImage != DefaultAppRunImage || builds.CraneImage != DefaultAppCraneImage {
		t.Fatalf("%+v", builds)
	}
	t.Setenv("APP_BUILD_NAMESPACE", " app-builds ")
	t.Setenv("APP_BUILD_BUILDKIT_IMAGE", "mirror/buildkit@sha256:1")
	t.Setenv("APP_BUILD_BUILDER_IMAGE", "mirror/builder@sha256:2")
	t.Setenv("APP_BUILD_RUN_IMAGE", "mirror/run@sha256:3")
	t.Setenv("APP_BUILD_CRANE_IMAGE", "mirror/crane@sha256:4")
	t.Setenv("APP_BUILD_SPOOL_PATH", " /var/spool/app-builds ")
	builds = loadAppBuilds()
	if builds.SpoolPath != "/var/spool/app-builds" {
		t.Errorf("spool %q", builds.SpoolPath)
	}
	if builds.Namespace != "app-builds" || builds.BuildKitImage != "mirror/buildkit@sha256:1" || builds.BuilderImage != "mirror/builder@sha256:2" ||
		builds.RunImage != "mirror/run@sha256:3" || builds.CraneImage != "mirror/crane@sha256:4" {
		t.Fatalf("%+v", builds)
	}
}

// A namespace that cannot exist stops the boot, but only where app git builds are on.
func TestValidateAppBuilds(t *testing.T) {
	bad := AppConfig{AppTmpPercent: 25, AppBuild: AppBuildConfig{Namespace: "Not_A_Namespace"}}
	if err := bad.validateAppBuilds(); err != nil {
		t.Errorf("flag off: %v", err)
	}
	bad.DarkFeatures = []features.Feature{features.AppGitBuilds}
	if err := bad.validateAppBuilds(); err == nil {
		t.Error("flag on with a bad namespace")
	}
	relative := AppConfig{AppTmpPercent: 25, DarkFeatures: bad.DarkFeatures, AppBuild: AppBuildConfig{Namespace: "app-builds", SpoolPath: "spool"}}
	if err := relative.validateAppBuilds(); err == nil {
		t.Error("a relative spool path")
	}
	good := AppConfig{AppTmpPercent: 25, DarkFeatures: bad.DarkFeatures, AppBuild: loadAppBuilds()}
	if err := good.validateAppBuilds(); err != nil {
		t.Errorf("defaults: %v", err)
	}
}

// EXC-660: how many pull request previews the whole install holds is its own setting, 50 by default.
func TestLoadAppBuilds_PreviewsOfAppsHaveAnInstallCap(t *testing.T) {
	if got := loadAppBuilds().MaxPreviews; got != DefaultMaxAppPreviews {
		t.Fatalf("default = %d, want %d", got, DefaultMaxAppPreviews)
	}
	t.Setenv("APP_PREVIEWS_MAX", " 12 ")
	if got := loadAppBuilds().MaxPreviews; got != 12 {
		t.Errorf("set = %d, want 12", got)
	}
	for _, bad := range []string{"0", "-3", "many"} {
		t.Setenv("APP_PREVIEWS_MAX", bad)
		config := AppConfig{AppTmpPercent: 25, DarkFeatures: []features.Feature{features.AppGitBuilds}, AppBuild: loadAppBuilds()}
		if err := config.validateAppBuilds(); err == nil {
			t.Errorf("APP_PREVIEWS_MAX=%q was accepted", bad)
		}
	}
}

// EXC-660: how long a preview may sit without a push is its own setting, 14 days by default.
func TestLoadAppBuilds_PreviewsOfAppsHaveALifetime(t *testing.T) {
	if got := loadAppBuilds().PreviewTTLDays; got != DefaultAppPreviewTTLDays {
		t.Fatalf("default = %d, want %d", got, DefaultAppPreviewTTLDays)
	}
	t.Setenv("APP_PREVIEW_TTL_DAYS", " 3 ")
	if got := loadAppBuilds().PreviewTTLDays; got != 3 {
		t.Errorf("set = %d, want 3", got)
	}
	for _, bad := range []string{"0", "-3", "soon", "366", "999999999"} {
		t.Setenv("APP_PREVIEW_TTL_DAYS", bad)
		config := AppConfig{AppTmpPercent: 25, DarkFeatures: []features.Feature{features.AppGitBuilds}, AppBuild: loadAppBuilds()}
		if err := config.validateAppBuilds(); err == nil {
			t.Errorf("APP_PREVIEW_TTL_DAYS=%q was accepted", bad)
		}
	}
}
