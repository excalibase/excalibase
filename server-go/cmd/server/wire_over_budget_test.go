package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

type noAudience struct{}

func (noAudience) OrgAudience(context.Context, string) (string, []string, error) { return "", nil, nil }

type quietSender struct{ sent int }

func (s *quietSender) Send(context.Context, email.Message) (string, error) {
	s.sent++
	return "id", nil
}

func TestOverBudgetHookNeedsAMailSender(t *testing.T) {
	if hook := overBudgetHook(config.AppConfig{}, noAudience{}, email.NewNoopSender()); hook != nil {
		t.Error("with no sender configured there is nothing to hook")
	}
	if hook := overBudgetHook(config.AppConfig{}, noAudience{}, nil); hook != nil {
		t.Error("a missing sender is not a sender")
	}
	if hook := overBudgetHook(config.AppConfig{}, noAudience{}, &quietSender{}); hook == nil {
		t.Error("a configured sender gets the hook")
	}
}

func TestOverBudgetHookHandsARefusalToTheMail(t *testing.T) {
	hook := overBudgetHook(config.AppConfig{}, noAudience{}, &quietSender{})
	// No recipients: the mail logs and sends nothing, and the hook returns without waiting.
	hook(context.Background(), "org-1", &planbudget.Refusal{Dimension: "CPU"})
}
