package config

import "testing"

func TestLoadHelpBotIsOffWithoutAKey(t *testing.T) {
	for _, name := range []string{"HELP_BOT_API_KEY", "HELP_BOT_MONTHLY_USD", "HELP_BOT_QUESTIONS_PER_DAY", "HELP_BOT_QUESTIONS_PER_ORG_PER_DAY"} {
		t.Setenv(name, "")
	}
	t.Setenv("ANTHROPIC_API_KEY", "not-the-bots-key")
	cfg := Load()
	if cfg.HelpBot.Enabled() {
		t.Fatal("the bot is on without its own key")
	}
	if cfg.HelpBot.MonthlyUSD != 20 || cfg.HelpBot.PerUserPerDay != 20 || cfg.HelpBot.PerOrgPerDay != 60 {
		t.Fatalf("defaults = %+v", cfg.HelpBot)
	}
}

func TestLoadHelpBotReadsItsSettings(t *testing.T) {
	t.Setenv("HELP_BOT_API_KEY", " test-key-not-real\n")
	t.Setenv("HELP_BOT_MONTHLY_USD", "7.5")
	t.Setenv("HELP_BOT_QUESTIONS_PER_DAY", "3")
	t.Setenv("HELP_BOT_QUESTIONS_PER_ORG_PER_DAY", "9")
	got := Load().HelpBot
	want := HelpBot{APIKey: "test-key-not-real", MonthlyUSD: 7.5, PerUserPerDay: 3, PerOrgPerDay: 9}
	if got != want || !got.Enabled() {
		t.Fatalf("got %+v", got)
	}
}

func TestParseHelpBotMonthlyUSD(t *testing.T) {
	for _, bad := range []string{"0", "-1", "twenty", "NaN", "Inf"} {
		if _, err := parsePositiveUSD(bad, 20); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

// A mistyped cap for a feature that is off must not keep the server from starting.
func TestLoadHelpBotIgnoresABadCapWithoutAKey(t *testing.T) {
	t.Setenv("HELP_BOT_API_KEY", "")
	t.Setenv("HELP_BOT_MONTHLY_USD", "twenty")
	if got := loadHelpBot(); got.Enabled() {
		t.Fatalf("got %+v", got)
	}
}
