package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// errNoCodeLoad: under the lease the app no longer loads outside code, so nothing is stopped.
var errNoCodeLoad = errors.New("the app does not load outside code")

// CodeLoadVariables lists what loads outside code in the app as stored and in the
// config of the deploy that last succeeded, which is what the pods actually run.
func (s *AppDeployService) CodeLoadVariables(app *apphost.App) ([]string, error) {
	found := abuse.CodeLoadVariablesOf(appSubject(app, app.Image, app.Env, "", reconcileSurface))
	last, err := s.deploys.GetLastSucceeded(app.ProjectID, app.ID)
	if err != nil {
		return found, fmt.Errorf("look up the last deploy: %w", err)
	}
	if last != nil {
		cfg := last.Config
		found = append(found, abuse.CodeLoadVariablesOf(appSubjectWithCommand(app, cfg.Image, cfg.Env, cfg.Args, cfg.PreDeployCommand, "", reconcileSurface))...)
	}
	newest, err := s.newestDeployVariables(app)
	return uniqueSorted(append(found, newest...)), err
}

// newestDeployVariables reads the newest deploy whatever its status: an app left FAILED
// by a rollout holds pods of that deploy, not of the last one that succeeded.
func (s *AppDeployService) newestDeployVariables(app *apphost.App) ([]string, error) {
	latest, err := s.deploys.GetLatest(app.ProjectID, app.ID)
	if err != nil {
		return nil, fmt.Errorf("look up the newest deploy: %w", err)
	}
	if latest == nil {
		return nil, nil
	}
	cfg := latest.Config
	return abuse.CodeLoadVariablesOf(appSubjectWithCommand(app, cfg.Image, cfg.Env, cfg.Args, cfg.PreDeployCommand, "", reconcileSurface)), nil
}

func uniqueSorted(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// StopAppLoadingCode stops an app like StopApp, but only if it still loads outside
// code when read under the lease, so an owner who cleaned it meanwhile is not stopped.
// The bool is whether it stopped the app.
func (s *AppDeployService) StopAppLoadingCode(ctx context.Context, projectID, appID string) ([]string, bool, error) {
	var variables []string
	from := append([]string{apphost.StatusCreated, apphost.StatusResuming}, pausableStatuses...)
	_, err := s.pause(ctx, projectID, appID, apphost.StopByCodeCheck, from, func(app *apphost.App) error {
		if app.Status == apphost.StatusStopped {
			return errNoCodeLoad
		}
		found, err := s.CodeLoadVariables(app)
		if err != nil && len(found) == 0 {
			return err
		}
		if len(found) == 0 {
			return errNoCodeLoad
		}
		variables = found
		s.endLeftRecord(app)
		return nil
	})
	if errors.Is(err, errNoCodeLoad) {
		return nil, false, nil
	}
	if err != nil {
		return variables, false, err
	}
	s.markEnvCodeStop(ctx, projectID, appID, variables)
	return variables, true, nil
}

// markEnvCodeStop leaves the reason on the app, for the Studio banner. The app is
// already stopped, so a failure is logged and the stop stands.
func (s *AppDeployService) markEnvCodeStop(ctx context.Context, projectID, appID string, variables []string) {
	suspension := &apphost.Suspension{
		Kind:   apphost.SuspensionEnvCode,
		Reason: fmt.Sprintf("its settings load code from outside its image (%s)", strings.Join(variables, ", ")),
		At:     time.Now().UTC(),
	}
	if err := s.markSuspended(ctx, projectID, appID, suspension); err != nil {
		log.Printf("app %s/%s is stopped for loading code, but not marked: %v", projectID, appID, err)
	}
}
