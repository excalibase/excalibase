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
)

// HelpBot is Studio's help assistant (EXC-1190). It is off while it has no key of its
// own, which is a secret the operator creates.
type HelpBot struct {
	APIKey string
	// MonthlyUSD is the most it may spend in one calendar month.
	MonthlyUSD    float64
	PerUserPerDay int
	// DocsPath overrides the docs file built into the image (tests, local runs).
	DocsPath string
}

// Enabled reports whether the assistant has a key.
func (b HelpBot) Enabled() bool { return b.APIKey != "" }

func loadHelpBot() HelpBot {
	const capName = "HELP_BOT_MONTHLY_USD"
	monthly, err := parsePositiveUSD(os.Getenv(capName), defaultHelpBotMonthlyUSD)
	if err != nil {
		log.Fatalf("%s is not a spending cap: %v", capName, err)
	}
	return HelpBot{
		APIKey:        strings.TrimSpace(os.Getenv("HELP_BOT_API_KEY")),
		MonthlyUSD:    monthly,
		PerUserPerDay: envPositiveInt("HELP_BOT_QUESTIONS_PER_DAY", defaultHelpBotPerUserPerDay),
		DocsPath:      os.Getenv("HELP_BOT_DOCS_PATH"),
	}
}

func parsePositiveUSD(raw string, fallback float64) (float64, error) {
	if strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || !(value > 0) || math.IsInf(value, 1) {
		return 0, fmt.Errorf("want a positive number of US dollars, got %q", raw)
	}
	return value, nil
}
