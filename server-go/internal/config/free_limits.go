package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// PlanLimits is what an app of one plan is held to. Zero values mean no limit.
type PlanLimits struct {
	// EgressBitsPerSecond caps everything the app's pods send out; 0 is no cap.
	EgressBitsPerSecond int64
	// DenyWebSocket refuses WebSocket upgrades on the app's public routes.
	DenyWebSocket bool
	// MaxDomainsPerApp is how many custom domains one app may hold (EXC-1098); 0 leaves the fixed per-app cap.
	MaxDomainsPerApp int
}

// EgressCap is a plan's monthly outbound allowance. Past MonthlyBytes a project's apps are throttled to
// ThrottleBitsPerSecond until the next calendar month (UTC). MonthlyBytes 0 is no cap.
type EgressCap struct {
	MonthlyBytes          int64
	ThrottleBitsPerSecond int64
}

// FreeLimitsConfig is the plan table behind FEATURE_FREELIMITS. Nothing in it
// is decided in code beyond the defaults, and a mistyped value stops the boot.
// ENTERPRISE has no limits.
type FreeLimitsConfig struct {
	Free     PlanLimits
	Standard PlanLimits

	// FreeCap and StandardCap are the monthly egress allowances (EXC-844); ENTERPRISE has none.
	FreeCap, StandardCap EgressCap
	// CapCheckEvery is how often the leader adds up each project's month of egress.
	CapCheckEvery time.Duration
	// CapMailMaxAttempts is how many times the owner's mail is tried; CapMailBackoff is the wait after the
	// first failure, doubled after each next one.
	CapMailMaxAttempts int
	CapMailBackoff     time.Duration

	err error
}

// defaultFreeDomainsPerApp is what the owner set for Free apps (21 Dec 2026): two custom domains.
const defaultFreeDomainsPerApp = 2

// defaultFreeEgressBPS is about 10 Mbit/s: a 2 MB script arrives in about two seconds.
const defaultFreeEgressBPS = 10_000_000

// For answers the limits of a plan. A plan this table does not know gets the
// Free limits: an unreadable plan must never run unlimited.
func (c FreeLimitsConfig) For(tier domain.TierType) PlanLimits {
	switch tier {
	case domain.Standard:
		return c.Standard
	case domain.Enterprise:
		return PlanLimits{}
	default:
		return c.Free
	}
}

// CapFor answers the monthly egress cap of a plan; an unknown plan gets the Free cap.
func (c FreeLimitsConfig) CapFor(tier domain.TierType) EgressCap {
	switch tier {
	case domain.Standard:
		return c.StandardCap
	case domain.Enterprise:
		return EgressCap{}
	default:
		return c.FreeCap
	}
}

const (
	// defaultFreeMonthlyEgressBytes is 20 GB, the Free allowance of the pricing plan.
	defaultFreeMonthlyEgressBytes = 20_000_000_000
	// defaultOverCapEgressBPS is about 64 kbit/s: a site still answers, a relay is useless.
	defaultOverCapEgressBPS = 64_000
	defaultCapCheckSeconds  = 300
	// defaultCapMailAttempts tries the owner's mail five times; the wait doubles from ten minutes.
	defaultCapMailAttempts       = 5
	defaultCapMailBackoffSeconds = 600
)

func loadFreeLimits() FreeLimitsConfig {
	var errs []string
	plan := func(prefix string, d PlanLimits) PlanLimits {
		limits := d
		limits.EgressBitsPerSecond = envNonNegative(prefix+"_EGRESS_BPS", d.EgressBitsPerSecond, &errs)
		limits.MaxDomainsPerApp = int(envNonNegative(prefix+"_MAX_DOMAINS_PER_APP", int64(d.MaxDomainsPerApp), &errs))
		if raw := strings.TrimSpace(os.Getenv(prefix + "_DENY_WEBSOCKET")); raw != "" {
			deny, err := strconv.ParseBool(raw)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s_DENY_WEBSOCKET=%q is not true or false", prefix, raw))
			} else {
				limits.DenyWebSocket = deny
			}
		}
		return limits
	}
	capOf := func(prefix string, d EgressCap) EgressCap {
		out := d
		out.MonthlyBytes = envNonNegative(prefix+"_MONTHLY_EGRESS_BYTES", d.MonthlyBytes, &errs)
		out.ThrottleBitsPerSecond = envNonNegative(prefix+"_OVER_CAP_EGRESS_BPS", d.ThrottleBitsPerSecond, &errs)
		return out
	}
	cfg := FreeLimitsConfig{
		FreeCap:            capOf("FREELIMITS_FREE", EgressCap{MonthlyBytes: defaultFreeMonthlyEgressBytes, ThrottleBitsPerSecond: defaultOverCapEgressBPS}),
		StandardCap:        capOf("FREELIMITS_STANDARD", EgressCap{}),
		CapCheckEvery:      capCheckEvery(&errs),
		CapMailMaxAttempts: int(envNonNegative("FREELIMITS_CAP_MAIL_MAX_ATTEMPTS", defaultCapMailAttempts, &errs)),
		CapMailBackoff:     time.Duration(envNonNegative("FREELIMITS_CAP_MAIL_BACKOFF_SECONDS", defaultCapMailBackoffSeconds, &errs)) * time.Second,
		Free:               plan("FREELIMITS_FREE", PlanLimits{EgressBitsPerSecond: defaultFreeEgressBPS, MaxDomainsPerApp: defaultFreeDomainsPerApp}),
		Standard:           plan("FREELIMITS_STANDARD", PlanLimits{}),
	}
	if len(errs) > 0 {
		cfg.err = fmt.Errorf("free limits settings: %s", strings.Join(errs, "; "))
	}
	return cfg
}

// envNonNegative reads a whole number of at least 0; a bad value is recorded and the default kept.
func envNonNegative(key string, fallback int64, errs *[]string) int64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		*errs = append(*errs, fmt.Sprintf("%s=%q is not a whole number of at least 0", key, raw))
		return fallback
	}
	return n
}

func capCheckEvery(errs *[]string) time.Duration {
	const key = "FREELIMITS_CAP_CHECK_SECONDS"
	seconds := envNonNegative(key, defaultCapCheckSeconds, errs)
	if seconds == 0 {
		if os.Getenv(key) != "" {
			*errs = append(*errs, key+" must be at least 1")
		}
		seconds = defaultCapCheckSeconds
	}
	return time.Duration(seconds) * time.Second
}

func (c AppConfig) validateFreeLimits() error { return c.FreeLimits.err }
