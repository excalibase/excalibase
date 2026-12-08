package config

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

const minDeletionSweepSeconds = 5

// DeletionSweepInterval is how often due deletions are looked for:
// EXCALIBASE_DELETION_SWEEP_INTERVAL_SECONDS, else fallback. The dates it
// serves are days apart; a shorter sweep only lets a test or a small host see
// a deletion finish without waiting out the default.
func DeletionSweepInterval(fallback time.Duration) time.Duration {
	const key = "EXCALIBASE_DELETION_SWEEP_INTERVAL_SECONDS"
	d, err := parseDeletionSweepSeconds(os.Getenv(key), fallback)
	if err != nil {
		log.Fatal(key + ": " + err.Error())
	}
	return d
}

func parseDeletionSweepSeconds(raw string, fallback time.Duration) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < minDeletionSweepSeconds {
		return 0, fmt.Errorf("%q must be a whole number of seconds, at least %d", raw, minDeletionSweepSeconds)
	}
	return time.Duration(seconds) * time.Second, nil
}
