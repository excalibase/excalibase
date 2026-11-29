package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestTheCreditMailsNameTheSenderTheSupportAddressAndStudio(t *testing.T) {
	got := creditNoticeMail(config.AppConfig{EmailFromAddress: "noreply@x.test", EmailFromName: "Excalibase", SupportEmail: "help@x.test", StudioURL: "https://studio.x.test"})
	if got.From != "noreply@x.test" || got.FromName != "Excalibase" || got.SupportEmail != "help@x.test" || got.StudioURL != "https://studio.x.test" {
		t.Fatalf("%+v", got)
	}
}

func TestNothingMailsOffTheCloudOrWithoutAMailSender(t *testing.T) {
	startCreditNotice(zeroConfig("selfhosted", features.CreditBurn), nil, liveSender{})()
	startCreditNotice(zeroConfig("cloud"), nil, liveSender{})()
	startCreditNotice(zeroConfig("cloud", features.CreditBurn), nil, email.NewNoopSender())()
	startCreditNotice(zeroConfig("cloud", features.CreditBurn), nil, liveSender{})()
}

func TestTheBillingStartComesFromConfig(t *testing.T) {
	start := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	cfg := config.AppConfig{Credits: config.CreditsConfig{BillingStartsAt: start}}
	if got := creditBillingStart(cfg); !got.Equal(start) {
		t.Fatalf("%v", got)
	}
}

func TestTheNoticeLoopAndTheBillingFloorAreWiredAtBoot(t *testing.T) {
	for file, want := range map[string]string{
		"main.go":                "defer startCreditNotice(cfg, sqlStore, deps.emailSender)()",
		"wire_credits_meter.go":  ".WithBillingStart(creditBillingStart(cfg))",
		"wire_credits_notice.go": "creditnotice.New(zero,",
	} {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), want) {
			t.Errorf("%s never contains %q", file, want)
		}
	}
}
