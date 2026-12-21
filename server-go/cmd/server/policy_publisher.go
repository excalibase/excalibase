package main

import (
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/nats-io/nats.go"
)

// newPolicyPublisher is the publisher of schema, permission, suspension and signing-key changes.
// Without a URL it sends nothing and says so once here, as every later publish is silent (EXC-1100).
func newPolicyPublisher(cfg config.AppConfig, opts ...nats.Option) (*service.PolicyChangePublisher, error) {
	if cfg.NatsURL == "" {
		log.Print("WARN: NATS_URL is empty: schema, permission, suspension and signing-key changes are not announced")
	}
	return service.NewPolicyChangePublisher(cfg.NatsURL, opts...)
}
