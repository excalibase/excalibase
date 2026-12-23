package helpbot

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

func memberships(orgs map[string][]string) func(context.Context, string) ([]string, error) {
	return func(_ context.Context, userID string) ([]string, error) { return orgs[userID], nil }
}

func TestAnOrganisationSharesOneDailyBudget(t *testing.T) {
	_, url := newFake(t)
	cfg := testConfig(url)
	cfg.PerOrgPerDay = 2
	cfg.Orgs = memberships(map[string][]string{alice: {"acme"}, bob: {"acme"}, carol: {"other", "acme"}})
	bot := newBot(t, cfg, ratelimit.NewMemory())
	wantErr(t, ask(bot, alice), nil)
	wantErr(t, ask(bot, bob), nil)
	wantErr(t, ask(bot, alice), ErrOrgLimit)
	wantErr(t, ask(bot, carol), ErrOrgLimit)
	// Someone in no organisation has only their own limit.
	for range 3 {
		wantErr(t, ask(bot, "user-alone"), nil)
	}
}

func TestAnUnknownMembershipIsRefused(t *testing.T) {
	fake, url := newFake(t)
	cfg := testConfig(url)
	cfg.Orgs = func(context.Context, string) ([]string, error) { return nil, errors.New("store down") }
	wantErr(t, ask(newBot(t, cfg, ratelimit.NewMemory()), alice), ErrUnavailable)
	if len(fake.bodies) != 0 {
		t.Fatal("a question was sent without knowing whose budget it spends")
	}
}

func TestOnePersonAsksAtMostFiveQuestionsAMinute(t *testing.T) {
	_, url := newFake(t)
	cfg := testConfig(url)
	cfg.PerMinute = 0 // the default
	bot := newBot(t, cfg, ratelimit.NewMemory())
	for range 5 {
		wantErr(t, ask(bot, alice), nil)
	}
	wantErr(t, ask(bot, alice), ErrBusy)
	wantErr(t, ask(bot, bob), nil)
}

// A flood costs one day, not the month: a day takes a tenth of the month's questions.
func TestADayTakesAtMostATenthOfTheMonth(t *testing.T) {
	_, url := newFake(t)
	cfg := testConfig(url)
	cfg.MonthlyUSD = 30.5 * worstCaseUSD()
	bot := realBot(t, cfg, ratelimit.NewMemory())
	day := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bot.now = func() time.Time { return day }
	for i := range 3 {
		wantErr(t, ask(bot, "user-"+strconv.Itoa(i)), nil)
	}
	wantErr(t, ask(bot, carol), ErrDayUsedUp)
	wantErr(t, ask(bot, carol), ErrUnavailable)
	day = day.AddDate(0, 0, 1)
	wantErr(t, ask(bot, carol), nil)
}

// The operator hears once, from whichever replica, at 80% of the month and when a
// day or the month is used up.
func TestTheOperatorIsToldOnceAboutEachLimit(t *testing.T) {
	_, url := newFake(t)
	cfg := testConfig(url)
	cfg.MonthlyUSD = 10.5 * worstCaseUSD()
	var told []string
	cfg.Alert = func(_ context.Context, message string) { told = append(told, message) }
	counter := ratelimit.NewMemory()
	bot, replica := newBot(t, cfg, counter), newBot(t, cfg, counter)
	for i := range 10 {
		wantErr(t, ask(bot, "user-"+strconv.Itoa(i)), nil)
		if want := map[bool]int{true: 1}[i >= 7] + map[bool]int{true: 1}[i >= 9]; len(told) != want {
			t.Fatalf("after %d questions: %d alerts %v", i+1, len(told), told)
		}
	}
	wantErr(t, ask(replica, carol), ErrMonthUsedUp)
	wantErr(t, ask(bot, carol), ErrMonthUsedUp)
	if len(told) != 2 || !strings.Contains(told[0], "80%") || !strings.Contains(told[1], "used up for this month") {
		t.Fatalf("alerts %v", told)
	}
}

func TestTheOperatorIsToldWhenADayIsUsedUp(t *testing.T) {
	_, url := newFake(t)
	cfg := testConfig(url)
	cfg.MonthlyUSD = 20.5 * worstCaseUSD()
	var told []string
	cfg.Alert = func(_ context.Context, message string) { told = append(told, message) }
	bot := realBot(t, cfg, ratelimit.NewMemory())
	for _, user := range []string{alice, bob, carol, "user-dan"} {
		_ = ask(bot, user)
	}
	if len(told) != 1 || !strings.Contains(told[0], "today") {
		t.Fatalf("alerts %v", told)
	}
}

func TestTheOperatorIsToldWhenTheCreditIsUsedUp(t *testing.T) {
	fake, url := newFake(t)
	fake.status, fake.body = 400, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low"}}`
	cfg := testConfig(url)
	var told []string
	cfg.Alert = func(_ context.Context, message string) { told = append(told, message) }
	bot := newBot(t, cfg, ratelimit.NewMemory())
	wantErr(t, ask(bot, alice), ErrUnavailable)
	wantErr(t, ask(bot, alice), ErrUnavailable)
	if len(told) != 1 || !strings.Contains(told[0], "credit") {
		t.Fatalf("alerts %v", told)
	}
}

// A question the provider did not take is given back to the day, but it still
// counts to the minute: a failing provider is not asked faster.
func TestAFailingProviderIsNotAskedFasterThanThat(t *testing.T) {
	fake, url := newFake(t)
	fake.status, fake.body = 500, `{"type":"error"}`
	cfg := testConfig(url)
	cfg.PerMinute = 2
	bot := newBot(t, cfg, ratelimit.NewMemory())
	wantErr(t, ask(bot, alice), ErrUnavailable)
	wantErr(t, ask(bot, alice), ErrUnavailable)
	wantErr(t, ask(bot, alice), ErrBusy)
	if len(fake.bodies) != 2 {
		t.Fatalf("%d requests", len(fake.bodies))
	}
}
