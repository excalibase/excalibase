package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

// Serverless is offered only once the pool's switch is handed over, and a boot
// with no provisioning service hands it to nobody.
func TestOfferServerlessHandsTheSwitchToTheService(t *testing.T) {
	svc := service.NewProvisioningService(nil, nil, nil)
	if svc.ServerlessOffered() {
		t.Fatal("offered before the pool was built")
	}
	offerServerless(nil, &warmpool.Hibernation{})
	offerServerless(svc, &warmpool.Hibernation{})
	if !svc.ServerlessOffered() {
		t.Fatal("not offered once the pool is built")
	}
}
