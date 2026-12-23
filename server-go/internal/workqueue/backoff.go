package workqueue

import (
	"math"
	"time"
)

// maxBackoffSeconds keeps a permanently broken task from drifting into the far
// future.
const maxBackoffSeconds = 300

// BackoffDelay returns the time to add before the next attempt:
// 2^(attempt-1) seconds, capped at 5 minutes, without jitter.
func BackoffDelay(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}
	seconds := math.Min(math.Pow(2, float64(attempt-1)), maxBackoffSeconds)
	return time.Duration(seconds) * time.Second
}
