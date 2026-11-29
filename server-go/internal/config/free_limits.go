package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// PlanLimits is what an app of one plan is held to. Zero values mean no limit.
type PlanLimits struct {
	// EgressBitsPerSecond caps everything the app's pods send out; 0 is no cap.
	EgressBitsPerSecond int64
	// DenyWebSocket refuses WebSocket upgrades on the app's public routes.
	DenyWebSocket bool
}

// FreeLimitsConfig is the plan table behind FEATURE_FREELIMITS. Nothing in it
// is decided in code beyond the defaults, and a mistyped value stops the boot.
// ENTERPRISE has no limits.
type FreeLimitsConfig struct {
	Free     PlanLimits
	Standard PlanLimits

	err error
}

// defaultFreeEgressBPS is about 1 Mbit/s.
const defaultFreeEgressBPS = 1_000_000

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

func loadFreeLimits() FreeLimitsConfig {
	var errs []string
	plan := func(prefix string, d PlanLimits) PlanLimits {
		limits := d
		if raw := strings.TrimSpace(os.Getenv(prefix + "_EGRESS_BPS")); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 0 {
				errs = append(errs, fmt.Sprintf("%s_EGRESS_BPS=%q is not a whole number of at least 0", prefix, raw))
			} else {
				limits.EgressBitsPerSecond = n
			}
		}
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
	cfg := FreeLimitsConfig{
		Free:     plan("FREELIMITS_FREE", PlanLimits{EgressBitsPerSecond: defaultFreeEgressBPS}),
		Standard: plan("FREELIMITS_STANDARD", PlanLimits{}),
	}
	if len(errs) > 0 {
		cfg.err = fmt.Errorf("free limits settings: %s", strings.Join(errs, "; "))
	}
	return cfg
}

func (c AppConfig) validateFreeLimits() error { return c.FreeLimits.err }
