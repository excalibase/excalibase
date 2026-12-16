package config

import (
	"testing"
)

func TestServerlessWakerIngressReadsItsEnv(t *testing.T) {
	t.Setenv("SERVERLESS_WAKER_INGRESS", "")
	if got := ServerlessWakerIngress(); got != "" {
		t.Fatalf("unset reads %q", got)
	}
	t.Setenv("SERVERLESS_WAKER_INGRESS", "cilium")
	if got := ServerlessWakerIngress(); got != "cilium" {
		t.Fatalf("set reads %q", got)
	}
}
