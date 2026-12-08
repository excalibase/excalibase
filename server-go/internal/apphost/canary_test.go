package apphost

import (
	"errors"
	"testing"
)

func TestChooseCanaryCopies_PicksTheNearestReachableShare(t *testing.T) {
	cases := []struct {
		name                    string
		replicas, percent       int
		wantCopies, wantPercent int
	}{
		{"one copy can only be half", 1, 50, 1, 50},
		{"one copy, 40 rounds to half", 1, 40, 1, 50},
		{"two copies, a third", 2, 33, 1, 33},
		{"two copies, half", 2, 50, 2, 50},
		{"three copies, a quarter", 3, 25, 1, 25},
		{"three copies, 40", 3, 40, 2, 40},
		{"three copies, 33 is nearer 40 than 25", 3, 33, 2, 40},
		{"three copies, a tie goes to fewer copies", 3, 45, 2, 40},
		{"twenty copies, one percent rounds to one copy", 20, 1, 1, 5},
		{"twenty copies, half", 20, 50, 20, 50},
		{"twenty copies, ten percent", 20, 10, 2, 9},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			copies, effective, err := ChooseCanaryCopies(tc.replicas, tc.percent)
			if err != nil {
				t.Fatalf("ChooseCanaryCopies(%d, %d): %v", tc.replicas, tc.percent, err)
			}
			if copies != tc.wantCopies || effective != tc.wantPercent {
				t.Errorf("ChooseCanaryCopies(%d, %d) = %d copies at %d%%, want %d at %d%%", tc.replicas, tc.percent, copies, effective, tc.wantCopies, tc.wantPercent)
			}
		})
	}
}

func TestChooseCanaryCopies_RefusesAShareFurtherThanFifteenPoints(t *testing.T) {
	_, _, err := ChooseCanaryCopies(1, 10)
	if !errors.Is(err, ErrCanaryPercentUnreachable) {
		t.Fatalf("one copy at 10%%: err %v, want ErrCanaryPercentUnreachable", err)
	}
	if got := err.Error(); got == ErrCanaryPercentUnreachable.Error() {
		t.Errorf("the refusal %q does not list the reachable shares", got)
	}
	if _, _, err := ChooseCanaryCopies(1, 35); err != nil {
		t.Errorf("one copy at 35%% is 15 points from 50 and must be accepted: %v", err)
	}
	if _, _, err := ChooseCanaryCopies(1, 34); !errors.Is(err, ErrCanaryPercentUnreachable) {
		t.Errorf("one copy at 34%% is 16 points from 50: err %v, want a refusal", err)
	}
}

func TestChooseCanaryCopies_RefusesWhatIsNoCanary(t *testing.T) {
	for _, tc := range []struct{ replicas, percent int }{{0, 50}, {-1, 50}, {2, 51}, {2, -5}} {
		if _, _, err := ChooseCanaryCopies(tc.replicas, tc.percent); err == nil {
			t.Errorf("ChooseCanaryCopies(%d, %d) accepted", tc.replicas, tc.percent)
		}
	}
}

func TestChooseCanaryCopies_NoPercentIsOneCopy(t *testing.T) {
	for _, tc := range []struct{ replicas, want int }{{1, 50}, {2, 33}, {3, 25}} {
		copies, effective, err := ChooseCanaryCopies(tc.replicas, 0)
		if err != nil || copies != 1 || effective != tc.want {
			t.Errorf("ChooseCanaryCopies(%d, 0) = %d, %d%%, %v; want one copy at %d%%", tc.replicas, copies, effective, err, tc.want)
		}
	}
}

func TestCanaryHold_DefaultsAndBounds(t *testing.T) {
	if got := CanaryHold(0); got != DefaultCanaryHoldMinutes {
		t.Errorf("CanaryHold(0) = %d, want the default %d", got, DefaultCanaryHoldMinutes)
	}
	if got := CanaryHold(45); got != 45 {
		t.Errorf("CanaryHold(45) = %d", got)
	}
}

func TestValidateStrategy_Canary(t *testing.T) {
	ok := &App{DeployStrategy: StrategyCanary, CanaryPercent: 50, Replicas: 1}
	if err := validateStrategy(ok); err != nil {
		t.Fatalf("canary at 50%% with one copy: %v", err)
	}
	refused := []*App{
		{DeployStrategy: StrategyCanary, CanaryPercent: 51, Replicas: 2},
		{DeployStrategy: StrategyCanary, CanaryPercent: -1, Replicas: 2},
		{DeployStrategy: StrategyCanary, CanaryPercent: 20, CanaryHoldMinutes: 4, Replicas: 2},
		{DeployStrategy: StrategyCanary, CanaryPercent: 20, CanaryHoldMinutes: 121, Replicas: 2},
		{DeployStrategy: StrategyCanary, CanaryPercent: 50, Replicas: 1, Disk: &AppDisk{}},
		{DeployStrategy: StrategyRolling, CanaryPercent: 20},
	}
	for i, app := range refused {
		if err := validateStrategy(app); err == nil {
			t.Errorf("case %d (%+v) accepted", i, *app)
		}
	}
	if err := CanaryReachable(&App{DeployStrategy: StrategyCanary, CanaryPercent: 10, Replicas: 1}); !errors.Is(err, ErrCanaryPercentUnreachable) {
		t.Errorf("one copy at 10%%: %v, want a refusal when saved", err)
	}
	if err := CanaryReachable(&App{DeployStrategy: StrategyCanary, CanaryPercent: 10, Replicas: 0}); err != nil {
		t.Errorf("a stopped app keeps its canary setting for when it runs again: %v", err)
	}
}

func TestDeployConfig_FreezesTheCanarySettings(t *testing.T) {
	app := &App{DeployStrategy: StrategyCanary, CanaryPercent: 25, CanaryHoldMinutes: 30, Replicas: 3}
	cfg := ConfigFromApp(app)
	if cfg.CanaryPercent != 25 || cfg.CanaryHoldMinutes != 30 {
		t.Fatalf("frozen config %+v lost the canary settings", cfg)
	}
	back := cfg.ToApp("a", "p", "web")
	if back.CanaryPercent != 25 || back.CanaryHoldMinutes != 30 {
		t.Errorf("ToApp lost the canary settings: %+v", back)
	}
	followed := (&App{}).WithConfig(cfg)
	if followed.CanaryPercent != 25 || followed.CanaryHoldMinutes != 30 {
		t.Errorf("WithConfig lost the canary settings: %+v", followed)
	}
}
