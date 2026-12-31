package adminconsole

import (
	"testing"
	"time"
)

// An app that fails for a fault of ours or its own is tried for about a day, with gaps from 5 to 30 minutes.
func TestAFailingAppIsTriedForADayAndThenGivenUp(t *testing.T) {
	var tried, last time.Duration
	starts := 1
	for ; starts <= 100; starts++ {
		rest, owed := NextStart(starts, 0)
		if rest < last || rest < 5*time.Minute || rest > 30*time.Minute {
			t.Fatalf("start %d rests %s after %s", starts, rest, last)
		}
		last = rest
		if !owed {
			break
		}
		tried += rest
	}
	if starts != 55 || tried < 23*time.Hour || tried > 25*time.Hour {
		t.Errorf("given up at start %d after %s", starts, tried)
	}
}

func TestAnAppRefusedForThePlanIsGivenUpAtTheThirdRefusal(t *testing.T) {
	for refused, want := range map[int]bool{0: true, 2: true, 3: false, 1000: false} {
		if _, owed := NextStart(3, refused); owed != want {
			t.Errorf("%d refusals: owed %v", refused, owed)
		}
	}
	if rest, _ := NextStart(1_000_000, 0); rest != 30*time.Minute {
		t.Errorf("a huge count rests %s", rest)
	}
}
