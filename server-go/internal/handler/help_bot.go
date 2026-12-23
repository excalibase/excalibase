package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/helpbot"
)

// maxHelpBody holds the longest question in any alphabet, escaped as JSON.
const maxHelpBody = 8 << 10

// HelpAsker answers one user's question from the published docs.
type HelpAsker interface {
	Ask(ctx context.Context, userID, question string) (helpbot.Answer, error)
}

// HelpBotHandler serves Studio's help assistant.
type HelpBotHandler struct{ bot HelpAsker }

// NewHelpBotHandler serves bot's answers.
func NewHelpBotHandler(bot HelpAsker) *HelpBotHandler { return &HelpBotHandler{bot: bot} }

// nextMonth is when the month's budget starts again.
func nextMonth(now time.Time) time.Time {
	now = now.UTC()
	return time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// Ask answers POST /api/help/ask. The question is neither stored nor logged.
func (h *HelpBotHandler) Ask(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		http.Error(w, "sign in to use the help assistant", http.StatusUnauthorized)
		return
	}
	var body struct {
		Question string `json:"question"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHelpBody)).Decode(&body); err != nil {
		http.Error(w, `send {"question": "..."}`, http.StatusBadRequest)
		return
	}
	answer, err := h.bot.Ask(r.Context(), user.ID, body.Question)
	switch {
	case err == nil:
		writeJSON(w, answer)
	case errors.Is(err, helpbot.ErrBadQuestion):
		http.Error(w, "write a question of up to 1000 characters", http.StatusBadRequest)
	case errors.Is(err, helpbot.ErrBusy):
		http.Error(w, "too many questions at once; try again in a minute", http.StatusTooManyRequests)
	case errors.Is(err, helpbot.ErrOrgLimit):
		http.Error(w, "your organization has reached today's question limit; it works again after 00:00 UTC", http.StatusTooManyRequests)
	case errors.Is(err, helpbot.ErrDailyLimit):
		http.Error(w, "you have reached today's question limit; it works again after 00:00 UTC", http.StatusTooManyRequests)
	case errors.Is(err, helpbot.ErrDayUsedUp):
		http.Error(w, "the help assistant has answered all it can today; it works again after 00:00 UTC", http.StatusServiceUnavailable)
	case errors.Is(err, helpbot.ErrMonthUsedUp):
		next := nextMonth(time.Now())
		http.Error(w, "the help assistant has answered all it can this month; it works again on "+next.Format("2 January"), http.StatusServiceUnavailable)
	case errors.Is(err, helpbot.ErrNoDocs):
		http.Error(w, "the help assistant is not available: it cannot read the docs right now; read them at https://excalibase.io/docs/", http.StatusServiceUnavailable)
	default:
		http.Error(w, "the help assistant is not available now", http.StatusServiceUnavailable)
	}
}
