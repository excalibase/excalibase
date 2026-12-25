package migrationcheck

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Every rule reads a statement end to end, so a script's cost must grow in step with its length. A rule that
// rescans the statement for each of its parts grows with the square: four times the script takes sixteen times as
// long. The check times the same hostile shape at one length and at four times it, takes the best of a few runs of
// each, and fails when four times the input costs far more than four times the time. The time is the CPU time of the
// analyzing thread: time that passes also counts the waits for a CPU, which on a busy machine fall on the long run
// far more often than on the short one.
const (
	scalingBase    = 16 << 10
	scalingGrowth  = 4
	scalingCeiling = 8.0 // linear is about 4, quadratic about 16
	scalingRuns    = 2
)

var hostileShapes = map[string]string{
	"unique":    "ALTER TABLE t ADD CONSTRAINT u UNIQUE (a, ",
	"reindex":   "REINDEX (VERBOSE, ",
	"vacuum":    "VACUUM (FULL ",
	"dropidx":   "DROP INDEX a, ",
	"lock":      "LOCK a ",
	"addcol":    "ALTER TABLE t ADD COLUMN a int, ",
	"paren":     "ALTER TABLE t ADD COLUMN a int ,(",
	"create":    "CREATE TABLE a (b int); ",
	"updates":   "UPDATE t SET a = 1; ",
	"notnull":   "ALTER TABLE t ADD COLUMN a int NOT NULL, ",
	"quoted":    "SELECT 'it''s ",
	"commented": "/* a */ -- b\n",
}

func bestOf(runs int, engine Engine, script string) time.Duration {
	best := time.Duration(1<<63 - 1)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for range runs {
		started := threadCPUTime()
		_ = analyze(engine, script)
		best = min(best, threadCPUTime()-started)
	}
	return best
}

func threadCPUTime() time.Duration {
	var spent unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &spent); err != nil {
		panic(err)
	}
	return time.Duration(spent.Nano())
}

func TestRulesScaleLinearlyOnHostileShapes(t *testing.T) {
	for name, shape := range hostileShapes {
		for _, engine := range []Engine{Postgres, MySQL} {
			small := strings.Repeat(shape, scalingBase/len(shape))
			large := strings.Repeat(shape, scalingBase*scalingGrowth/len(shape))
			var ratio float64
			for attempt := 0; attempt < 3; attempt++ {
				one, four := bestOf(scalingRuns, engine, small), bestOf(scalingRuns, engine, large)
				ratio = float64(four) / float64(max(one, time.Microsecond))
				if ratio < scalingCeiling {
					break
				}
			}
			if ratio >= scalingCeiling {
				t.Errorf("%s on %s: %dx the script took %.1fx as long, which is not linear", name, engine, scalingGrowth, ratio)
			}
		}
	}
}
