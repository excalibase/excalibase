package schema

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

var statementTimeoutPG = &pq.Error{Code: "57014", Message: "canceling statement due to statement timeout"}

func TestStatementTimeoutMessageNamesTheLimitAndWhatToDo(t *testing.T) {
	for limit, want := range map[time.Duration]string{
		5 * time.Minute:         "5 minutes",
		time.Minute:             "1 minute",
		15 * time.Second:        "15 seconds",
		time.Second:             "1 second",
		1500 * time.Millisecond: "1.5 seconds",
		90 * time.Second:        "90 seconds",
	} {
		got := AsStatementTimeout(statementTimeoutPG, limit).Error()
		wantText := "This statement ran longer than " + want + " and was stopped. Split it into smaller steps or run it from your own SQL client."
		if got != wantText {
			t.Errorf("limit %s: got %q, want %q", limit, got, wantText)
		}
	}
}

func TestStatementTimeoutWithoutAKnownLimitStillSaysWhatToDo(t *testing.T) {
	got := AsStatementTimeout(statementTimeoutPG, 0).Error()
	if got != "This statement ran longer than the time limit and was stopped. Split it into smaller steps or run it from your own SQL client." {
		t.Errorf("got %q", got)
	}
}

func TestStatementTimeoutOnlyWrapsAStatementTimeout(t *testing.T) {
	for name, err := range map[string]error{
		"user cancel":  &pq.Error{Code: "57014", Message: "canceling statement due to user request"},
		"lock timeout": &pq.Error{Code: "55P03", Message: "canceling statement due to lock timeout"},
		"syntax":       &pq.Error{Code: "42601", Message: "syntax error"},
		"plain":        errors.New("boom"),
	} {
		if got := AsStatementTimeout(err, time.Minute); got != err {
			t.Errorf("%s: wrapped %v", name, got)
		}
	}
	if AsStatementTimeout(nil, time.Minute) != nil {
		t.Error("nil must stay nil")
	}
}

func TestStatementTimeoutKeepsTheDriverErrorForCallers(t *testing.T) {
	got := AsStatementTimeout(fmt.Errorf("run: %w", statementTimeoutPG), time.Minute)
	var pgErr *pq.Error
	if !errors.As(got, &pgErr) || pgErr.Code != "57014" || !ServerReported(got) {
		t.Fatalf("driver error lost: %v", got)
	}
}

func TestUserMessageNeverShowsTheRawStatementTimeout(t *testing.T) {
	got := userMessage(fmt.Errorf("add column: %w", statementTimeoutPG))
	if strings.Contains(got, "pq:") || strings.Contains(got, "canceling statement") || !strings.Contains(got, "Split it into smaller steps") {
		t.Errorf("got %q", got)
	}
	if !strings.HasPrefix(got, "add column: ") {
		t.Errorf("the context our code added is kept, got %q", got)
	}
}
