package apphost

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// previewNamePrefix starts the name of every preview app. ValidateName refuses it, so only NewPreviewApp
// can make one and a person's app can never take a preview's name.
const previewNamePrefix = "pv--"

const (
	previewNameIDLength = 12
	previewIDPrefix     = "pv-"
)

var validPreviewName = regexp.MustCompile(`^pv--[a-z0-9]{12}$`)

// ErrNoPreviewOfService is a parent that has no page to preview: an internal service, or a preview itself.
var ErrNoPreviewOfService = errors.New("only an app with a web address can have previews")

// NewPreviewApp is the hidden app that runs one pull request's preview. It starts the way its parent
// starts (port, health check, arguments, deploy time) and nothing else: no secret, database reference or
// credential-looking variable, no disk, no internal ports, no pre-deploy command, the smallest tier and one replica.
// previewID is the preview's id.
func NewPreviewApp(parent *App, previewID string) (*App, error) {
	if parent.Internal || parent.Port == 0 || parent.PreviewOf != "" {
		return nil, ErrNoPreviewOfService
	}
	compact := strings.ReplaceAll(strings.ToLower(previewID), "-", "")
	if len(compact) < previewNameIDLength {
		return nil, fmt.Errorf("preview id %q is too short to name an app", previewID)
	}
	return &App{
		ID: PreviewAppID(previewID), ProjectID: parent.ProjectID, Name: previewNamePrefix + compact[:previewNameIDLength],
		Image: parent.Image, Env: previewEnv(parent.Env), Port: parent.Port, HealthCheckPath: parent.HealthCheckPath,
		Args: append([]string(nil), parent.Args...), DeployTimeoutSeconds: parent.DeployTimeoutSeconds,
		Replicas: 1, Tier: domain.Free, PreviewOf: parent.ID, Status: StatusCreated,
	}, nil
}

// previewEnv keeps plain values only: a secret, a database reference or a value named like a credential
// would hand the parent's production access to code the pull request wrote.
func previewEnv(env []EnvVar) []EnvVar {
	kept := make([]EnvVar, 0, len(env))
	for _, variable := range env {
		if variable.Kind == KindLiteral && variable.Value != nil && !LooksLikeCredential(variable.Name) {
			kept = append(kept, variable)
		}
	}
	return kept
}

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

// PreviewAppID is the id of the app that runs the preview with that id.
func PreviewAppID(previewID string) string { return previewIDPrefix + previewID }
