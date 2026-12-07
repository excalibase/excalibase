package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// builtImageSource is the registry of built images as a single host loads from it (EXC-677): only the
// project's own image, by digest, read and checked by provisioning, never pulled by the engine.
type builtImageSource struct {
	internal *appregistry.Internal
	client   *appregistry.Client
	platform string
}

func (b builtImageSource) Names(image string) bool { return b.internal.Names(image) }

func (b builtImageSource) Open(ctx context.Context, projectID, image string) (dockerapps.BuiltImage, error) {
	repository, digest, err := b.internal.ParseBuilt(image, projectID)
	if err != nil {
		return dockerapps.BuiltImage{}, err
	}
	built, err := b.client.ResolveBuilt(ctx, repository, digest, b.platform)
	if err != nil {
		return dockerapps.BuiltImage{}, err
	}
	return dockerapps.BuiltImage{Manifest: string(built.Manifest.Digest), Config: string(built.Config.Digest), Write: built.WriteArchive}, nil
}

// wireBuiltImages lets the single host run what its app git builds pushed; nothing where builds or the host's apps are off.
func wireBuiltImages(runtime *dockerapps.Runtime, internal *appregistry.Internal, registry appRegistryParts) bool {
	if runtime == nil || registry.client == nil || !internal.CanIssue() {
		return false
	}
	runtime.UseBuiltImages(builtImageSource{internal: internal, client: registry.client, platform: k8s.AppBuildDefaultPlatform})
	return true
}

// appRegistryPartsAt is the issuing registry's client and sweeper, with the single host's runtime set to load
// what the registry holds.
func appRegistryPartsAt(cfg config.AppConfig, sqlStore storage.PlatformStore, instances storage.InstanceStore,
	internal *appregistry.Internal, runtime *dockerapps.Runtime) appRegistryParts {
	parts, err := newAppRegistryParts(cfg, sqlStore, instances, internal)
	if err != nil {
		log.Fatalf("internal registry (APP_REGISTRY_URL): %v", err)
	}
	wireBuiltImages(runtime, internal, parts)
	return parts
}
