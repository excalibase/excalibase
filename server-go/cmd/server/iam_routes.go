package main

import (
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

// newIAMHandler serves the IAM routes over a store that can write policies and read them back; a store that
// cannot leaves the routes unmounted.
func newIAMHandler(store any) *handler.IAMHandler {
	backend, writes := store.(handler.IAMBackend)
	members, reads := store.(membership.Getter)
	directory, resolves := store.(handler.ResourceDirectory)
	if !writes || !reads || !resolves {
		return nil
	}
	return handler.NewIAMHandler(backend, members, directory)
}

// mountIAM adds the policy routes under each org. They answer 404 while FEATURE_IAM is off, decided per request.
func mountIAM(d *handlerDeps) {
	if d.iamHandler != nil && d.orgHandler != nil {
		d.orgHandler.SetIAM(d.iamHandler, features.Require(d.features, features.IAM))
	}
}
