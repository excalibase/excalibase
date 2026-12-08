package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// Without the deploy history to ask, a recreated Service would get no canary back (EXC-919).
func TestWireAppStandby_TheClusterClientAsksTheDeployHistoryForCanaries(t *testing.T) {
	var kube canaryAsker = &k8s.Client{} // what the wiring looks for is what the real client has
	_ = kube
	fake := &fakeCanaryAsker{}
	wireAppStandby(config.AppConfig{}, service.NewAppDeployService(nil, nil, nil, nil, nil, k8s.AppRenderOptions{}), nil, fake)
	if fake.status == nil {
		t.Fatal("the client was not given the deploy history")
	}
}

type fakeCanaryAsker struct{ status k8s.CanaryStatus }

func (f *fakeCanaryAsker) SetCanaryStatus(status k8s.CanaryStatus) { f.status = status }
