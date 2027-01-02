package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-523: a pause, resume or deletion can queue up to three minutes behind
// the app's lease and then wait for its pods, longer than a browser waits for
// one request. The InBackground forms answer with the app as it is and run
// the operation detached from the request; its outcome is the app's status,
// or the LifecycleFailure it records.

// PauseAppInBackground starts PauseApp and answers without waiting for it.
func (s *AppDeployService) PauseAppInBackground(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	return s.lifecycleInBackground(ctx, projectID, appID, nil, func(ctx context.Context) {
		_, _ = s.PauseApp(ctx, projectID, appID)
	})
}

// ResumeAppInBackground starts ResumeApp and answers without waiting for it.
func (s *AppDeployService) ResumeAppInBackground(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	// Refused here, not in the detached run, so the caller is told at once.
	if err := s.checkStart(ctx, projectID); err != nil {
		return nil, err
	}
	return s.lifecycleInBackground(ctx, projectID, appID, nil, func(ctx context.Context) {
		_, _ = s.ResumeApp(ctx, projectID, appID, actor)
	})
}

// DeleteAppInBackground starts DeleteApp and answers without waiting for it;
// an app with a disk is refused at once unless its erasure is confirmed.
func (s *AppDeployService) DeleteAppInBackground(ctx context.Context, projectID, appID string, confirmDeleteDisk bool) (*apphost.App, error) {
	confirmed := func(app *apphost.App) error {
		if app.Disk != nil && !confirmDeleteDisk {
			return ErrAppDiskDeleteUnconfirmed
		}
		return nil
	}
	return s.lifecycleInBackground(ctx, projectID, appID, confirmed, func(ctx context.Context) {
		_ = s.DeleteApp(ctx, projectID, appID, confirmDeleteDisk)
	})
}

func (s *AppDeployService) lifecycleInBackground(ctx context.Context, projectID, appID string,
	admit func(*apphost.App) error, run func(context.Context)) (*apphost.App, error) {
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	if admit != nil {
		if err := admit(app); err != nil {
			return nil, err
		}
	}
	detached := context.WithoutCancel(ctx)
	s.async(func() { run(detached) })
	return app, nil
}

// settleLifecycle records how a pause, resume or deletion ended: a failure in
// words safe to show, or none once one completes. A refusal that changed
// nothing about an app that exists still counts: the caller may not be waiting.
func (s *AppDeployService) settleLifecycle(projectID, appID string, op ProjectOperation, err error) {
	if errors.Is(err, apphost.ErrAppNotFound) || errors.Is(err, ErrAppDiskDeleteUnconfirmed) || errors.Is(err, errNoCodeLoad) || errors.Is(err, errNothingToStop) || errors.Is(err, errLeaseLost) || errors.Is(err, apphost.ErrStoppedByAnother) {
		return
	}
	var failure *apphost.LifecycleFailure
	if err != nil {
		log.Printf("app %s/%s %s: %s did not complete: %v", projectID, appID, refOf(appID), op, err)
		failure = &apphost.LifecycleFailure{Operation: string(op), Reason: lifecycleFailureReason(appID, op, err, s.ownImage(projectID, appID)), At: time.Now().UTC()}
	}
	if recordErr := s.apps.RecordLifecycleFailure(projectID, appID, failure); recordErr != nil &&
		!errors.Is(recordErr, apphost.ErrAppNotFound) {
		log.Printf("app %s/%s: record the %s outcome: %v", projectID, appID, op, recordErr)
	}
}

// ownImage says whether the app runs an image the platform built; an app that cannot be read does not.
func (s *AppDeployService) ownImage(projectID, appID string) bool {
	app, err := s.apps.Get(projectID, appID)
	return err == nil && app != nil && s.internal.Names(app.Image)
}

func lifecycleFailureReason(ref string, op ProjectOperation, err error, ownImage bool) string {
	// What the cluster said of a health wait or a disk job is worded like a deploy's (EXC-1386).
	if errors.Is(err, k8s.ErrAppRollout) || errors.Is(err, k8s.ErrAppDiskJob) {
		return fmt.Sprintf("the %s did not complete. %s", op, customerReason(ref, err, ownImage))
	}
	if words, ok := CustomerWords(err); ok {
		return words
	}
	return fmt.Sprintf("the %s did not complete; try again", op)
}
