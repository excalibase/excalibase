package service

import "time"

// storeClockSlack is how far a store's clock may differ from the database's.
const storeClockSlack = 5 * time.Second

// offeredTime is a time a refusal offers to restore to, as it is written there; empty is none. Only a backupSpan
// makes one.
type offeredTime string

// backupSpan is when a backup began, the time it is listed by, and when its
// store dates what was written once the backup was whole.
type backupSpan struct {
	began  time.Time
	stored time.Time
}

// offer is moment when all the backup holds was surely made before it. It is
// the one rule for a time a refusal offers: where the store gives no date, or
// one from before the backup began, nothing is sure.
func (b backupSpan) offer(moment time.Time) offeredTime {
	if b.stored.IsZero() || b.stored.Before(b.began) || !moment.After(b.stored.Add(storeClockSlack)) {
		return ""
	}
	return offeredTime(moment.UTC().Format(time.RFC3339))
}

// itself is the time that restores exactly the backup.
func (b backupSpan) itself() offeredTime { return offeredTime(b.began.UTC().Format(time.RFC3339)) }
