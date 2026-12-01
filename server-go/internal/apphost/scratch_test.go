package apphost

import "testing"

func TestScratchSizesGivesEverySystemPathAnEighthAndSplitsTheRest(t *testing.T) {
	system, each := ScratchSizes(64<<20, 2)
	if system != 8<<20 {
		t.Errorf("system = %d, want 8 MiB", system)
	}
	if want := int64(40<<20) / 3; each != want {
		t.Errorf("each = %d, want %d", each, want)
	}
	if total := 3*system + 3*each; total > 64<<20 {
		t.Errorf("mounts total %d exceed the budget", total)
	}
}

func TestScratchSizesRefusesABudgetTooSmallToCap(t *testing.T) {
	for _, budget := range []int64{0, 7, -1} {
		if system, each := ScratchSizes(budget, 0); system != 0 || each != 0 {
			t.Errorf("budget %d gave %d/%d, want 0/0 so the caller refuses", budget, system, each)
		}
	}
}

func TestIsSystemScratchPath(t *testing.T) {
	if !IsSystemScratchPath("/var/cache") || !IsSystemScratchPath("/var/cache/nginx") || !IsSystemScratchPath("/var/run") || IsSystemScratchPath("/var/lib") {
		t.Error("system scratch path set is wrong")
	}
}
