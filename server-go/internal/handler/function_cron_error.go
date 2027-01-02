package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/lib/pq"
)

// cronSyncFailure is what a deploy whose schedule could not be saved answers:
// a deploy already holding the project's cron lock is a retryable conflict;
// anything else is our failure, told without driver or step names.
func cronSyncFailure(err error) (string, int) {
	if errors.Is(err, scheduler.ErrInvalidSchedule) {
		msg := err.Error()
		if at := strings.Index(msg, "cron job "); at >= 0 {
			msg = msg[at:]
		}
		return msg, http.StatusBadRequest
	}
	var taken *scheduler.CronNameTakenError
	if errors.As(err, &taken) {
		return "The scheduled job name " + taken.Name + " is already used by another function", http.StatusBadRequest
	}
	if errors.Is(err, domain.ErrPostgresOnly) {
		return "scheduled functions are not available for MySQL projects yet", http.StatusConflict
	}
	if errors.Is(err, domain.ErrNoDatabase) {
		return "scheduled functions need a database, and this project has none", http.StatusConflict
	}
	if errors.Is(err, projectdb.ErrNotServable) {
		return "the project's database is not running, so the function was not deployed; deploy it again when the project runs", http.StatusConflict
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "55P03" {
		return "another deploy of this project's functions is in progress; try again in a moment", http.StatusConflict
	}
	return "the function's schedule could not be saved; try again in a moment", http.StatusServiceUnavailable
}

func writeCronSyncFailure(w http.ResponseWriter, err error) {
	msg, code := cronSyncFailure(err)
	if code == http.StatusServiceUnavailable {
		code = outsideFailed(w)
	}
	httpError(w, msg, code)
}
