package main

import (
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/helpbot"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// newHelpBotHandler is nil, leaving the route unmounted, while the bot has no key.
// counter is the shared one, so every replica spends the same daily and monthly budgets.
func newHelpBotHandler(cfg config.HelpBot, counter ratelimit.Counter) *handler.HelpBotHandler {
	bot, err := helpbot.New(helpbot.Config{APIKey: cfg.APIKey, MonthlyUSD: cfg.MonthlyUSD, PerUserPerDay: cfg.PerUserPerDay, DocsPath: cfg.DocsPath}, counter)
	if err != nil {
		log.Fatalf("help bot: %v", err)
	}
	if bot == nil {
		return nil
	}
	log.Printf("INFO: help assistant on: model %s, at most %.2f USD a month", helpbot.Model, cfg.MonthlyUSD)
	return handler.NewHelpBotHandler(bot)
}
