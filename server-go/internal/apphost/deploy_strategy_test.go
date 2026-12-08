package apphost

import (
	"strings"
	"testing"
	"time"
)

func strategyApp() *App {
	return &App{ID: "a1", ProjectID: "p1", Name: "web", Image: "ghcr.io/acme/web:1", Port: 8080, Replicas: 1, Tier: "FREE", Status: StatusCreated}
}

func TestDeployStrategy_OnlyKnownValuesAreValid(t *testing.T) {
	for _, ok := range []string{"", StrategyRolling, StrategyBlueGreen, StrategyCanary} {
		app := strategyApp()
		app.DeployStrategy = ok
		if err := app.Validate(); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	app := strategyApp()
	app.DeployStrategy = "linear"
	if err := app.Validate(); err == nil || !strings.Contains(err.Error(), "deployStrategy") {
		t.Fatalf("an unknown strategy is refused: %v", err)
	}
}

func TestDeployStrategy_ADiskAppCannotAskForBlueGreen(t *testing.T) {
	app := strategyApp()
	app.Replicas = 1
	app.Disk = &AppDisk{MountPath: "/data", Size: "1Gi"}
	app.DeployStrategy = StrategyBlueGreen
	if err := app.Validate(); err == nil || !strings.Contains(err.Error(), "disk") {
		t.Fatalf("an app with one writer cannot run two copies: %v", err)
	}
	app.DeployStrategy = StrategyRolling
	if err := app.Validate(); err != nil {
		t.Fatalf("a rolling disk app is fine: %v", err)
	}
}

func TestStandbyMinutes_ZeroOrOneToTheHardCap(t *testing.T) {
	for minutes, ok := range map[int]bool{0: true, 1: true, MaxStandbyMinutes: true, MaxStandbyMinutes + 1: false, -1: false} {
		app := strategyApp()
		app.StandbyMinutes = minutes
		if err := app.Validate(); (err == nil) != ok {
			t.Errorf("%d minutes: err %v, want ok=%v", minutes, err, ok)
		}
	}
}

func TestStandbyWindow_DefaultsAndIsCappedAtTheMax(t *testing.T) {
	cases := []struct{ asked, def, max, want int }{
		{0, 15, 60, 15}, {10, 15, 60, 10}, {90, 15, 60, 60}, {0, 15, 10, 10},
	}
	for _, c := range cases {
		if got := StandbyWindow(c.asked, c.def, c.max); got != time.Duration(c.want)*time.Minute {
			t.Errorf("asked %d default %d max %d = %v, want %d min", c.asked, c.def, c.max, got, c.want)
		}
	}
}

func TestDeployConfig_FreezesTheStrategyAndStandby(t *testing.T) {
	app := strategyApp()
	app.DeployStrategy, app.StandbyMinutes = StrategyBlueGreen, 7
	cfg := ConfigFromApp(app)
	if cfg.DeployStrategy != StrategyBlueGreen || cfg.StandbyMinutes != 7 {
		t.Fatalf("%+v", cfg)
	}
	back := cfg.ToApp("a1", "p1", "web")
	if back.DeployStrategy != StrategyBlueGreen || back.StandbyMinutes != 7 {
		t.Fatalf("%+v", back)
	}
}

func TestSameShape_PortsPoliciesAndDatabaseReferencesMustAgree(t *testing.T) {
	reference := EnvVar{Name: "DATABASE_URL", Kind: KindReference, Reference: &ReferenceTarget{SourceKind: SourceDatabase, SourceName: "p", Variable: "DATABASE_URL"}}
	other := EnvVar{Name: "DATABASE_URL", Kind: KindReference, Reference: &ReferenceTarget{SourceKind: SourceDatabase, SourceName: "q", Variable: "DATABASE_URL"}}
	base := DeployConfig{Port: 8080, Env: []EnvVar{reference}}
	same := base
	same.Image = "newer"
	if !SameShape(base, same) {
		t.Error("an image change is not a change of shape")
	}
	for name, changed := range map[string]DeployConfig{
		"port":        {Port: 9090, Env: []EnvVar{reference}},
		"internal":    {Port: 8080, Internal: true, Env: []EnvVar{reference}},
		"egress":      {Port: 8080, Egress: "none", Env: []EnvVar{reference}},
		"ports":       {Port: 8080, InternalPorts: []InternalPort{{Port: 1}}, Env: []EnvVar{reference}},
		"no database": {Port: 8080},
		"a database":  {Port: 8080, Env: []EnvVar{other}},
	} {
		if SameShape(base, changed) {
			t.Errorf("%s: shapes reported the same", name)
		}
	}
}
