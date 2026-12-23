package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type helpBotStore struct {
	storage.OrgStore
	storage.UserStore
	err error
}

func (s helpBotStore) FindOrgsByUser(context.Context, string) ([]*domain.Org, error) {
	return []*domain.Org{{ID: "org-a"}, {ID: "org-b"}}, s.err
}

func (s helpBotStore) FindAllUsers(context.Context) ([]*domain.User, error) {
	verified := time.Now()
	return []*domain.User{{Email: "owner@example.test", Role: "platform_admin", Active: true, EmailVerifiedAt: &verified}}, s.err
}

type helpBotMail struct{ sent chan email.Message }

func (m helpBotMail) Send(_ context.Context, msg email.Message) (string, error) {
	m.sent <- msg
	return "id", nil
}

func TestHelpBotOrgsAreTheUsersOwn(t *testing.T) {
	got, err := helpBotOrgs(helpBotStore{})(context.Background(), "u")
	if err != nil || !slices.Equal(got, []string{"org-a", "org-b"}) {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := helpBotOrgs(helpBotStore{err: errors.New("down")})(context.Background(), "u"); err == nil {
		t.Fatal("a store failure was hidden")
	}
	if helpBotOrgs(nil) != nil {
		t.Fatal("orgs without a store")
	}
}

func TestHelpBotAlertsMailThePlatformAdmins(t *testing.T) {
	mail := helpBotMail{sent: make(chan email.Message, 1)}
	alert := helpBotAlert(config.AppConfig{EmailFromAddress: "noreply@example.test"}, helpBotStore{}, mail)
	alert(context.Background(), "used up")
	select {
	case msg := <-mail.sent:
		if !slices.Equal(msg.To, []string{"owner@example.test"}) || msg.TextBody != "used up.\n" {
			t.Fatalf("sent %+v", msg)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no mail")
	}
	if helpBotAlert(config.AppConfig{}, helpBotStore{}, nil) != nil {
		t.Fatal("an alert with no mail to send")
	}
}
