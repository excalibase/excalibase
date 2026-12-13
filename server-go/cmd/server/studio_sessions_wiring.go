package main

import (
	"context"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// studioSessionsHandler serves the caller's own Studio sessions (EXC-990). The platform store always
// keeps them; a store that does not leaves the routes unmounted, which the route-policy test catches.
func studioSessionsHandler(platform routerStores, d *handlerDeps) *handler.StudioSessionsHandler {
	sessions, ok := platform.(storage.StudioSessionStore)
	if !ok || d.authHandler == nil {
		log.Printf("WARN: the platform store keeps no Studio sessions; /api/auth/sessions is not served")
		return nil
	}
	return d.authHandler.StudioSessions(sessions)
}

// studioMFAReader is the part of the platform store the staff two-step rule reads.
type studioMFAReader interface {
	StudioMFA(ctx context.Context, userID string) (*domain.StudioMFA, error)
}

type storeSecondStep struct{ store studioMFAReader }

func (s storeSecondStep) SecondStepEnrolled(ctx context.Context, userID string) (bool, error) {
	factor, err := s.store.StudioMFA(ctx, userID)
	return factor.Enrolled(), err
}

// staffSecondStepReader reads enrolment from the platform store. A store that keeps none gives a nil
// reader, which the rule answers with 503 for staff rather than letting them through.
func staffSecondStepReader(platform routerStores) auth.SecondStepEnrolment {
	store, ok := platform.(studioMFAReader)
	if !ok {
		return nil
	}
	return storeSecondStep{store: store}
}

// publicRoute reports whether the route a request reaches takes no credential, read from the route table
// the router is pinned to. An unknown route is not public, so the staff rule still holds it.
func publicRoute(r *http.Request) bool {
	row, found := routepolicy.Lookup(r.Method, r.URL.Path)
	return found && row.Auth == routepolicy.AuthPublic
}
