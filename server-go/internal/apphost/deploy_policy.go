package apphost

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// What a customer may set about how a deploy is rolled out (EXC-907).
const (
	// MinDeployTimeout and MaxDeployTimeout bound how long a deploy may wait to become healthy.
	MinDeployTimeout = 30 * time.Second
	MaxDeployTimeout = 30 * time.Minute
	// DefaultPreDeployTimeout, with its bounds, is how long the pre-deploy command may run.
	DefaultPreDeployTimeout = 5 * time.Minute
	MinPreDeployTimeout     = 10 * time.Second
	MaxPreDeployTimeout     = 30 * time.Minute
)

// Where a deploy stopped, for the customer: the pre-deploy command, getting the
// new copy ready beside the old one, or the wait for the new copies to become healthy.
const (
	StagePreDeploy = "pre-deploy"
	StagePrepare   = "prepare"
	StageRollout   = "rollout"
)

// The result of a pre-deploy command.
const (
	PreDeployRunning   = "running"
	PreDeploySucceeded = "succeeded"
	PreDeployFailed    = "failed"
	PreDeployTimedOut  = "timed-out"
)

// What became of the app when a deploy did not become healthy.
const (
	// RollbackPreviousKept: the previous deploy never stopped serving.
	RollbackPreviousKept = "previous-kept"
	// RollbackRestored: the previous deploy was put back and is serving.
	RollbackRestored = "restored"
	// RollbackFailed: putting the previous deploy back did not work.
	RollbackFailed = "restore-failed"
	// RollbackNone: there was no earlier deploy to go back to.
	RollbackNone = "nothing-to-restore"
	// RollbackNotNeeded: nothing had been switched, so nothing needed undoing.
	RollbackNotNeeded = "nothing-switched"
)

// Caps on what a report keeps, so a chatty command cannot fill the deploy row.
const (
	MaxReportLogLines       = 40
	MaxReportLogBytes       = 8 * 1024
	MaxPreDeployOutputLines = 200
	MaxPreDeployOutputBytes = 16 * 1024
)

// DeployReport tells the customer how a deploy went beyond its status: where
// it stopped, what the pre-deploy command printed, the last log lines of the
// copies that never became healthy, and what became of the previous deploy.
type DeployReport struct {
	Stage     string          `json:"stage,omitempty"`
	PreDeploy *PreDeployRun   `json:"preDeploy,omitempty"`
	LogTail   string          `json:"logTail,omitempty"`
	Rollback  *RollbackReport `json:"rollback,omitempty"`
	// Switch is how long an app with a disk served nothing while its one writer was swapped (EXC-917).
	Switch *SwitchReport `json:"switch,omitempty"`
}

// SwitchReport is the measured gap of a deploy that had to stop the old copy before the new one could run.
type SwitchReport struct {
	GapMillis int64 `json:"gapMillis"`
}

// PreDeployRun is one run of the pre-deploy command.
type PreDeployRun struct {
	Status         string     `json:"status"`
	StartedAt      time.Time  `json:"startedAt"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
	TimeoutSeconds int        `json:"timeoutSeconds"`
	ExitCode       *int       `json:"exitCode,omitempty"`
	// Output is the end of what the command printed, with the app's secret values taken out.
	Output string `json:"output,omitempty"`
}

// RollbackReport says what became of the previous deploy, in words for the customer.
type RollbackReport struct {
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
}

// DeployTimeout is how long this app's deploy may wait to become healthy.
func (a *App) DeployTimeout(platformDefault time.Duration) time.Duration {
	if a.DeployTimeoutSeconds == 0 {
		return platformDefault
	}
	return time.Duration(a.DeployTimeoutSeconds) * time.Second
}

// PreDeployTimeout is how long this app's pre-deploy command may run.
func (a *App) PreDeployTimeout() time.Duration {
	if a.PreDeployTimeoutSeconds == 0 {
		return DefaultPreDeployTimeout
	}
	return time.Duration(a.PreDeployTimeoutSeconds) * time.Second
}

func validateDeployPolicy(a *App) error {
	if err := validateArgs(a.PreDeployCommand); err != nil {
		return fmt.Errorf("pre-deploy command: %w", err)
	}
	if err := validateSeconds("deployTimeoutSeconds", a.DeployTimeoutSeconds, MinDeployTimeout, MaxDeployTimeout); err != nil {
		return err
	}
	return validateSeconds("preDeployTimeoutSeconds", a.PreDeployTimeoutSeconds, MinPreDeployTimeout, MaxPreDeployTimeout)
}

// validateSeconds accepts zero (the default) or a value from min to max.
func validateSeconds(field string, seconds int, lower, upper time.Duration) error {
	if seconds == 0 {
		return nil
	}
	if seconds < int(lower/time.Second) || seconds > int(upper/time.Second) {
		return fmt.Errorf("%s must be 0 (the default) or from %d to %d", field, int(lower/time.Second), int(upper/time.Second))
	}
	return nil
}

// TailLines keeps the last lines of text, then the last maxBytes of those.
func TailLines(text string, lines, maxBytes int) string {
	text = strings.TrimRight(text, "\r\n")
	if text == "" {
		return ""
	}
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	out := strings.Join(parts, "\n")
	if len(out) > maxBytes {
		out = out[len(out)-maxBytes:]
	}
	return strings.ToValidUTF8(out, "")
}

// MinScrubbedSecretLength is the shortest value ScrubSecrets hides: a value of
// one or two characters, or "true", would shred the text it is found in.
const MinScrubbedSecretLength = 6

// ScrubSecrets replaces every occurrence of each secret value, so a command
// that prints its environment does not leave a credential in a deploy's report.
// The longest values go first, so a value that starts another does not leave its end behind.
func ScrubSecrets(text string, secrets []string) string {
	ordered := slices.Clone(secrets)
	slices.SortFunc(ordered, func(a, b string) int { return len(b) - len(a) })
	for _, secret := range ordered {
		if len(secret) >= MinScrubbedSecretLength {
			text = strings.ReplaceAll(text, secret, "[hidden]")
		}
	}
	return text
}

// WithoutLogs is the deploy as a reader below the developer role sees it: the
// verdict of the report stays, and what the app and its command printed goes.
// It never changes the deploy it is called on.
func (d *Deploy) WithoutLogs() *Deploy {
	if d == nil || d.Spec.Report == nil {
		return d
	}
	copied := *d
	report := *d.Spec.Report
	report.LogTail = ""
	if report.PreDeploy != nil {
		run := *report.PreDeploy
		run.Output = ""
		report.PreDeploy = &run
	}
	copied.Spec.Report = &report
	return &copied
}

// DeployTimeout is how long the deploy this config froze may wait to become healthy.
func (c DeployConfig) DeployTimeout(platformDefault time.Duration) time.Duration {
	return (&App{DeployTimeoutSeconds: c.DeployTimeoutSeconds}).DeployTimeout(platformDefault)
}

// PreDeployTimeout is how long the pre-deploy command this config froze may run.
func (c DeployConfig) PreDeployTimeout() time.Duration {
	return (&App{PreDeployTimeoutSeconds: c.PreDeployTimeoutSeconds}).PreDeployTimeout()
}
