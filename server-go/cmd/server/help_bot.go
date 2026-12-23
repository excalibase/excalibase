package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/helpbot"
	"github.com/excalibase/provisioning-poc/internal/helpdocs"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// newHelpBotHandler is nil, leaving the route unmounted, while the bot has no key.
// counter is the shared one, so every replica spends the same daily and monthly budgets.
// Each replica reads the docs for itself, in the background, until ctx ends.
func newHelpBotHandler(ctx context.Context, cfg config.HelpBot, counter ratelimit.Counter) *handler.HelpBotHandler {
	bot, err := helpbot.New(helpbot.Config{APIKey: cfg.APIKey, MonthlyUSD: cfg.MonthlyUSD, PerUserPerDay: cfg.PerUserPerDay, Docs: publicDocs()}, counter)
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
