package apphost

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func policyApp() *App {
	return argsApp(nil)
}

func TestValidate_PreDeployCommandUsesTheArgumentLimits(t *testing.T) {
	app := policyApp()
	app.PreDeployCommand = []string{"migrate", "up"}
	if err := app.Validate(); err != nil {
		t.Fatalf("a plain command must be accepted: %v", err)
	}
	app.PreDeployCommand = []string{"migrate", ""}
	if err := app.Validate(); err == nil || !strings.Contains(err.Error(), "pre-deploy") {
		t.Fatalf("an empty argument must be refused and say it is the pre-deploy command, got %v", err)
	}
	app.PreDeployCommand = []string{"bad\x00arg"}
	if err := app.Validate(); err == nil {
		t.Fatal("a control character must be refused")
	}
}

func TestValidate_DeployTimeouts(t *testing.T) {
	cases := []struct {
		name            string
		deploy, pre     int
		wantErrContains string
	}{
		{"unset means the default", 0, 0, ""},
		{"inside the range", 120, 300, ""},
		{"at the caps", int(MaxDeployTimeout / time.Second), int(MaxPreDeployTimeout / time.Second), ""},
		{"deploy timeout above the cap", int(MaxDeployTimeout/time.Second) + 1, 0, "deployTimeoutSeconds"},
		{"deploy timeout below the floor", 5, 0, "deployTimeoutSeconds"},
		{"negative deploy timeout", -1, 0, "deployTimeoutSeconds"},
		{"pre-deploy timeout above the cap", 0, int(MaxPreDeployTimeout/time.Second) + 1, "preDeployTimeoutSeconds"},
		{"pre-deploy timeout below the floor", 0, 1, "preDeployTimeoutSeconds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := policyApp()
			app.DeployTimeoutSeconds, app.PreDeployTimeoutSeconds = tc.deploy, tc.pre
			err := app.Validate()
			if tc.wantErrContains == "" && err != nil {
				t.Fatalf("want accepted, got %v", err)
			}
			if tc.wantErrContains != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErrContains)) {
				t.Fatalf("want a refusal naming %s, got %v", tc.wantErrContains, err)
			}
		})
	}
}

func TestEffectiveTimeouts(t *testing.T) {
	app := policyApp()
	if got := app.DeployTimeout(10 * time.Minute); got != 10*time.Minute {
		t.Errorf("unset deploy timeout must take the platform default, got %s", got)
	}
	if got := app.PreDeployTimeout(); got != DefaultPreDeployTimeout {
		t.Errorf("unset pre-deploy timeout must take its default, got %s", got)
	}
	app.DeployTimeoutSeconds, app.PreDeployTimeoutSeconds = 90, 200
	if got := app.DeployTimeout(10 * time.Minute); got != 90*time.Second {
		t.Errorf("deploy timeout = %s, want 90s", got)
	}
	if got := app.PreDeployTimeout(); got != 200*time.Second {
		t.Errorf("pre-deploy timeout = %s, want 200s", got)
	}
}

func TestDeployConfigFreezesTheDeployPolicy(t *testing.T) {
	app := policyApp()
	app.PreDeployCommand = []string{"migrate", "up"}
	app.DeployTimeoutSeconds, app.PreDeployTimeoutSeconds = 90, 200
	cfg := ConfigFromApp(app)
	app.PreDeployCommand[0] = "changed"
	if cfg.PreDeployCommand[0] != "migrate" {
		t.Fatalf("a later edit reached the frozen command: %v", cfg.PreDeployCommand)
	}
	back := cfg.ToApp(app.ID, app.ProjectID, app.Name)
	if back.DeployTimeoutSeconds != 90 || back.PreDeployTimeoutSeconds != 200 || back.PreDeployCommand[1] != "up" {
		t.Fatalf("ToApp lost the deploy policy: %+v", back)
	}
	back.PreDeployCommand[1] = "down"
	if cfg.PreDeployCommand[1] != "up" {
		t.Fatalf("the rebuilt app shares the frozen command: %v", cfg.PreDeployCommand)
	}
}

