// Package helpbot answers Studio users' questions from the published docs. It sends
// the question and a few docs sections to an AI provider, never anything about a
// project or account, gives the model no tools, and does not store or log questions.
package helpbot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

const (
	docsURL = "https://excalibase.io/docs"

	// MaxQuestionRunes is the longest question taken.
	MaxQuestionRunes = 1000

	requestTimeout = 30 * time.Second
)

var (
	// ErrBadQuestion is an empty or over-long question.
	ErrBadQuestion = errors.New("helpbot: the question is empty or too long")
	// ErrDailyLimit is a user who has asked their questions for today.
	ErrDailyLimit = errors.New("helpbot: daily question limit reached")
	// ErrUnavailable is every other reason no answer can be given now: the month's money
	// is spent, the provider refused or did not answer, or the count cannot be read.
	ErrUnavailable = errors.New("helpbot: not available now")
	// ErrNoDocs is a bot that has not managed to read the docs yet.
	ErrNoDocs = errors.New("helpbot: no copy of the docs yet")
)

// Config is the bot's settings. It is off while APIKey is empty.
type Config struct {
	APIKey string
	// BaseURL is the provider's address; empty means its public one.
	BaseURL string
	// MonthlyUSD is the most the bot may spend in one calendar month.
	MonthlyUSD float64
	// PerUserPerDay is how many questions one user may ask in one UTC day.
	PerUserPerDay int
	// PerOrgPerDay is how many questions an organisation's members may ask between
	// them in one UTC day; zero means the default.
	PerOrgPerDay int
	// PerMinute bounds how fast one user asks; zero means the default.
	PerMinute int
	// Orgs names the organisations a user belongs to; nil means none.
	Orgs func(ctx context.Context, userID string) ([]string, error)
	// Alert tells the operator that a budget is nearly or fully spent. It must not block.
	Alert func(ctx context.Context, message string)
	// Docs reads the published docs; the bot answers from its last good copy.
	Docs DocsSource
	// MinSections is the fewest a copy may have; zero means the default.
	MinSections int
}

// Source is a docs page an answer came from.
type Source struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Answer is what the user gets. Answered is false when the docs do not say.
type Answer struct {
	Answered bool     `json:"answered"`
	Text     string   `json:"answer"`
	Sources  []Source `json:"sources"`
}

// Bot answers questions. Every copy of the server spends the same two budgets.
type Bot struct {
	docs        atomic.Pointer[index]
	source      DocsSource
	minSections int
	wait        func(context.Context, time.Duration) bool
	client      anthropic.Client
	users       *ratelimit.Limiter
	month       *ratelimit.Limiter
	minute      *ratelimit.Limiter
	orgs        *ratelimit.Limiter
	total       *ratelimit.Limiter
	alerts      *ratelimit.Limiter
	orgsOf      func(context.Context, string) ([]string, error)
	alert       func(context.Context, string)
	totalLimit  int
	monthLimit  int
	now         func() time.Time
	timeout     time.Duration
}

// New returns nil, with no error, when no API key is set.
func New(cfg Config, counter ratelimit.Counter) (*Bot, error) {
	if cfg.APIKey == "" {
		return nil, nil
	}
	if cfg.PerUserPerDay < 1 {
		return nil, fmt.Errorf("helpbot: questions per day must be at least 1, got %d", cfg.PerUserPerDay)
	}
	// Each question reserves its worst-case price, so the month's money buys this many.
	questions := math.Floor(cfg.MonthlyUSD / worstCaseUSD())
	if !(questions >= 1 && questions <= math.MaxInt32) {
		return nil, fmt.Errorf("helpbot: the monthly cap of %v USD must buy at least one question", cfg.MonthlyUSD)
	}
	if cfg.Docs == nil {
		return nil, errors.New("helpbot: no docs source")
	}
	orgsOf := cfg.Orgs
	if orgsOf == nil {
		orgsOf = func(context.Context, string) ([]string, error) { return nil, nil }
	}
	total := max(1, int(questions)/dayShare)
	return &Bot{
		minute:      ratelimit.NewLimiter(counter, "help-bot-minute", cmp.Or(cfg.PerMinute, defaultPerMinute), minuteWindow),
		orgs:        ratelimit.NewLimiter(counter, "help-bot-org", cmp.Or(cfg.PerOrgPerDay, defaultPerOrgPerDay), dayWindow),
		total:       ratelimit.NewLimiter(counter, "help-bot-total", total, dayWindow),
		alerts:      ratelimit.NewLimiter(counter, "help-bot-alert", 1, monthWindow),
		orgsOf:      orgsOf,
		alert:       cfg.Alert,
		totalLimit:  total,
		monthLimit:  int(questions),
		source:      cfg.Docs,
		minSections: cmp.Or(cfg.MinSections, minSections),
		wait:        waitFor,
		client:      newClient(cfg.APIKey, cfg.BaseURL),
		users:       ratelimit.NewLimiter(counter, "help-bot-user", cfg.PerUserPerDay, dayWindow),
		month:       ratelimit.NewLimiter(counter, "help-bot-month", int(questions), monthWindow),
		now:         time.Now,
		timeout:     requestTimeout,
	}, nil
}

func cleanQuestion(question string) (string, error) {
	question = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return ' '
		}
		return r
	}, question))
	if question == "" || utf8.RuneCountInString(question) > MaxQuestionRunes {
		return "", ErrBadQuestion
	}
	return question, nil
}

// Ask answers one question for one user.
func (b *Bot) Ask(ctx context.Context, userID, question string) (Answer, error) {
	question, err := cleanQuestion(question)
	if err != nil {
		return Answer{}, err
	}
	docs := b.docs.Load()
	if docs == nil {
		return Answer{}, ErrNoDocs
	}
	sections := search(docs, question)
	if len(sections) == 0 {
		return Answer{Sources: []Source{}}, nil
	}
	params, sent, err := buildRequest(question, sections)
	if err != nil {
		log.Printf("help bot: %v", err)
		return Answer{}, ErrUnavailable
	}
	// From here the provider may bill whether or not the caller waits, so the count and
	// the request run to their end even when the caller leaves.
	ctx = context.WithoutCancel(ctx)
	release, err := b.reserve(ctx, userID)
	if err != nil {
		return Answer{}, err
	}
	out, billed, err := b.complete(ctx, params)
	if !billed {
		release()
	}
	if errors.Is(err, errNoCredit) {
		b.tellOnce(ctx, "credit|"+b.now().UTC().Format(time.DateOnly), "the provider refused the help assistant: the account's credit is used up")
	}
	if err != nil {
		return Answer{}, err
	}
	return toAnswer(out, sent), nil
}

// toAnswer takes links only from the sections that were sent, never from the model's text.
func toAnswer(out reply, sent []Section) Answer {
	answer := Answer{Sources: []Source{}}
	if !out.Answered {
		return answer
	}
	answer.Answered, answer.Text = true, strings.TrimSpace(out.Answer)
	seen := map[string]bool{}
	for _, number := range out.Sources {
		if number < 1 || number > len(sent) || seen[sent[number-1].URL] {
			continue
		}
		s := sent[number-1]
		seen[s.URL] = true
		answer.Sources = append(answer.Sources, Source{Title: s.Title, URL: s.URL})
	}
	return answer
}
