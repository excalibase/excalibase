package handler

import "net/http"

// hostedScheduleFixed answers a schedule change on the hosted platform (EXC-1074): a database there is backed up
// by its operator, once a day and kept 7 days. A row in the platform's schedule table would not change that; it
// would add a second backup beside it.
const hostedScheduleFixed = "Backups run once a day and are kept 7 days; the schedule cannot be changed on this plan."

// refuseHostedSchedule answers the caller and reports true where the schedule is the plan's, not the project's.
func (h *BackupHandler) refuseHostedSchedule(w http.ResponseWriter) bool {
	if h.hosted {
		httpError(w, hostedScheduleFixed, http.StatusConflict)
	}
	return h.hosted
}

// scheduleRetention reads the retention a self-hosted schedule asks for: left out is stored as 0, and a number of
// days that keeps nothing is refused rather than saved.
func scheduleRetention(w http.ResponseWriter, days *int) (int, bool) {
	if days == nil {
		return 0, true
	}
	if *days <= 0 {
		httpError(w, "retentionDays must be at least 1", http.StatusBadRequest)
		return 0, false
	}
	return *days, true
}
