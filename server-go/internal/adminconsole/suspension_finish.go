package adminconsole

import "time"

const (
	// FinishQuiet leaves an account alone while a request is likely still working on it.
	FinishQuiet = 2 * time.Minute
	// SettleAfter is how long after a click its account's row stays: no step begun before it can still land.
	SettleAfter = stopLimit + time.Minute
)
