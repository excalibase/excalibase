package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
)

// ImageResolver answers the digest an image reference names right now,
// asking with the credential when one is given.
type ImageResolver interface {
	Resolve(ctx context.Context, image string, cred *apphost.RegistryCredential) (string, error)
}

// ImageVolumeReader answers the VOLUME paths and ports an image declares, asking with the credential when one is given.
type ImageVolumeReader interface {
	Volumes(ctx context.Context, image string, cred *apphost.RegistryCredential) (declared imagedigest.Declared, digest string, err error)
}

func (s *AppDeployService) SetImageVolumes(volumes ImageVolumeReader) {
	s.volumes = volumes
}

// imageVolumes reads what the image declares before it runs: a Kubernetes pod mounts each VOLUME
// as a directory on the node's disk, so each is capped by the render (EXC-732). An image whose
// volumes cannot be read is not run. It also answers the digest it read, which a tag deploy then
// runs, so the tag cannot move between this check and the node's pull.
func (s *AppDeployService) imageVolumes(ctx context.Context, projectID, image string) (imagedigest.Declared, string, error) {
	if s.volumes == nil {
		return imagedigest.Declared{}, "", nil
	}
	cred, err := s.registryCredential(projectID, image)
	if err != nil {
		return imagedigest.Declared{}, "", err
	}
	declared, digest, err := s.volumes.Volumes(ctx, image, cred)
	if err != nil {
		return imagedigest.Declared{}, "", &imageUnreadError{err: fmt.Errorf("read the volumes %s declares: %w", image, err), own: s.internal.Names(image)}
	}
	return declared, digest, nil
}

var errNoImageResolver = errors.New("deploying a named image needs a registry resolver, and none is configured")

func (s *AppDeployService) SetImageResolver(images ImageResolver) {
	s.images = images
}

// DeployImage deploys the app at the digest image names right now (EXC-543):
// the registry is asked once, with the project's saved credential for it, and
// the deploy runs that digest however the tag moves afterwards. The app keeps
// the reference as named, so the next plain deploy and the image watcher
// follow it.
func (s *AppDeployService) DeployImage(ctx context.Context, projectID, appID, image string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	if err := s.checkStart(ctx, projectID); err != nil {
		return nil, err
	}
	if err := apphost.ValidateImageReference(image); err != nil {
		return nil, err
	}
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	// Before the registry is asked about an image that would be refused anyway.
	if err := s.proxyGuard.Check(ctx, appSubject(app, image, app.Env, origin.Actor, "deploy")); err != nil {
		return nil, err
	}
	if s.internal.Names(image) {
		normalized, digest, err := s.internalDigest(app, image, origin)
		if err != nil {
			return nil, err
		}
		return s.deployDigest(ctx, projectID, appID, normalized, digest, origin, nil)
	}
	if digest, local, err := s.localRegistryDigest(image); local {
		if err != nil {
			return nil, err
		}
		return s.deployDigest(ctx, projectID, appID, image, digest, origin, nil)
	}
	digest, err := s.resolveImage(ctx, projectID, image)
	if err != nil {
		return nil, err
	}
	return s.deployDigest(ctx, projectID, appID, image, digest, origin, nil)
}

// DeployCurrent deploys the app's own image, pinned like DeployImage: a
// digest reference runs that digest, and a tag runs the digest it names now.
// A registry on a private address may not be dialled by the platform, so a
// tag there runs as the node pulls it, unpinned.
func (s *AppDeployService) DeployCurrent(ctx context.Context, projectID, appID string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	// The image is read before the registry is asked; an edit in between
	// must not be undone by deploying, and recording, the old one.
	stillNames := func(current *apphost.App) error {
		if current.Image != app.Image {
			return domain.Refuse(apphost.ErrAppVersionConflict, "its image changed while the deploy was being prepared")
		}
		return nil
	}
	if _, digest, pinned := strings.Cut(app.Image, "@"); pinned {
		return s.deployDigest(ctx, projectID, appID, app.Image, digest, origin, stillNames)
	}
	if s.internal.Names(app.Image) {
		return nil, appregistry.ErrInternalImage
	}
	if s.images == nil {
		return s.DeployAppAs(ctx, projectID, appID, origin)
	}
	digest, err := s.resolveImage(ctx, projectID, app.Image)
	if errors.Is(err, imagedigest.ErrNotPublic) {
		return s.DeployAppAs(ctx, projectID, appID, origin)
	}
	if err != nil {
		return nil, err
	}
	return s.deployDigest(ctx, projectID, appID, app.Image, digest, origin, stillNames)
}

// resolveImage asks the image's registry with the project's saved credential
// for it; a credential that cannot be read is never an anonymous request.
func (s *AppDeployService) resolveImage(ctx context.Context, projectID, image string) (string, error) {
	if s.images == nil {
		return "", errNoImageResolver
	}
	cred, err := s.registryCredential(projectID, image)
	if err != nil {
		return "", err
	}
	return s.images.Resolve(ctx, image, cred)
}

// deployDigest records image and the digest it resolved to on the app, and
// rolls that digest out. still, when set, is asked under the lease whether
// the app as it is now still wants this deploy.
func (s *AppDeployService) deployDigest(ctx context.Context, projectID, appID, image, digest string,
	origin apphost.DeployOrigin, still func(*apphost.App) error) (*apphost.Deploy, error) {
	return s.underLease(ctx, projectID, appID, func(app *apphost.App) (*apphost.Deploy, func(), error) {
		if still != nil {
			if err := still(app); err != nil {
				return nil, nil, err
			}
		}
		cfg := apphost.ConfigFromApp(app)
		cfg.Image = apphost.PinImage(image, digest)
		meta := deployMeta{origin: origin, imageRef: image, digest: digest}
		deploy, startWatch, err := s.rollout(context.WithoutCancel(ctx), app, cfg, meta)
		if err != nil {
			return deploy, startWatch, err
		}
		// Only a recorded deploy moves the app to the image, so a refused one changes nothing.
		s.recordDeployedImage(projectID, appID, image, digest)
		return deploy, startWatch, nil
	})
}

// recordDeployedImage runs under the app's lease, after the deploy is recorded.
func (s *AppDeployService) recordDeployedImage(projectID, appID, image, digest string) {
	app, err := s.lookupApp(projectID, appID)
	if err == nil {
		app.Image, app.ResolvedDigest = image, digest
		err = s.apps.Update(app, app.Version)
	}
	if err != nil {
		log.Printf("record image %s on app %s/%s: %v", image, projectID, appID, err)
	}
}
