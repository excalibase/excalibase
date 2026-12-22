package service

import (
	"testing"
	"time"
)

// The heartbeat goes on while the result is being written over the run's record. Meaningful under -race.
func TestMigrationRun_TheHeartbeatRunsThroughASettleWithoutARace(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.heartbeatEvery = time.Millisecond
	rec, err := env.apply("V1", "SELECT 1", true)
	if err != nil {
		t.Fatal(err)
	}
	session := env.session(t)
	time.Sleep(20 * time.Millisecond)
	session.finish <- nil
	awaitCondition(t, "the run to apply", func() bool { return env.record(rec.ID).Status == migrationStatusApplied })
}
