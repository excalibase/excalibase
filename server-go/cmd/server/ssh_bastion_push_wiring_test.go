package main

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
)

func sshOn() config.AppConfig {
	return config.AppConfig{ProvisionerMode: "k8s", PlatformDBURL: "postgres://x", DarkFeatures: []features.Feature{features.SSHBastion}}
}

// The listener's connection is counted in the budget only while the feature is on.
func TestListenerConnections_AreCountedOnlyWhileSSHBastionIsOn(t *testing.T) {
	if got := listenerConnections(config.AppConfig{ProvisionerMode: "k8s"}); got != 0 {
		t.Errorf("flag off holds %d", got)
	}
	if got := listenerConnections(sshOn()); got != sshtunnel.ListenConnections {
		t.Errorf("flag on holds %d", got)
	}
}

// With the flag off, or the bastion not wired, nothing listens and the stop is safe to call.
func TestStartSSHTunnelPusher_DoesNothingUnlessWired(t *testing.T) {
	events := sshtunnel.NewEvents(1)
	off := sshOn()
	off.DarkFeatures = nil
	for name, tc := range map[string]struct {
		cfg   config.AppConfig
		parts sshBastionParts
	}{
		"flag off":    {off, sshBastionParts{service: &sshtunnel.Service{}, events: events}},
		"not wired":   {sshOn(), sshBastionParts{}},
		"no events":   {sshOn(), sshBastionParts{service: &sshtunnel.Service{}}},
		"no database": {config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: []features.Feature{features.SSHBastion}}, sshBastionParts{service: &sshtunnel.Service{}, events: events}},
	} {
		t.Run(name, func(t *testing.T) { startSSHTunnelPusher(tc.cfg, tc.parts)() })
	}
}

// A database that cannot be reached does not stop the server from starting the push, or from stopping it:
// the listener keeps retrying and the periodic recheck closes tunnels meanwhile.
func TestStartSSHTunnelPusher_StartsAndStopsEvenWhileTheDatabaseIsAway(t *testing.T) {
	cfg := sshOn()
	cfg.PlatformDBURL = "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	stopped := make(chan struct{})
	go func() {
		startSSHTunnelPusher(cfg, sshBastionParts{service: &sshtunnel.Service{}, events: sshtunnel.NewEvents(1)})()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the push did not stop")
	}
}
