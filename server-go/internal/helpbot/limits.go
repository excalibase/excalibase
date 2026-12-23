package helpbot

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

const (
	defaultPerMinute    = 5
	defaultPerOrgPerDay = 60
	// dayShare is the part of the month's questions one day may take, so a flood
	// costs one day and not the month.
	dayShare = 10
	// warnAtPercent of the month the operator hears about it.
	warnAtPercent = 80

	monthLayout  = "2006-01"
	minuteWindow = time.Minute
	dayWindow    = 48 * time.Hour
	monthWindow  = 32 * 24 * time.Hour
)

var (
	// ErrBusy is a user asking faster than a person reads.
	ErrBusy = fmt.Errorf("%w: too many questions in a minute", ErrDailyLimit)
	// ErrOrgLimit is an organisation that has asked its questions for today.
	ErrOrgLimit = fmt.Errorf("%w: the organisation's", ErrDailyLimit)
	// ErrDayUsedUp is every question of today taken.
	ErrDayUsedUp = fmt.Errorf("%w: used up for today", ErrUnavailable)
	// ErrMonthUsedUp is the month's money spent.
	ErrMonthUsedUp = fmt.Errorf("%w: used up for this month", ErrUnavailable)
)

// budget is one limit a question counts against.
type budget struct {
	limiter *ratelimit.Limiter
	key     string
	full    error
	// kept counts stay when the question goes unanswered for free.
	kept bool
}

type taking struct {
	budget
	result ratelimit.Result
}

// budgets lists what one question spends, the narrowest first.
func (b *Bot) budgets(userID string, orgIDs []string, now time.Time) (list []budget, total, month int) {
	day := now.Format(time.DateOnly)
	list = []budget{
		{limiter: b.minute, key: userID, full: ErrBusy, kept: true},
		{limiter: b.users, key: userID + "|" + day, full: ErrDailyLimit},
	}
	for _, orgID := range orgIDs {
		list = append(list, budget{limiter: b.orgs, key: orgID + "|" + day, full: ErrOrgLimit})
	}
	list = append(list,
		budget{limiter: b.total, key: day, full: ErrDayUsedUp},
		budget{limiter: b.month, key: now.Format(monthLayout), full: ErrMonthUsedUp})
	return list, len(list) - 2, len(list) - 1
}

// reserve counts the question against every budget it spends, and returns how to
// give it back.
func (b *Bot) reserve(ctx context.Context, userID string) (func(), error) {
	orgIDs, err := b.orgsOf(ctx, userID)
	if err != nil {
		log.Printf("help bot: find a user's organisations: %v", err)
		return nil, ErrUnavailable
	}
	now := b.now().UTC()
	list, total, month := b.budgets(userID, orgIDs, now)
	var taken []taking
	release := func() {
		for _, t := range taken {
			if !t.kept {
				refund(ctx, t.limiter, t.key, t.result)
			}
		}
	}
	for i, next := range list {
		res, err := take(ctx, next.limiter, next.key, next.full)
		if err != nil {
			release()
			b.tellWhenUsedUp(ctx, i == total, i == month, res, now)
			return nil, err
		}
		taken = append(taken, taking{budget: next, result: res})
		b.tellWhenUsedUp(ctx, i == total, i == month, res, now)
	}
	return release, nil
}

// tellWhenUsedUp warns the operator from the count a take returned.
func (b *Bot) tellWhenUsedUp(ctx context.Context, isTotal, isMonth bool, res ratelimit.Result, now time.Time) {
	// An unread count says nothing about how full a budget is.
	if res.Hits == 0 && !res.Allowed {
		return
	}
	full := func(limit int) bool { return !res.Allowed || res.Hits >= limit }
	switch {
	case isTotal && full(b.totalLimit):
		b.tellOnce(ctx, "day|"+now.Format(time.DateOnly), "the help assistant's questions for today are used up; it answers again after 00:00 UTC")
	case isMonth && full(b.monthLimit):
		b.tellOnce(ctx, "month|"+now.Format(monthLayout), "the help assistant's money is used up for this month")
	case isMonth && res.Hits*100 >= b.monthLimit*warnAtPercent:
		b.tellOnce(ctx, "warn|"+now.Format(monthLayout), "the help assistant has used 80% of this month's money")
	}
}

// tellOnce alerts for one subject once, whichever replica sees it first.
func (b *Bot) tellOnce(ctx context.Context, subject, message string) {
	first, err := b.alerts.Allow(ctx, subject)
	if err != nil {
		log.Printf("help bot: record an alert: %v", err)
		return
	}
	if !first {
		return
	}
	log.Printf("WARN: help bot: %s", message)
	if b.alert != nil {
		b.alert(ctx, message)
	}
}

func take(ctx context.Context, limiter *ratelimit.Limiter, key string, full error) (ratelimit.Result, error) {
	res, err := limiter.Take(ctx, key)
	if err != nil {
		log.Printf("help bot: count a question: %v", err)
		return ratelimit.Result{}, ErrUnavailable
	}
	if !res.Allowed {
		return res, full
	}
	return res, nil
}

// refund that fails leaves the question counted, which only makes the limit stricter.
func refund(ctx context.Context, limiter *ratelimit.Limiter, key string, taken ratelimit.Result) {
	if err := limiter.Refund(ctx, key, taken); err != nil {
		log.Printf("help bot: give a question back: %v", err)
	}
}
