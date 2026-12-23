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

// announceProjectChanges connects the publisher and gives it to the provisioning service. The catch-up gets its
// source once the handlers exist, before it is told to run. The publisher is nil when it could not be made.
func announceProjectChanges(cfg config.AppConfig, provSvc *service.ProvisioningService) (*suspensionCatchUp, *service.PolicyChangePublisher) {
	catchUp := newSuspensionCatchUp(nil)
	publisher, err := newPolicyPublisher(cfg, catchUp.options(provisioningNatsOptions(cfg))...)
	if err != nil {
		log.Printf("WARN: policy change publisher: %v", err)
		return catchUp, nil
	}
	provSvc.SetProjectEventPublisher(publisher)
	return catchUp, publisher
}

func closePolicyPublisher(publisher *service.PolicyChangePublisher) {
	if publisher != nil {
		publisher.Close()
	}
}
