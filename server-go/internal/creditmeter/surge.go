package creditmeter

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
)

// SurgeWindow is the second set of copies a blue-green switch keeps warm beside the serving ones (EXC-918): what that
// set reserves, and the time it ran, from the switch to the moment it was stopped, replaced or switched back to.
type SurgeWindow struct {
	From        time.Time
	To          time.Time
	CPUMilli    int64
	MemoryBytes int64
}

// SurgeSource lists the windows of an org that overlap [from, to).
type SurgeSource interface {
	SurgeWindows(ctx context.Context, orgID string, from, to time.Time) ([]SurgeWindow, error)
}

// SurgeCost is what the windows cost inside [from, to), at percent of the container CPU and RAM prices: each window's vCPUs and
// GiB for the seconds it overlaps the hour, over 730 hours a month. The sum is exact and rounded half up once.
func SurgeCost(windows []SurgeWindow, from, to time.Time, prices Prices, percent int64) credits.Micros {
	total := new(big.Rat)
	rates := prices.RatesFor(TierContainer)
	for _, window := range windows {
		seconds := overlap(window, from, to)
		if seconds <= 0 {
			continue
		}
		perHour := new(big.Rat).Add(share(window.CPUMilli, 1000, rates.VCPUMonth), share(window.MemoryBytes, bytesPerGiB, rates.RAMGiBMonth))
		total.Add(total, perHour.Mul(perHour, new(big.Rat).SetFrac64(seconds.Microseconds(), int64(time.Second/time.Microsecond))))
	}
	total.Quo(total, new(big.Rat).SetInt64(HoursPerMonth*int64(time.Hour/time.Second)))
	total.Mul(total, new(big.Rat).SetFrac64(percent, 100))
	return roundHalfUp(total)
}

// overlap is how long the window ran inside [from, to).
func overlap(window SurgeWindow, from, to time.Time) time.Duration {
	start, end := window.From, window.To
	if start.Before(from) {
		start = from
	}
	if end.After(to) {
		end = to
	}
	return max(0, end.Sub(start))
}

// WithSurgeBilling makes the meter bill the warm second set of a blue-green switch with the hour it ran in, at percent
// of the app CPU and RAM prices. Without it the meter never asks for windows.
func (m *Meter) WithSurgeBilling(source SurgeSource, percent int64) *Meter {
	m.surge, m.surgePercent = source, percent
	return m
}

// surgeOf is the surge cost of one hour and how many windows it held; a surge that cannot be read stops the hour, so
// it is billed later whole rather than without it.
func (m *Meter) surgeOf(ctx context.Context, orgID string, hour, end time.Time) (credits.Micros, int, error) {
	if m.surge == nil {
		return 0, 0, nil
	}
	windows, err := m.surge.SurgeWindows(ctx, orgID, hour, end)
	if err != nil {
		return 0, 0, fmt.Errorf("read the surge windows of %s: %w", hour.Format(time.RFC3339), err)
	}
	return SurgeCost(windows, hour, end, m.prices, m.surgePercent), len(windows), nil
}
