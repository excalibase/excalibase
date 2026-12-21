package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
)

// EXC-1100: a blank NATS_URL turns every announcement into a no-op, so it has to say so at boot.
func TestMissingNatsURLIsLogged(t *testing.T) {
	for _, tc := range []struct {
		name, url string
		warned    bool
	}{
		{"unset", "", true},
		{"set", "nats://127.0.0.1:1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			log.SetOutput(&out)
			defer log.SetOutput(os.Stderr)

			cfg := config.AppConfig{NatsURL: tc.url, NatsUser: natsauth.PrincipalProvisioning, NatsCDCStream: "CDC"}
			publisher, err := newPolicyPublisher(cfg, provisioningNatsOptions(cfg)...)
			if err != nil {
				t.Fatalf("newPolicyPublisher: %v", err)
			}
			defer publisher.Close()

			warned := strings.Contains(out.String(), "NATS_URL is empty")
			if warned != tc.warned {
				t.Fatalf("warned = %v, want %v; log: %q", warned, tc.warned, out.String())
			}
		})
	}
}
