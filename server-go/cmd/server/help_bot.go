package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/helpbot"
	"github.com/excalibase/provisioning-poc/internal/helpdocs"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newHelpBotHandler is nil, leaving the route unmounted, while the bot has no key.
// counter is the shared one, so every replica spends the same daily and monthly budgets.
// Each replica reads the docs for itself, in the background, until ctx ends.
func newHelpBotHandler(ctx context.Context, app config.AppConfig, store any, mail email.Sender, counter ratelimit.Counter) *handler.HelpBotHandler {
	cfg := app.HelpBot
	bot, err := helpbot.New(helpbot.Config{APIKey: cfg.APIKey, MonthlyUSD: cfg.MonthlyUSD, PerUserPerDay: cfg.PerUserPerDay, Docs: publicDocs(),
		PerOrgPerDay: cfg.PerOrgPerDay, Orgs: helpBotOrgs(store), Alert: helpBotAlert(app, store, mail)}, counter)
	if err != nil {
		log.Fatalf("help bot: %v", err)
	}
	if bot == nil {
		return nil
	}
	log.Printf("INFO: help assistant on: model %s, at most %.2f USD a month", helpbot.Model, cfg.MonthlyUSD)
	go bot.KeepDocsFresh(ctx)
	return handler.NewHelpBotHandler(bot)
}

// publicDocs reads the docs pages of the public site; a site with fewer pages
// than this is not the docs.
func publicDocs() helpbot.DocsSource {
	client := helpdocs.NewClient()
	site := helpdocs.Site{URL: helpdocs.PublicSite, MinPages: 30}
	return func(ctx context.Context) ([]helpbot.Section, error) {
		return helpdocs.Fetch(ctx, client, site)
	}
}

// helpBotOrgs names a user's organisations; a store without organisations has none.
func helpBotOrgs(store any) func(context.Context, string) ([]string, error) {
	orgs, ok := store.(storage.OrgStore)
	if !ok {
		return nil
	}
	return func(ctx context.Context, userID string) ([]string, error) {
		found, err := membership.OrgsOf(ctx, orgs, userID)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(found))
		for _, org := range found {
			ids = append(ids, org.ID)
		}
		return ids, nil
	}
}

// helpBotAlert mails the platform admins, without holding up the question that
// found the limit. It is nil, leaving the log line alone, with no mail to send.
func helpBotAlert(app config.AppConfig, store any, mail email.Sender) func(context.Context, string) {
	users, ok := store.(storage.UserStore)
	if !ok || !email.Configured(mail) {
		return nil
	}
	admins := service.PlatformAdminEmails{Users: users}
	return func(_ context.Context, message string) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			to, err := admins.PlatformAdminEmails(ctx)
			if err != nil || len(to) == 0 {
				log.Printf("help bot: no platform admin to mail: %v", err)
				return
			}
			if _, err := mail.Send(ctx, email.Message{
				To: to, From: app.EmailFromAddress, FromName: app.EmailFromName,
				Subject: "Help assistant budget", TextBody: message + ".\n",
			}); err != nil {
				log.Printf("help bot: mail the alert: %v", err)
			}
		}()
	}
}
