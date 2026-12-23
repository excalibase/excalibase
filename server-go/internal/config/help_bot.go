package config

import (
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
)

const (
	defaultHelpBotMonthlyUSD    = 20
	defaultHelpBotPerUserPerDay = 20
	defaultHelpBotPerOrgPerDay  = 60
)

// HelpBot is Studio's help assistant (EXC-1190). It is off while it has no key of its
// own, which is a secret the operator creates.
type HelpBot struct {
	APIKey string
	// MonthlyUSD is the most it may spend in one calendar month.
	MonthlyUSD    float64
	PerUserPerDay int
	PerOrgPerDay  int
}

// Enabled reports whether the assistant has a key.
func (b HelpBot) Enabled() bool { return b.APIKey != "" }

func loadHelpBot() HelpBot {
	const capName = "HELP_BOT_MONTHLY_USD"
	key := strings.TrimSpace(os.Getenv("HELP_BOT_API_KEY"))
	monthly, err := parsePositiveUSD(os.Getenv(capName), defaultHelpBotMonthlyUSD)
	// Without a key the assistant is off and its settings are nobody's business.
	if err != nil && key != "" {
		log.Fatalf("%s is not a spending cap: %v", capName, err)
	}
	return HelpBot{
		APIKey:        key,
		MonthlyUSD:    monthly,
		PerUserPerDay: envPositiveInt("HELP_BOT_QUESTIONS_PER_DAY", defaultHelpBotPerUserPerDay),
		PerOrgPerDay:  envPositiveInt("HELP_BOT_QUESTIONS_PER_ORG_PER_DAY", defaultHelpBotPerOrgPerDay),
	}
}

func parsePositiveUSD(raw string, fallback float64) (float64, error) {
	if strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) || value <= 0 || math.IsInf(value, 1) {
		return 0, fmt.Errorf("want a positive number of US dollars, got %q", raw)
	}
	return value, nil
}
