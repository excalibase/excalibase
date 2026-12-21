package main

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// A nil service must become a nil interface, or the deploy handler would call
// through it on an install with no issuer.
func TestAddressStateOfNoDomainServiceIsNil(t *testing.T) {
	if addressStateOf(nil) != nil {
		t.Fatal("no custom-domain service must leave the address state unwired")
	}
	if addressStateOf(&service.AppDomainService{}) == nil {
		t.Fatal("a custom-domain service must be wired")
	}
	if newAppDeployHandler(nil, time.Minute, nil) == nil {
		t.Fatal("the handler is built either way")
	}
}
