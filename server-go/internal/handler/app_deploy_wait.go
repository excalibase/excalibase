package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// POST .../deploy?wait=true answers once the deploy has finished, so a CI step
// is one `curl --fail`: 200 live, 422 failed, 409 superseded, and 202 when the
// wait ran out first: the deploy goes on and is not live yet, so a caller that
// needs to know reads `status` and polls GET .../deploys/{id}, as the published
// deploy action does. Each poll reads the store once, so the wait holds no connection.
const (
	// defaultDeployWait outlasts the rollout timeout (10 minutes), so a waited
	// deploy normally finishes inside it. The edge must allow longer.
	defaultDeployWait = 11 * time.Minute
	defaultWaitPoll   = 2 * time.Second
)

// SetDeployWait bounds how long ?wait=true holds a request.
func (h *AppDeployHandler) SetDeployWait(longest time.Duration) { h.waitLongest = longest }

// DeployWait is the longest ?wait=true holds a request, 0 for the default.
func (h *AppDeployHandler) DeployWait() time.Duration {
	if h == nil {
		return 0
	}
	return h.waitLongest
}

// deployWaitRequest reads ?wait and ?timeout (seconds, held to the server's bound).
func (h *AppDeployHandler) deployWaitRequest(r *http.Request) (time.Duration, error) {
	return deployWaitFrom(r, h.waitLongest)
}

func deployWaitFrom(r *http.Request, longest time.Duration) (time.Duration, error) {
	query := r.URL.Query()
	wait, timeout := query.Get("wait"), query.Get("timeout")
	switch wait {
	case "", "false":
		if timeout != "" {
			return 0, errors.New("timeout is the longest ?wait=true holds the request; it needs wait=true")
		}
		return 0, nil
	case "true":
	default:
		return 0, errors.New("wait must be true or false")
	}
	if longest <= 0 {
		longest = defaultDeployWait
	}
	if timeout == "" {
		return longest, nil
	}
	seconds, err := strconv.Atoi(timeout)
	if err != nil || seconds < 1 {
		return 0, errors.New("timeout must be a whole number of seconds, at least 1")
	}
	// Compared in seconds first: a huge count would overflow a Duration.
	if requested := time.Duration(seconds) * time.Second; seconds < int(longest/time.Second) && requested < longest {
		return requested, nil
	}
	return longest, nil
}

var errDeployWaitEnded = errors.New("the wait for the deploy ended")

// awaitDeploy polls the deploy until it finishes, the wait runs out
// (errDeployWaitEnded) or the caller leaves (the context's error).
func (h *AppDeployHandler) awaitDeploy(ctx context.Context, projectID, appID string, deploy *apphost.Deploy, wait time.Duration) (*apphost.Deploy, error) {
	return awaitDeploy(ctx, func() (*apphost.Deploy, error) { return h.deploys.GetDeploy(projectID, appID, deploy.ID) },
		deploy, deployWait{longest: wait, poll: h.waitPoll, done: func(d *apphost.Deploy) bool { return deployFinished(d.Status) }})
}

// deployWait is how long to poll a deploy, how often, and what ends the wait.
type deployWait struct {
	longest, poll time.Duration
	done          func(*apphost.Deploy) bool
}

func awaitDeploy(ctx context.Context, read func() (*apphost.Deploy, error), deploy *apphost.Deploy, wait deployWait) (*apphost.Deploy, error) {
	poll := wait.poll
	if poll <= 0 {
		poll = defaultWaitPoll
	}
	deadline := time.NewTimer(wait.longest)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for !wait.done(deploy) {
		select {
		case <-ctx.Done():
			return deploy, ctx.Err()
		case <-deadline.C:
			return deploy, errDeployWaitEnded
		case <-ticker.C:
		}
		latest, err := read()
		switch {
		case errors.Is(err, apphost.ErrDeployNotFound), errors.Is(err, apphost.ErrAppNotFound):
			return deploy, err
		case err != nil:
			// A brief store failure is retried on the next poll, not reported.
			log.Printf("deploy wait %s: %v", deploy.ID, err)
		default:
			deploy = latest
		}
	}
	return deploy, nil
}

func deployFinished(status string) bool {
	switch status {
	case apphost.DeployStatusSucceeded, apphost.DeployStatusFailed, apphost.DeployStatusSuperseded,
		apphost.DeployStatusCanary, apphost.DeployStatusAborted:
		return true
	}
	return false
}

// waitedDeployView is a deploy that did not end live, with why.
type waitedDeployView struct {
	deployView
	Error string `json:"error"`
}

// answerWaited writes the deploy the wait ended on.
func (h *AppDeployHandler) answerWaited(w http.ResponseWriter, r *http.Request, deploy *apphost.Deploy, err error) {
	view := newDeployView(deploy)
	if err == nil {
		view = h.withAddress(r.Context(), view)
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return
	case errors.Is(err, errDeployWaitEnded):
		writeJSONStatus(w, http.StatusAccepted, waitedDeployView{view, fmt.Sprintf(
			"deploy %s is still %s; it carries on: poll %s/deploys/%s", deploy.ID, deploy.Status, appPathOf(r), deploy.ID)})
	case err != nil:
		h.writeError(w, err)
	case deploy.Status == apphost.DeployStatusSucceeded:
		writeJSON(w, view)
	case deploy.Status == apphost.DeployStatusCanary:
		writeJSONStatus(w, http.StatusAccepted, waitedDeployView{view, fmt.Sprintf(
			"deploy %s runs as a canary beside the version that serves; promote or abort it: %s/deploys/%s/promote", deploy.ID, appPathOf(r), deploy.ID)})
	case deploy.EndedByAppPause():
		writeJSONStatus(w, http.StatusConflict, waitedDeployView{view,
			fmt.Sprintf("deploy %s was not finished: the app was paused; deploy again to run it", deploy.ID)})
	case deploy.Status == apphost.DeployStatusAborted:
		writeJSONStatus(w, http.StatusConflict, waitedDeployView{view,
			fmt.Sprintf("deploy %s was aborted as a canary; the previous version kept serving", deploy.ID)})
	case deploy.Status == apphost.DeployStatusSuperseded:
		writeJSONStatus(w, http.StatusConflict, waitedDeployView{view,
			fmt.Sprintf("deploy %s was superseded: a newer deploy of the app replaced it", deploy.ID)})
	default:
		writeJSONStatus(w, http.StatusUnprocessableEntity, waitedDeployView{view,
			fmt.Sprintf("deploy %s failed: %s", deploy.ID, deploy.FailureReason)})
	}
}

// appPathOf is the app's API path, as the caller reached it.
func appPathOf(r *http.Request) string {
	return strings.TrimSuffix(r.URL.Path, "/deploy")
}
