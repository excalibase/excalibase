package adminconsole

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// A healthy app and an outage of ours that also keeps the sites shut. After it the app is up within a quarter of its
// length, never later than the longest gap; only after a day it is given up, and staff's click brings it back.
func TestAHealthyAppOutlivesAnOutageOfADay(t *testing.T) {
	for _, outage := range []time.Duration{10 * time.Minute, time.Hour, 6 * time.Hour, 23 * time.Hour, 40 * time.Hour} {
		for _, sitesToo := range []bool{false, true} {
			t.Run(outage.String(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					healthyAppOutlives(t, outage, sitesToo)
				})
			})
		}
	}
}

func healthyAppOutlives(t *testing.T, outage time.Duration, sitesToo bool) {
	t.Helper()
	over := time.Now().Add(outage)
	bad := &outageStart{badStart: &badStart{}, over: over}
	w := newWorld()
	svc, s := w.boot()
	suspendU1(svc)
	bad.server, svc.apps = s, bad
	if sitesToo {
		w.failOpen = errors.New("the router is away")
	}
	releaseU1(svc)
	pollFor(svc, outage)
	w.failOpen = nil
	back := time.Duration(0)
	for w.apps["a1"] != apphost.StatusRunning && back < 3*time.Hour {
		pollFor(svc, time.Minute)
		back += time.Minute
	}
	t.Logf("sites away too %v: %d starts, up %s after the outage", sitesToo, len(bad.tries), back)
	if outage < 24*time.Hour && back > min(lastGap, max(firstGap, outage/4))+2*time.Minute {
		t.Errorf("still down %s after an outage of %s", back, outage)
	}
	releaseU1(svc)
	pollFor(svc, time.Hour)
	synctest.Wait()
	if wrong := w.check(); len(wrong) != 0 || w.queue.noted() != 0 {
		t.Errorf("after staff's click: %v, rows %d", wrong, w.queue.noted())
	}
}

// The gaps add up to a day before an app is given up, and a customer's plan ends it after three.
func TestTheGapsAddUpToADay(t *testing.T) {
	var sum time.Duration
	for failed := 1; ; failed++ {
		rest, owed := NextStart(failed, 0)
		if rest < firstGap || rest > lastGap {
			t.Fatalf("gap %d is %s", failed, rest)
		}
		if !owed {
			t.Logf("given up at start %d, %s after the first", failed, sum)
			if sum < startsFor || sum > startsFor+lastGap || failed > 60 {
				t.Errorf("given up at start %d, %s after the first", failed, sum)
			}
			break
		}
		sum += rest
	}
	for refused, want := range map[int]bool{1: true, 2: true, 3: false} {
		if _, owed := NextStart(refused, refused); owed != want {
			t.Errorf("refused %d times: owed %v", refused, owed)
		}
	}
}
