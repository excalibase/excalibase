package apphost

import (
	"errors"
	"regexp"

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
// starts (port, health check, deploy time, arguments that carry no credential) and nothing else: no secret,
// database reference or credential, no disk, no internal ports, no pre-deploy command, the smallest tier and
// one replica. previewID is the preview's id; label is the random part of its name and address.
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
		Image: parent.Image, Env: previewEnv(parent.Env), Port: parent.Port, HealthCheckPath: parent.HealthCheckPath,
		Args: previewArgs(parent.Args), DeployTimeoutSeconds: parent.DeployTimeoutSeconds,
		Replicas: 1, Tier: domain.Free, PreviewOf: parent.ID, Status: StatusCreated,
	}, nil
}

// PreviewAppID is the id of the app that runs the preview with that id.
func PreviewAppID(previewID string) string { return previewIDPrefix + previewID }

// previewLooksLikeAccess is a variable name that points at a service of the project or holds a way into one.
var previewLooksLikeAccess = regexp.MustCompile(`(?i)(URL|URI|DSN|CONN|DATABASE|^PG|^MYSQL)`)

// urlWithUserinfo is a value that carries a login: scheme://user:password@host.
var urlWithUserinfo = regexp.MustCompile(`://[^/\s]*@`)

// previewEnv keeps plain values only: a secret, a database reference, a credential or a connection string
// would hand the parent's production access to code the pull request wrote. A variable is dropped by its
// name (credential, or something that names a service) or by what its value holds (a login in a URL).
func previewEnv(env []EnvVar) []EnvVar {
	kept := make([]EnvVar, 0, len(env))
	for _, variable := range env {
		if variable.Kind != KindLiteral || variable.Value == nil {
			continue
		}
		if LooksLikeCredential(variable.Name) || previewLooksLikeAccess.MatchString(variable.Name) || urlWithUserinfo.MatchString(*variable.Value) {
			continue
		}
		kept = append(kept, variable)
	}
	return kept
}

// previewArgs are the parent's arguments, or none when one of them carries a credential (--password=...).
func previewArgs(args []string) []string {
	for _, arg := range args {
		if credentialArg.MatchString(arg) {
			return nil
		}
	}
	return append([]string(nil), args...)
}

var credentialArg = regexp.MustCompile(`(?i)(KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL)[^=\s]*=`)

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
