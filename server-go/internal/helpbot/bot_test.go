package helpbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

const (
	testKey      = "test-key-not-real"
	testQuestion = "How do I restore a backup of my project?"
	answerText   = "Open the backups page and choose Restore."
	alice        = "user-alice"
	bob          = "user-bob"
	carol        = "user-carol"
)

// fakeAPI stands in for the model provider and records every request it gets.
type fakeAPI struct {
	mu     sync.Mutex
	bodies []string
	keys   []string
	leaked []string
	status int
	body   string
	delay  time.Duration
}

func modelReply(t *testing.T, stopReason, text string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": Model,
		"content":     []map[string]any{{"type": "text", "text": text}},
		"stop_reason": stopReason,
		"usage":       map[string]any{"input_tokens": 4000, "output_tokens": 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func goodReply(t *testing.T) string {
	return modelReply(t, "end_turn", `{"answered":true,"answer":"`+answerText+`","sources":[1,1,99,0]}`)
}

func newFake(t *testing.T) (*fakeAPI, string) {
	t.Helper()
	f := &fakeAPI{status: http.StatusOK, body: goodReply(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.bodies = append(f.bodies, string(raw))
		f.keys = append(f.keys, r.Header.Get("Authorization"))
		f.leaked = append(f.leaked, r.Header.Get("X-Leak"))
		status, body, delay := f.status, f.body, f.delay
		f.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

func (f *fakeAPI) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

func (f *fakeAPI) answer(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

func testConfig(url string) Config {
	return Config{APIKey: testKey, BaseURL: url, MonthlyUSD: 20, PerUserPerDay: 20, Docs: fixture, MinSections: 1, PerMinute: 1000, PerOrgPerDay: 1000}
}

// newBot widens the day's total, so a test of one other limit is not stopped by it.
func newBot(t *testing.T, cfg Config, counter ratelimit.Counter) *Bot {
	t.Helper()
	bot := realBot(t, cfg, counter)
	bot.total = ratelimit.NewLimiter(counter, "help-bot-total", 1_000_000, dayWindow)
	bot.totalLimit = 1_000_000
	return bot
}

func realBot(t *testing.T, cfg Config, counter ratelimit.Counter) *Bot {
	t.Helper()
	bot, err := New(cfg, counter)
	if err != nil {
		t.Fatal(err)
	}
	if err := bot.RefreshDocs(context.Background()); err != nil {
		t.Fatal(err)
	}
	return bot
}

func ask(bot *Bot, user string) error {
	_, err := bot.Ask(context.Background(), user, testQuestion)
	return err
}

func wantErr(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAskAnswersFromTheDocsWithLinks(t *testing.T) {
	api, url := newFake(t)
	got, err := newBot(t, testConfig(url), ratelimit.NewMemory()).Ask(context.Background(), alice, testQuestion)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Answered || got.Text != answerText {
		t.Fatalf("answer = %+v", got)
	}
	if len(got.Sources) != 1 || !strings.HasPrefix(got.Sources[0].URL, "https://excalibase.io/docs/") || got.Sources[0].Title == "" {
		t.Fatalf("one deduplicated in-range source wanted, got %+v", got.Sources)
	}
	if api.keys[0] != "Bearer "+testKey {
		t.Fatalf("key sent = %q", api.keys[0])
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(api.bodies[0]), &sent); err != nil {
		t.Fatal(err)
	}
	if sent["model"] != Model {
		t.Fatalf("model = %v", sent["model"])
	}
	if _, has := sent["tools"]; has {
		t.Fatal("the bot must have no tools")
	}
	if !strings.Contains(api.bodies[0], testQuestion) || !strings.Contains(api.bodies[0], `documents\":[{\"n\":1,`) {
		t.Fatal("the request must carry the question and the docs sections")
	}
}

func TestAskSaysWhenItDoesNotKnow(t *testing.T) {
	api, url := newFake(t)
	api.answer(http.StatusOK, modelReply(t, "end_turn", `{"answered":false,"answer":"made up","sources":[1]}`))
	got, err := newBot(t, testConfig(url), ratelimit.NewMemory()).Ask(context.Background(), alice, testQuestion)
	if err != nil {
		t.Fatal(err)
	}
	if got.Answered || got.Text != "" || len(got.Sources) != 0 {
		t.Fatalf("an unknown answer carries no text and no links: %+v", got)
	}
}

func TestAskWithNothingInTheDocsSpendsNothing(t *testing.T) {
	api, url := newFake(t)
	cfg := testConfig(url)
	cfg.PerUserPerDay = 1
	bot := newBot(t, cfg, ratelimit.NewMemory())
	got, err := bot.Ask(context.Background(), alice, "zzqqxx vvkkjj")
	if err != nil || got.Answered || api.calls() != 0 {
		t.Fatalf("got %+v, %v, %d calls", got, err, api.calls())
	}
	wantErr(t, ask(bot, alice), nil)
}

func TestAskRefusesEmptyAndLongQuestions(t *testing.T) {
	api, url := newFake(t)
	bot := newBot(t, testConfig(url), ratelimit.NewMemory())
	for _, question := range []string{"", "  \n ", strings.Repeat("é", MaxQuestionRunes+1)} {
		_, err := bot.Ask(context.Background(), alice, question)
		wantErr(t, err, ErrBadQuestion)
	}
	if api.calls() != 0 {
		t.Fatal("a refused question must not reach the provider")
	}
}

func TestDailyLimitIsPerUserAndPerDay(t *testing.T) {
	api, url := newFake(t)
	cfg := testConfig(url)
	cfg.PerUserPerDay = 2
	counter := ratelimit.NewMemory()
	bot := newBot(t, cfg, counter)
	day := time.Date(2030, 3, 1, 23, 0, 0, 0, time.UTC)
	bot.now = func() time.Time { return day }
	replica := newBot(t, cfg, counter)
	replica.now = bot.now

	wantErr(t, ask(bot, alice), nil)
	wantErr(t, ask(replica, alice), nil)
	wantErr(t, ask(bot, alice), ErrDailyLimit)
	wantErr(t, ask(replica, alice), ErrDailyLimit)
	if api.calls() != 2 {
		t.Fatalf("calls = %d", api.calls())
	}
	wantErr(t, ask(bot, bob), nil)
	day = day.Add(2 * time.Hour)
	wantErr(t, ask(bot, alice), nil)
}

func TestMonthlyCapHoldsAcrossCopies(t *testing.T) {
	api, url := newFake(t)
	cfg := testConfig(url)
	cfg.MonthlyUSD = 2.5 * worstCaseUSD()
	counter := ratelimit.NewMemory()
	bot := newBot(t, cfg, counter)
	month := time.Date(2030, 3, 31, 12, 0, 0, 0, time.UTC)
	bot.now = func() time.Time { return month }
	replica := newBot(t, cfg, counter)
	replica.now = bot.now

	wantErr(t, ask(bot, alice), nil)
	wantErr(t, ask(replica, bob), nil)
	wantErr(t, ask(bot, carol), ErrUnavailable)
	wantErr(t, ask(replica, "user-dan"), ErrUnavailable)
	if api.calls() != 2 {
		t.Fatalf("calls = %d", api.calls())
	}
	month = month.Add(24 * time.Hour)
	wantErr(t, ask(bot, carol), nil)
}

func TestARefusedMonthDoesNotEatTheUsersDay(t *testing.T) {
	_, url := newFake(t)
	cfg := testConfig(url)
	cfg.PerUserPerDay = 1
	cfg.MonthlyUSD = 1.5 * worstCaseUSD()
	bot := newBot(t, cfg, ratelimit.NewMemory())
	wantErr(t, ask(bot, bob), nil)
	wantErr(t, ask(bot, alice), ErrUnavailable)
	wantErr(t, ask(bot, alice), ErrUnavailable)
}

// A request the provider refused was not billed, so neither budget keeps it.
func TestProviderRefusalIsUnavailableAndRefunded(t *testing.T) {
	refusals := map[string]struct {
		status int
		body   string
	}{
		"credit used up": {http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`},
		"billing":        {http.StatusPaymentRequired, `{"type":"error","error":{"type":"billing_error","message":"billing"}}`},
		"rate limited":   {http.StatusTooManyRequests, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`},
		"server error":   {http.StatusInternalServerError, `{"type":"error","error":{"type":"api_error","message":"oops"}}`},
	}
	for name, refusal := range refusals {
		t.Run(name, func(t *testing.T) {
			api, url := newFake(t)
			cfg := testConfig(url)
			cfg.PerUserPerDay = 1
			cfg.MonthlyUSD = 1.5 * worstCaseUSD()
			bot := newBot(t, cfg, ratelimit.NewPrefiltered(ratelimit.NewMemory()))
			api.answer(refusal.status, refusal.body)
			wantErr(t, ask(bot, alice), ErrUnavailable)
			if api.calls() != 1 {
				t.Fatalf("one reservation is one request, got %d", api.calls())
			}
			api.answer(http.StatusOK, goodReply(t))
			wantErr(t, ask(bot, alice), nil)
		})
	}
}

// A request that got no response may still be billed, so the money stays reserved.
func TestLostResponseKeepsTheMoneyReserved(t *testing.T) {
	api, url := newFake(t)
	cfg := testConfig(url)
	cfg.PerUserPerDay = 1
	cfg.MonthlyUSD = 1.5 * worstCaseUSD()
	bot := newBot(t, cfg, ratelimit.NewMemory())
	bot.timeout = 50 * time.Millisecond
	api.delay = time.Second
	wantErr(t, ask(bot, alice), ErrUnavailable)
	api.mu.Lock()
	api.delay = 0
	api.mu.Unlock()
	wantErr(t, ask(bot, alice), ErrDailyLimit)
	wantErr(t, ask(bot, bob), ErrUnavailable)
}

// A caller who leaves does not cut the request off, so it is counted from what the provider really did.
func TestACallerWhoLeavesDoesNotCutTheRequestOff(t *testing.T) {
	api, url := newFake(t)
	cfg := testConfig(url)
	cfg.PerUserPerDay = 1
	bot := newBot(t, cfg, ratelimit.NewMemory())
	api.answer(http.StatusInternalServerError, `{"type":"error","error":{"type":"api_error","message":"oops"}}`)
	api.delay = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, _ = bot.Ask(ctx, alice, testQuestion)
	// The provider's refusal still arrives and is given back; leaving earlier would have kept it.
	api.answer(http.StatusOK, goodReply(t))
	wantErr(t, ask(bot, alice), nil)
	wantErr(t, ask(bot, alice), ErrDailyLimit)
}

// An answer the provider billed but Studio cannot show keeps its reservation.
func TestUnusableReplyIsUnavailableAndStaysCounted(t *testing.T) {
	replies := map[string]string{
		"refusal":     modelReply(t, "refusal", ""),
		"cut off":     modelReply(t, "max_tokens", `{"answered":true,"answer":"half`),
		"not json":    modelReply(t, "end_turn", "plain words"),
		"empty":       modelReply(t, "end_turn", `{"answered":true,"answer":"  ","sources":[]}`),
		"bad stopped": modelReply(t, "max_tokens", `{"answered":true,"answer":"x","sources":[]}`),
	}
	for name, reply := range replies {
		t.Run(name, func(t *testing.T) {
			api, url := newFake(t)
			cfg := testConfig(url)
			cfg.MonthlyUSD = 1.5 * worstCaseUSD()
			bot := newBot(t, cfg, ratelimit.NewMemory())
			api.answer(http.StatusOK, reply)
			wantErr(t, ask(bot, alice), ErrUnavailable)
			api.answer(http.StatusOK, goodReply(t))
			wantErr(t, ask(bot, alice), ErrUnavailable)
			if api.calls() != 1 {
				t.Fatalf("calls = %d", api.calls())
			}
		})
	}
}

type brokenCounter struct{ ratelimit.Counter }

func (c brokenCounter) Peek(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	return c.Take(ctx, key, limit, window)
}

func (brokenCounter) Take(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("platform database down")
}

func TestUncountableQuestionIsNotSent(t *testing.T) {
	api, url := newFake(t)
	wantErr(t, ask(newBot(t, testConfig(url), brokenCounter{}), alice), ErrUnavailable)
	if api.calls() != 0 {
		t.Fatal("a question that cannot be counted must not be paid for")
	}
}

// The monthly cap prices a request by its size, so the last sections give way to
// keep it inside, however the text escapes on the wire.
func TestRequestStaysWithinThePricedSize(t *testing.T) {
	quoted := Section{Title: "T", URL: docsURL + "/t/", Text: strings.Repeat("\"\n", maxRequestBytes/40)}
	params, sent, err := buildRequest(strings.Repeat("<", MaxQuestionRunes), []Section{quoted, quoted, quoted, quoted})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) > maxRequestBytes || len(sent) == 0 || len(sent) == 4 {
		t.Fatalf("request is %d bytes with %d sections, priced for %d", len(wire), len(sent), maxRequestBytes)
	}
	if _, _, err := buildRequest(strings.Repeat("x", maxRequestBytes), nil); err == nil {
		t.Fatal("a request that cannot fit must be refused")
	}
}

func TestQuestionsAndAnswersStayOutOfTheLogs(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(io.Discard) })
	api, url := newFake(t)
	bot := newBot(t, testConfig(url), ratelimit.NewMemory())
	wantErr(t, ask(bot, alice), nil)
	api.answer(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"bad input: `+testQuestion+`"}}`)
	wantErr(t, ask(bot, alice), ErrUnavailable)
	got := logs.String()
	if !strings.Contains(got, "cost_usd=") || !strings.Contains(got, "status=400") {
		t.Fatalf("cost and refusal status must be logged, got %q", got)
	}
	for _, secret := range []string{testQuestion, answerText, testKey, "restore"} {
		if strings.Contains(got, secret) {
			t.Fatalf("logs carry %q: %s", secret, got)
		}
	}
}

// Only the bot's own setting reaches the provider: the SDK's environment is ignored.
func TestProviderEnvironmentIsIgnored(t *testing.T) {
	other, otherURL := newFake(t)
	t.Setenv("ANTHROPIC_BASE_URL", otherURL)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "someone-elses-token")
	t.Setenv("ANTHROPIC_API_KEY", "someone-elses-key")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Leak: yes")
	api, url := newFake(t)
	wantErr(t, ask(newBot(t, testConfig(url), ratelimit.NewMemory()), alice), nil)
	if other.calls() != 0 || api.keys[0] != "Bearer "+testKey || api.leaked[0] != "" {
		t.Fatalf("environment leaked into the client: %d calls, key %q, header %q", other.calls(), api.keys[0], api.leaked[0])
	}
}

func TestNewIsOffWithoutAKeyAndRefusesBadLimits(t *testing.T) {
	bot, err := New(Config{MonthlyUSD: 20, PerUserPerDay: 20}, ratelimit.NewMemory())
	if bot != nil || err != nil {
		t.Fatalf("no key means no bot, got %v %v", bot, err)
	}
	for _, cfg := range []Config{
		{APIKey: testKey, MonthlyUSD: 0, PerUserPerDay: 20, Docs: fixture},
		{APIKey: testKey, MonthlyUSD: 20, PerUserPerDay: 0, Docs: fixture},
	} {
		if _, err := New(cfg, ratelimit.NewMemory()); err == nil {
			t.Fatalf("%+v must be refused", cfg)
		}
	}
}
