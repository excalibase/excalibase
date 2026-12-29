package credits

import (
	"context"
	"time"
)

// lowCreditPercent is the share of the sign-up credit under which Studio warns that credit is running low.
const lowCreditPercent = 20

// PausedService is a service paused because the credit ran out.
type PausedService struct {
	Kind      string    `json:"kind"`
	ProjectID string    `json:"projectId"`
	ServiceID string    `json:"serviceId"`
	Name      string    `json:"name"`
	PausedAt  time.Time `json:"pausedAt"`
}

// ZeroInfo is what the org's credit state is, as the store keeps it.
type ZeroInfo struct {
	AtZero bool
	// Since is when the credit ran out; nil until the first pass saw it.
	Since  *time.Time
	Paused []PausedService
	// WarnedAt is when the org was warned of a pause; the grace is counted from then.
	WarnedAt *time.Time
	// WillPause says whether anything runs above the free allowance; nil when that was not read.
	WillPause *bool
}

// ZeroSource reads where an org stands when its credit runs out.
type ZeroSource interface {
	OrgZero(ctx context.Context, orgID string) (ZeroInfo, error)
}

// ZeroView is what Studio shows of credit running low, used up, and what that paused.
type ZeroView struct {
	AtZero    bool `json:"atZero"`
	LowCredit bool `json:"lowCredit"`
	// GraceEndsAt is the day compute above the free allowance pauses; nil while the org has credit.
	GraceEndsAt *time.Time      `json:"graceEndsAt"`
	GraceDays   int             `json:"graceDays"`
	Paused      []PausedService `json:"paused"`
	WillPause   *bool           `json:"willPause,omitempty"`
}

// SetZero turns on the $0 section of the overview: with it, the overview says when
// compute will pause and which services already did. Set once at boot.
func (s *Service) SetZero(source ZeroSource, grace time.Duration) {
	s.zero, s.grace = source, grace
}

func (s *Service) zeroView(ctx context.Context, orgID string, balance Micros, now time.Time) (*ZeroView, error) {
	if s.zero == nil {
		return nil, nil
	}
	info, err := s.zero.OrgZero(ctx, orgID)
	if err != nil {
		return nil, err
	}
	view := &ZeroView{AtZero: info.AtZero, GraceDays: int(s.grace / (24 * time.Hour)), Paused: info.Paused, WillPause: info.WillPause}
	if view.Paused == nil {
		view.Paused = []PausedService{}
	}
	view.LowCredit = balance > 0 && balance*100 <= s.rules.TrialAmount*lowCreditPercent
	if info.AtZero {
		start := now
		if info.Since != nil {
			start = *info.Since
		}
		ends := s.pauseAt(info, start, now)
		view.GraceEndsAt = &ends
	}
	return view, nil
}

// pauseAt is a whole grace after the warning, as the enforcer counts it. An org that has something to
// pause and was not warned yet gets no earlier date than a grace from now.
func (s *Service) pauseAt(info ZeroInfo, start, now time.Time) time.Time {
	if info.WarnedAt != nil {
		return info.WarnedAt.Add(s.grace)
	}
	ends := start.Add(s.grace)
	if info.WillPause != nil && *info.WillPause && ends.Before(now) {
		return now.Add(s.grace)
	}
	return ends
}
