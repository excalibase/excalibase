package service

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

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

// dumpStartLimit is how long after a backup began a later time is restored from it in any case. It is an estimate,
// not a measurement: a longer one refuses more times, a shorter one leaves a slow start of a backup less room.
const dumpStartLimit = 15 * time.Minute

// unfinishedLimit is the same for a backup that still runs, and also covers its job's wait for a place to run.
const unfinishedLimit = 2 * dumpStartLimit

// servesFrom is the first whole second after the backup that is restored from it: dumpStartLimit after it began, or
// sooner where the store's date allows that. A missing date, one from before the backup, or the later one of a
// copied bucket changes nothing.
func (b backupSpan) servesFrom() time.Time {
	latest := b.began.Add(dumpStartLimit)
	if b.stored.IsZero() || b.stored.Before(b.began.Add(-storeClockSlack)) {
		return latest
	}
	last := b.stored
	if last.Before(b.began) {
		last = b.began
	}
	if from := last.Add(storeClockSlack).Truncate(time.Second).Add(time.Second); from.Before(latest) {
		return from
	}
	return latest
}

// serves is the one rule for a time restored from the backup, asked for or
// offered: it is exactly the backup, or well after it.
func (b backupSpan) serves(moment time.Time) bool {
	return !b.began.IsZero() && moment.Equal(b.began) || b.wellAfter(moment)
}

func (b backupSpan) wellAfter(moment time.Time) bool {
	return !b.began.IsZero() && !moment.Before(b.servesFrom())
}

// offer is moment when that is well after the backup.
func (b backupSpan) offer(moment time.Time) offeredTime {
	if !b.wellAfter(moment) {
		return ""
	}
	return offeredTime(moment.UTC().Format(time.RFC3339))
}

// unsureRefusal refuses point, which no backup serves, and names the times around b, the newest backup begun
// by then, that reached says can be restored: after b, or where nothing is before the next backup, which began
// at next, exactly that one. The API cuts an error at 200 bytes.
func (b backupSpan) unsureRefusal(point, next time.Time, reached func(time.Time) bool) *RestoreTargetError {
	ways := []string{string(b.itself()) + " (the backup)"}
	if before := b.began.Add(-time.Second); reached(before) {
		ways = append([]string{before.UTC().Format(time.RFC3339)}, ways...)
	}
	if from := b.servesFrom(); reached(from) {
		ways = append(ways, string(b.offer(from)))
	} else if !next.IsZero() {
		ways = append(ways, string(backupSpan{began: next}.itself())+" (the backup)")
	}
	return &RestoreTargetError{fmt.Sprintf("%s cannot be restored exactly: a backup may have been running. Choose %s",
		point.UTC().Format(time.RFC3339), strings.Join(ways, " or "))}
}

// itself is the time that restores exactly the backup.
func (b backupSpan) itself() offeredTime { return offeredTime(b.began.UTC().Format(time.RFC3339)) }

// mysqlRunning is when each backup began that still runs, and whether the restore is in place.
type mysqlRunning struct {
	began   []time.Time
	inPlace bool
}

// near is when the first of them began that moment lies shortly after, zero for none. from is the finished backup
// that serves moment: exactly that one, and what the platform replays into a new project, no other backup changes.
func (r mysqlRunning) near(from mysqlBackup, moment time.Time) time.Time {
	var first time.Time
	if from.At.Equal(moment) || (!r.inPlace && !from.Binlog) {
		return first
	}
	for _, began := range r.began {
		if !began.After(moment) && moment.Before(began.Add(unfinishedLimit)) && (first.IsZero() || began.Before(first)) {
			first = began
		}
	}
	return first
}

// past is the first time after began that lies shortly after none of them.
func (r mysqlRunning) past(began time.Time) time.Time {
	from := began.Add(unfinishedLimit)
	for _, other := range slices.SortedFunc(slices.Values(r.began), time.Time.Compare) {
		if !other.After(from) && other.Add(unfinishedLimit).After(from) {
			from = other.Add(unfinishedLimit)
		}
	}
	return from
}

// unfinishedRefusal refuses point, shortly after a backup began that still runs, and names the second before that, or
// exactly b, the finished backup before it, and past where reached says they can be restored.
func (b backupSpan) unfinishedRefusal(point, began, past time.Time, reached func(time.Time) bool) *RestoreTargetError {
	way, later := string(b.itself())+" (the backup)", ", or try a later time when it has ended"
	if before := began.Add(-time.Second); reached(before) {
		way = before.UTC().Format(time.RFC3339)
	}
	if reached(past) {
		later = " or " + past.UTC().Format(time.RFC3339)
	}
	return &RestoreTargetError{fmt.Sprintf("%s cannot be restored exactly: a backup had just begun and still runs. Choose %s%s",
		point.UTC().Format(time.RFC3339), way, later)}
}
