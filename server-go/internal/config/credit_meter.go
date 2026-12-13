package config

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// CreditMeterConfig is the price table behind FEATURE_CREDITBURN
// (EXC-866). Prices are micro-dollars per month. None of it is decided in code, and a
// mistyped value stops the boot: a silent default would quietly change what people are billed.
type CreditMeterConfig struct {
	// PriceVersion is written on every charge so a price change can be traced.
	PriceVersion string
	// Container is charged for apps and the functions runtime, Database for every managed database.
	Container CreditRates
	Database  CreditRates
	// GraceDays is how long compute above the free allowance keeps running once the credit is used up.
	GraceDays int
	// TransitionMaxAgeMinutes is how long a service may sit in a changing state (starting, pausing,
	// resuming, restoring) and still hold its org out of credit pauses; after that it is ignored.
	TransitionMaxAgeMinutes int
	// SurgePricePercent is what the warm second set of a blue-green switch costs, as a percent of the app CPU and RAM
	// prices above (EXC-918): 100 bills it like any other copies, 0 makes it free. Used only with FEATURE_APP_SURGE_BILLING.
	SurgePricePercent int

	err error
}

// CreditRates are the micro-dollars a month of each resource costs for one kind of service.
type CreditRates struct {
	VCPUMonthMicros    int64
	RAMGiBMonthMicros  int64
	DiskGiBMonthMicros int64
}

type creditRatesJSON struct {
	VCPUMonthMicros    *int64 `json:"vcpuMonthMicros"`
	RAMGiBMonthMicros  *int64 `json:"ramGiBMonthMicros"`
	DiskGiBMonthMicros *int64 `json:"diskGiBMonthMicros"`
}

type creditPricesJSON struct {
	Version   string          `json:"version"`
	Container creditRatesJSON `json:"container"`
	Database  creditRatesJSON `json:"database"`
	// The single-rate shape of version v1, only to refuse it with a clear message.
	LegacyVCPUMonthMicros *int64 `json:"vcpuMonthMicros"`
}

// defaultCreditPrices (v2): containers (apps, functions) are $7.30 per vCPU-month, $2.90 per GiB-month of RAM and
// $0.05 per GiB-month of disk; managed databases are $12.20, $4.90 and $0.08.
const defaultCreditPrices = `{"version":"v2",` +
	`"container":{"vcpuMonthMicros":7300000,"ramGiBMonthMicros":2900000,"diskGiBMonthMicros":50000},` +
	`"database":{"vcpuMonthMicros":12200000,"ramGiBMonthMicros":4900000,"diskGiBMonthMicros":80000}}`

const creditPricesShape = `{"version":"..","container":{"vcpuMonthMicros":..,"ramGiBMonthMicros":..,"diskGiBMonthMicros":..},"database":{same three}}`

func (r creditRatesJSON) rates() (CreditRates, bool) {
	if r.VCPUMonthMicros == nil || r.RAMGiBMonthMicros == nil || r.DiskGiBMonthMicros == nil ||
		*r.VCPUMonthMicros < 0 || *r.RAMGiBMonthMicros < 0 || *r.DiskGiBMonthMicros < 0 {
		return CreditRates{}, false
	}
	return CreditRates{VCPUMonthMicros: *r.VCPUMonthMicros, RAMGiBMonthMicros: *r.RAMGiBMonthMicros, DiskGiBMonthMicros: *r.DiskGiBMonthMicros}, true
}

func loadCreditMeter() CreditMeterConfig {
	var errs []string
	cfg := CreditMeterConfig{}
	raw := strings.TrimSpace(envOr("CREDIT_PRICES", defaultCreditPrices))
	var prices creditPricesJSON
	if err := json.Unmarshal([]byte(raw), &prices); err != nil {
		errs = append(errs, fmt.Sprintf("CREDIT_PRICES is not valid JSON: %v", err))
	} else if prices.LegacyVCPUMonthMicros != nil {
		errs = append(errs, "CREDIT_PRICES uses the old single-rate shape; prices are now per kind of service: "+creditPricesShape)
	} else if container, containerOK := prices.Container.rates(); prices.Version == "" || !containerOK {
		errs = append(errs, "CREDIT_PRICES needs a version and, for container, a price of at least 0 for vcpuMonthMicros, ramGiBMonthMicros and diskGiBMonthMicros: "+creditPricesShape)
	} else if database, databaseOK := prices.Database.rates(); !databaseOK {
		errs = append(errs, "CREDIT_PRICES needs, for database, a price of at least 0 for vcpuMonthMicros, ramGiBMonthMicros and diskGiBMonthMicros: "+creditPricesShape)
	} else {
		cfg.PriceVersion, cfg.Container, cfg.Database = prices.Version, container, database
	}
	cfg.GraceDays = graceDays(&errs)
	cfg.TransitionMaxAgeMinutes = transitionMaxAgeMinutes(&errs)
	cfg.SurgePricePercent = surgePricePercent(&errs)
	if len(errs) > 0 {
		cfg.err = fmt.Errorf("credit meter settings: %s", strings.Join(errs, "; "))
	}
	return cfg
}

const (
	defaultGraceDays = 7
	maxGraceDays     = 365
)

// graceDays reads CREDIT_GRACE_DAYS: whole days from 0 (pause at once) to a year.
func graceDays(errs *[]string) int {
	raw := strings.TrimSpace(envOr("CREDIT_GRACE_DAYS", ""))
	if raw == "" {
		return defaultGraceDays
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 || days > maxGraceDays {
		*errs = append(*errs, fmt.Sprintf("CREDIT_GRACE_DAYS=%q is not a whole number of days from 0 to %d", raw, maxGraceDays))
		return defaultGraceDays
	}
	return days
}

const (
	defaultTransitionMaxAgeMinutes = 30
	maxTransitionMaxAgeMinutes     = 24 * 60
)

func transitionMaxAgeMinutes(errs *[]string) int {
	raw := strings.TrimSpace(envOr("CREDIT_TRANSITION_MAX_AGE_MINUTES", ""))
	if raw == "" {
		return defaultTransitionMaxAgeMinutes
	}
	minutes, err := strconv.Atoi(raw)
	if err != nil || minutes < 1 || minutes > maxTransitionMaxAgeMinutes {
		*errs = append(*errs, fmt.Sprintf("CREDIT_TRANSITION_MAX_AGE_MINUTES=%q is not a whole number of minutes from 1 to %d", raw, maxTransitionMaxAgeMinutes))
		return defaultTransitionMaxAgeMinutes
	}
	return minutes
}

func (c AppConfig) validateCreditMeter() error { return c.CreditMeter.err }

const (
	defaultSurgePricePercent = 100
	maxSurgePricePercent     = 1000
)

// surgePricePercent reads CREDIT_SURGE_PRICE_PERCENT: a whole percent from 0 (free) to 1000.
func surgePricePercent(errs *[]string) int {
	raw := strings.TrimSpace(envOr("CREDIT_SURGE_PRICE_PERCENT", ""))
	if raw == "" {
		return defaultSurgePricePercent
	}
	percent, err := strconv.Atoi(raw)
	if err != nil || percent < 0 || percent > maxSurgePricePercent {
		*errs = append(*errs, fmt.Sprintf("CREDIT_SURGE_PRICE_PERCENT=%q is not a whole percent from 0 to %d", raw, maxSurgePricePercent))
		return defaultSurgePricePercent
	}
	return percent
}
