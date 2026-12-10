package main

import (
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

// newIAMHandler serves the IAM routes over a store that can write policies and read them back, and service accounts when it keeps them; a store that
// cannot leaves the routes unmounted.
func newIAMHandler(store any) *handler.IAMHandler {
	backend, writes := store.(handler.IAMBackend)
	members, reads := store.(membership.Getter)
	directory, resolves := store.(handler.ResourceDirectory)
	if !writes || !reads || !resolves {
		return nil
	}
	iamHandler := handler.NewIAMHandler(backend, members, directory)
	if accounts, hasAccounts := store.(handler.ServiceAccountBackend); hasAccounts {
		iamHandler.WithServiceAccounts(accounts)
	}
	return iamHandler
}

// mountIAM adds the policy routes under each org. They answer 404 while FEATURE_IAM is off, decided per request.
func mountIAM(d *handlerDeps) {
	if d.iamHandler != nil && d.orgHandler != nil {
		d.orgHandler.SetIAM(d.iamHandler, features.Require(d.features, features.IAM))
	}
}
