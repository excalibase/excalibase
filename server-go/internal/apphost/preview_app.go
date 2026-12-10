package apphost

import (
	"errors"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// previewIDPrefix starts the id of every preview app; the rest is the preview's id.
const previewIDPrefix = "pv-"

// validPreviewName is the exact shape of a preview app's name: pv- and 26 random base32 characters. The name is
// also the first label of the preview's address, so it carries all the randomness that keeps the address unguessable.
// ValidateName refuses this shape, so only NewPreviewApp can make one.
var validPreviewName = regexp.MustCompile(`^pv-[a-z2-7]{26}$`)

// IsPreviewName reports whether name has the shape of a preview app's name.
func IsPreviewName(name string) bool { return validPreviewName.MatchString(name) }

// ErrNoPreviewOfService is a parent that has no page to preview: an internal service, or a preview itself.
var ErrNoPreviewOfService = errors.New("only an app with a web address can have previews")

// ErrBadPreviewLabel is a label that is not 26 base32 characters.
var ErrBadPreviewLabel = errors.New("a preview's label is 26 lowercase base32 characters")

// NewPreviewApp is the hidden app that runs one pull request's preview. It starts the way its parent
// starts (image, port, health check, deploy time) and nothing else: no variable and no argument, because a name
// or value filter never converges on what holds a credential. A preview gets variables only by the Admin's own
// opt-in by name (preview variables, EXC-660 phase 5). No secret, database reference, disk, internal port or
// pre-deploy command either; the smallest tier and one replica. previewID is the preview's id; label is the random part of its name and address.
func NewPreviewApp(parent *App, previewID, label string) (*App, error) {
	if parent.Internal || parent.Port == 0 || parent.PreviewOf != "" {
		return nil, ErrNoPreviewOfService
	}
	name := previewIDPrefix + label
	if !validPreviewName.MatchString(name) {
		return nil, ErrBadPreviewLabel
	}
	return &App{
		ID: PreviewAppID(previewID), ProjectID: parent.ProjectID, Name: name,
		Image: parent.Image, Env: []EnvVar{}, Port: parent.Port, HealthCheckPath: parent.HealthCheckPath,
		DeployTimeoutSeconds: parent.DeployTimeoutSeconds,
		Replicas:             1, Tier: domain.Free, PreviewOf: parent.ID, Status: StatusCreated,
	}, nil
}

// PreviewDatabaseEnvName is the variable a preview that may read the project's database gets its connection URL in.
const PreviewDatabaseEnvName = "DATABASE_URL"

// PreviewIDOf is the id of the preview that the hidden app with that id runs.
func PreviewIDOf(appID string) string { return strings.TrimPrefix(appID, previewIDPrefix) }

// PreviewAppID is the id of the app that runs the preview with that id.
func PreviewAppID(previewID string) string { return previewIDPrefix + previewID }

// validateOwnName holds a preview app to the preview shape and every other app to the ordinary name rules.
func (a *App) validateOwnName() error {
	if a.PreviewOf == "" {
		return ValidateName(a.Name)
	}
	if !validPreviewName.MatchString(a.Name) {
		return errors.New("invalid preview app name")
	}
	return nil
}

// routeName checks the name an address is made of: an ordinary app's, or a preview's.
func routeName(name string) error {
	if IsPreviewName(name) {
		return nil
	}
	return ValidateName(name)
}
