package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/helpbot"
)

const anyHelpQuestion = `{"question":"q"}`

type stubHelpBot struct {
	answer   helpbot.Answer
	err      error
	user     string
	question string
}

func (s *stubHelpBot) Ask(_ context.Context, userID, question string) (helpbot.Answer, error) {
	s.user, s.question = userID, question
	return s.answer, s.err
}

func askHelp(t *testing.T, bot *stubHelpBot, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/help/ask", strings.NewReader(body))
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "user-1"}))
	w := httptest.NewRecorder()
	NewHelpBotHandler(bot).Ask(w, req)
	return w
}

func TestHelpBotAsksAsTheSignedInUser(t *testing.T) {
	bot := &stubHelpBot{answer: helpbot.Answer{Answered: true, Text: "Yes.", Sources: []helpbot.Source{{Title: "Auth", URL: "https://excalibase.io/docs/auth/"}}}}
	w := askHelp(t, bot, `{"question":"How?","userId":"someone-else"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var got helpbot.Answer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if bot.user != "user-1" || bot.question != "How?" || !got.Answered || got.Text != "Yes." || len(got.Sources) != 1 {
		t.Fatalf("user %q question %q answer %+v", bot.user, bot.question, got)
	}
}

func TestHelpBotErrors(t *testing.T) {
	cases := []struct {
		name, body string
		err        error
		status     int
		says       string
	}{
		{"not json", `{`, nil, http.StatusBadRequest, "question"},
		{"too big", `{"question":"` + strings.Repeat("x", 20000) + `"}`, nil, http.StatusBadRequest, "question"},
		{"bad question", `{"question":""}`, helpbot.ErrBadQuestion, http.StatusBadRequest, "1000 characters"},
		{"daily limit", anyHelpQuestion, helpbot.ErrDailyLimit, http.StatusTooManyRequests, "after 00:00 UTC"},
		{"too fast", anyHelpQuestion, helpbot.ErrBusy, http.StatusTooManyRequests, "in a minute"},
		{"organization limit", anyHelpQuestion, helpbot.ErrOrgLimit, http.StatusTooManyRequests, "your organization"},
		{"day used up", anyHelpQuestion, helpbot.ErrDayUsedUp, http.StatusServiceUnavailable, "after 00:00 UTC"},
		{"month used up", anyHelpQuestion, helpbot.ErrMonthUsedUp, http.StatusServiceUnavailable, "again on 1 "},
		{"unavailable", anyHelpQuestion, helpbot.ErrUnavailable, http.StatusServiceUnavailable, "not available now"},
		{"no docs yet", anyHelpQuestion, helpbot.ErrNoDocs, http.StatusServiceUnavailable, "https://excalibase.io/docs/"},
		{"anything else", anyHelpQuestion, errors.New("pq: secret internals"), http.StatusServiceUnavailable, "not available now"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := askHelp(t, &stubHelpBot{err: tc.err}, tc.body)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.says) {
				t.Fatalf("got %d %s", w.Code, w.Body)
			}
			if strings.Contains(w.Body.String(), "internals") {
				t.Fatal("internal error text reached the caller")
			}
		})
	}
}

func TestHelpBotNeedsAUser(t *testing.T) {
	bot := &stubHelpBot{}
	w := httptest.NewRecorder()
	NewHelpBotHandler(bot).Ask(w, httptest.NewRequest(http.MethodPost, "/api/help/ask", strings.NewReader(anyHelpQuestion)))
	if w.Code != http.StatusUnauthorized || bot.question != "" {
		t.Fatalf("got %d, asked %q", w.Code, bot.question)
	}
}

func TestNextMonthStartsOnItsFirstDay(t *testing.T) {
	got := nextMonth(time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC))
	if !got.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %v", got)
	}
}