func TestDeployReport_SurvivesTheSpecJSON(t *testing.T) {
	exit := 3
	spec := DeploySpec{Image: "x:1", Report: &DeployReport{
		Stage:     StagePreDeploy,
		PreDeploy: &PreDeployRun{Status: PreDeployFailed, ExitCode: &exit, Output: "boom", TimeoutSeconds: 300},
		Rollback:  &RollbackReport{Outcome: RollbackPreviousKept, Detail: "the previous deploy kept serving"},
	}}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var back DeploySpec
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Report == nil || back.Report.PreDeploy == nil || *back.Report.PreDeploy.ExitCode != 3 || back.Report.Rollback.Outcome != RollbackPreviousKept {
		t.Fatalf("report did not round-trip: %+v", back.Report)
	}
	plain, _ := json.Marshal(DeploySpec{Image: "x:1"})
	if strings.Contains(string(plain), "report") {
		t.Fatalf("a deploy with no report must not carry the key: %s", plain)
	}
}

func TestTailLines_KeepsTheLastLinesWithinTheByteCap(t *testing.T) {
	text := "one\ntwo\nthree\nfour\n"
	if got := TailLines(text, 2, 1000); got != "three\nfour" {
		t.Errorf("last two lines = %q", got)
	}
	if got := TailLines(text, 10, 1000); got != "one\ntwo\nthree\nfour" {
		t.Errorf("fewer lines than asked = %q", got)
	}
	long := strings.Repeat("x", 50) + "\nend"
	if got := TailLines(long, 5, 10); len(got) > 10 || !strings.HasSuffix(got, "end") {
		t.Errorf("must keep the end within the byte cap, got %q", got)
	}
	if got := TailLines("", 5, 10); got != "" {
		t.Errorf("empty in, empty out, got %q", got)
	}
}

func TestScrubSecrets_ReplacesEveryValue(t *testing.T) {
	out := ScrubSecrets("dial failed for first-marker; second-marker second-marker", []string{"first-marker", "second-marker", ""})
	if strings.Contains(out, "first-marker") || strings.Contains(out, "second-marker") {
		t.Fatalf("a secret value survived: %q", out)
	}
	if !strings.Contains(out, "failed") {
		t.Fatalf("scrubbing must keep the rest: %q", out)
	}
	if got := ScrubSecrets("plain", []string{""}); got != "plain" {
		t.Fatalf("an empty secret must not rewrite the text: %q", got)
	}
}

func TestScrubSecrets_ShortValuesAreLeftAlone(t *testing.T) {
	out := ScrubSecrets("port 8080 in production mode true", []string{"true", "80", "production"})
	if !strings.Contains(out, "true") || !strings.Contains(out, "8080") {
		t.Fatalf("a value under %d characters would shred the text: %q", MinScrubbedSecretLength, out)
	}
	if strings.Contains(out, "production") {
		t.Fatalf("a long enough value must still be scrubbed: %q", out)
	}
}

func TestScrubSecrets_ALongValueGoesBeforeItsShorterPrefix(t *testing.T) {
	out := ScrubSecrets("token=abcdefgh-extra", []string{"abcdef", "abcdefgh-extra"})
	if strings.Contains(out, "extra") {
		t.Fatalf("the shorter value left the end of the longer one behind: %q", out)
	}
}

func TestWithoutLogsRemovesWhatTheAppPrintedAndKeepsTheRest(t *testing.T) {
	code := 1
	deploy := &Deploy{ID: "d1", Spec: DeploySpec{Report: &DeployReport{
		Stage: StageRollout, LogTail: "web-1: boom",
		PreDeploy: &PreDeployRun{Status: PreDeployFailed, ExitCode: &code, Output: "migration said boom"},
		Rollback:  &RollbackReport{Outcome: RollbackPreviousKept, Detail: "kept"},
	}}}
	stripped := deploy.WithoutLogs()
	report := stripped.Spec.Report
	if report.LogTail != "" || report.PreDeploy.Output != "" {
		t.Fatalf("logs survived: %+v %+v", report, report.PreDeploy)
	}
	if report.Stage != StageRollout || report.PreDeploy.Status != PreDeployFailed || *report.PreDeploy.ExitCode != 1 || report.Rollback.Outcome != RollbackPreviousKept {
		t.Fatalf("the verdict must stay: %+v", report)
	}
	if deploy.Spec.Report.LogTail == "" || deploy.Spec.Report.PreDeploy.Output == "" {
		t.Fatal("the stored deploy must not be changed")
	}
	if (&Deploy{}).WithoutLogs().Spec.Report != nil {
		t.Fatal("a deploy without a report stays without one")
	}
}
