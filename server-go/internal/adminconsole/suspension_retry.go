package adminconsole

import "time"

// A start that came to nothing may be our fault (the image store is away, no room on the machines) as well as the
// app's, and nobody can tell. So it is made again for a day, with gaps that grow with the time that has passed. Only a
// plan or a disk that is too small ends after a few: that passes when the customer changes something.
const (
	startsFor         = 24 * time.Hour
	firstGap, lastGap = 5 * time.Minute, 30 * time.Minute
	gapGrowth         = 1.2
	maxRefused        = 3
)

func startGap(failed int) time.Duration {
	gap := float64(firstGap)
	for i := 1; i < failed && gap < float64(lastGap); i++ {
		gap *= gapGrowth
	}
	return min(time.Duration(gap), lastGap)
}

// NextStart says how long an app rests after its failed starts, refused of them for the plan or the disk; owed is false
// when the release gives it up. It counts starts and not hours: a day in which our servers stood still is no try.
func NextStart(failed, refused int) (rest time.Duration, owed bool) {
	var tried time.Duration
	for i := 1; i < failed; i++ {
		tried += startGap(i)
	}
	return startGap(failed), refused < maxRefused && tried < startsFor
}
