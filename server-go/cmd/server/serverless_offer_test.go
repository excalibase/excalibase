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
	offerServerless(nil, &warmpool.Hibernation{}, true)
	offerServerless(svc, &warmpool.Hibernation{}, true)
	if !svc.ServerlessOffered() {
		t.Fatal("not offered once the pool and the waker are built")
	}
}

// A pool without a reachable waker (SERVERLESS_WAKER_INGRESS names no way in)
// never offers serverless: a database chosen as serverless would never sleep,
// or worse, sleep with nobody able to wake it.
func TestOfferServerlessNeedsAReachableWaker(t *testing.T) {
	svc := service.NewProvisioningService(nil, nil, nil)
	offerServerless(svc, &warmpool.Hibernation{}, false)
	if svc.ServerlessOffered() {
		t.Fatal("offered with no way for clients to reach the waker")
	}
}
