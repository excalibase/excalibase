package duework

import (
	"context"
	"errors"
	"testing"
)

// A job the customer took back does no step: it rests for the queue's watch, with no failure counted.
func TestAJobTakenBackDoesNoStep(t *testing.T) {
	ran := false
	route := Route{Name: "delete", Steps: []Step{{Name: "a", Do: func(context.Context, *routeJob) error { ran = true; return nil }}}}
	f := newJob(route)
	f.takenBack = true
	if err := goOn(t, oneRoute(f, route), f); err == nil || ran || f.over || f.back != 1 || f.rest != takenBackRest || f.job.Failures != 0 {
		t.Errorf("%v: ran %v, over %v, put back %d times for %v, failures %d", err, ran, f.over, f.back, f.rest, f.job.Failures)
	}
}

// When our database cannot say whether the job is still wanted, the job waits a little and does nothing.
func TestAJobWaitsWhenNobodyCanSayWhetherItIsStillWanted(t *testing.T) {
	ran := false
	route := Route{Name: "delete", Steps: []Step{{Name: "a", Do: func(context.Context, *routeJob) error { ran = true; return nil }}}}
	f := newJob(route)
	f.takenErr = errors.New("the database is away")
	if err := goOn(t, oneRoute(f, route), f); ran || f.over || f.back != 1 || f.job.Failures != 0 {
		t.Errorf("%v: ran %v, over %v, put back %d times, failures %d", err, ran, f.over, f.back, f.job.Failures)
	}
}
