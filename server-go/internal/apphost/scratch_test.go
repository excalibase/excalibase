package apphost

import "testing"

func TestScratchSizesGivesEverySystemPathAnEighthAndSplitsTheRest(t *testing.T) {
	system, each := ScratchSizes(64<<20, 2)
	if system != 8<<20 {
		t.Errorf("system = %d, want 8 MiB", system)
	}
	if want := int64(47<<20) / 3; each != want {
		t.Errorf("each = %d, want %d", each, want)
	}
	if total := 2*system + RunScratchBytes + 3*each; total > 64<<20 {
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

func TestSystemScratchSizeGivesRunAFixedMebibyte(t *testing.T) {
	if got := SystemScratchSize("/var/run", 8<<20); got != 1<<20 {
		t.Errorf("/var/run = %d, want 1 MiB", got)
	}
	if got := SystemScratchSize("/var/cache/nginx", 8<<20); got != 8<<20 {
		t.Errorf("/var/cache/nginx = %d, want the cache size", got)
	}
}

func TestIsSystemScratchPath(t *testing.T) {
	if !IsSystemScratchPath("/var/cache") || !IsSystemScratchPath("/var/cache/nginx") || !IsSystemScratchPath("/var/run") || IsSystemScratchPath("/var/lib") {
		t.Error("system scratch path set is wrong")
	}
}
