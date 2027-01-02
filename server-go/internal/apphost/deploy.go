package apphost

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Superseded means a newer deploy of the same app was created while this
// one was still pending or rolling; the newest deploy always wins.
const (
	DeployStatusPending    = "pending"
	DeployStatusRolling    = "rolling"
	DeployStatusSucceeded  = "succeeded"
	DeployStatusFailed     = "failed"
	DeployStatusSuperseded = "superseded"
)

const (
	DeployKindDeploy = "deploy"
	// DeployKindResize records a resume that brought the app back at its organisation's current plan size.
	DeployKindResize = "resize"
)

type DeployResources struct {
	CPURequest    string `json:"cpuRequest"`
	CPULimit      string `json:"cpuLimit"`
	MemoryRequest string `json:"memoryRequest"`
	MemoryLimit   string `json:"memoryLimit"`
}

// EnvSummary is one variable as the API may see it: what it is called and
// what kind it is, never what it holds.
type EnvSummary struct {
	Name string  `json:"name"`
	Kind VarKind `json:"kind"`
}

// DeploySpec is the masked view of what a deploy ran: names and kinds only,
// never a literal value or a secret reference.
type DeploySpec struct {
	Image     string          `json:"image"`
	Env       []EnvSummary    `json:"env"`
	Port      int             `json:"port"`
	Replicas  int             `json:"replicas"`
	Resources DeployResources `json:"resources"`
	// URL is where this deploy is served.
	URL string `json:"url,omitempty"`
	// AppName is the name the workload was rendered under, so a resumed watch
	// follows it even after the app has been renamed.
	AppName string `json:"appName,omitempty"`
	// PreviewOf is the app a pull request's preview app belongs to, so the workload is rendered as a preview's again.
	PreviewOf string `json:"previewOf,omitempty"`
	// PreviewDatabase: the preview this deploy ran may reach the project's database read-only.
	PreviewDatabase bool `json:"previewDatabase,omitempty"`
	// Disk is the app's disk this deploy mounted, if it had one.
	Disk *AppDisk `json:"disk,omitempty"`
	// Report is how the deploy went: its pre-deploy command, why it did not become
	// healthy, and what became of the previous deploy (EXC-907). Only UpdateReport writes it.
	Report *DeployReport `json:"report,omitempty"`
	// EndedBy is why a deploy that was under way is aborted without having been a canary: EndedByPause, or empty.
	EndedBy string `json:"endedBy,omitempty"`
}

// DeployConfig is the full app config a deploy froze and rolled out: literal
// values as given, references and secrets as the pointers they are. It is
// never sent to the API — it is what a redeploy rolls out again unchanged.
type DeployConfig struct {
	Image           string         `json:"image"`
	Env             []EnvVar       `json:"env"`
	Port            int            `json:"port"`
	Internal        bool           `json:"internal,omitempty"`
	InternalPorts   []InternalPort `json:"internalPorts,omitempty"`
	Egress          string         `json:"egress,omitempty"`
	HealthCheckPath string         `json:"healthCheckPath,omitempty"`
	Args            []string       `json:"args,omitempty"`
	// PreDeployCommand and the two timeouts are frozen with the deploy, so a redeploy of it runs the same way.
	PreDeployCommand        []string `json:"preDeployCommand,omitempty"`
	PreDeployTimeoutSeconds int      `json:"preDeployTimeoutSeconds,omitempty"`
	DeployTimeoutSeconds    int      `json:"deployTimeoutSeconds,omitempty"`
	// DeployStrategy and StandbyMinutes are frozen too, so a redeploy repeats how it was rolled out (EXC-918).
	DeployStrategy string `json:"deployStrategy,omitempty"`
	StandbyMinutes int    `json:"standbyMinutes,omitempty"`
	// CanaryPercent and CanaryHoldMinutes are frozen with the strategy (EXC-919).
	CanaryPercent     int             `json:"canaryPercent,omitempty"`
	CanaryHoldMinutes int             `json:"canaryHoldMinutes,omitempty"`
	Replicas          int             `json:"replicas"`
	Tier              domain.TierType `json:"tier"`
	// ImagePull is how the pinned image is pulled, decided when the digest was
	// resolved (EXC-839): ImagePullPublic when an anonymous manifest request
	// succeeded, ImagePullCredentialed when the pull needs the project's
	// credentials. Empty on a deploy made before it existed or with pinning off.
	ImagePull string `json:"imagePull,omitempty"`
}

// The ImagePull modes. Only a public image may be reused from a node's cache:
// a credentialed one is checked with its registry on every pull.
const (
	ImagePullPublic       = "public"
	ImagePullCredentialed = "credentialed"
)

// ConfigFromApp freezes the app's current config into a deploy's config. The
// env slice is copied so a later edit to the app cannot reach back into an
// already-recorded deploy.
func ConfigFromApp(app *App) DeployConfig {
	env := make([]EnvVar, len(app.Env))
	copy(env, app.Env)
	return DeployConfig{
		Image:           app.Image,
		Env:             env,
		Port:            app.Port,
		Internal:        app.Internal,
		InternalPorts:   cloneInternalPorts(app.InternalPorts),
		Egress:          app.Egress,
		HealthCheckPath: app.HealthCheckPath,
		Args:            cloneArgs(app.Args),
		Replicas:        app.Replicas,
		Tier:            app.Tier,

		PreDeployCommand:        cloneArgs(app.PreDeployCommand),
		PreDeployTimeoutSeconds: app.PreDeployTimeoutSeconds,
		DeployTimeoutSeconds:    app.DeployTimeoutSeconds,
		DeployStrategy:          app.DeployStrategy,
		StandbyMinutes:          app.StandbyMinutes,
		CanaryPercent:           app.CanaryPercent,
		CanaryHoldMinutes:       app.CanaryHoldMinutes,
	}
}

// ToApp rebuilds a renderable App from a frozen config. Identity (id, project,
// name) comes from the app the deploy belongs to, never from the config,
// since a deploy freezes what runs, not who the app is.
func (c DeployConfig) ToApp(id, projectID, name string) *App {
	return &App{
		ID: id, ProjectID: projectID, Name: name,
		Image:           c.Image,
		Env:             c.Env,
		Port:            c.Port,
		Internal:        c.Internal,
		InternalPorts:   cloneInternalPorts(c.InternalPorts),
		Egress:          c.Egress,
		HealthCheckPath: c.HealthCheckPath,
		Args:            cloneArgs(c.Args),
		Replicas:        c.Replicas,
		Tier:            c.Tier,
		Status:          StatusFor(c.Replicas),

		PreDeployCommand:        cloneArgs(c.PreDeployCommand),
		PreDeployTimeoutSeconds: c.PreDeployTimeoutSeconds,
		DeployTimeoutSeconds:    c.DeployTimeoutSeconds,
		DeployStrategy:          c.DeployStrategy,
		StandbyMinutes:          c.StandbyMinutes,
		CanaryPercent:           c.CanaryPercent,
		CanaryHoldMinutes:       c.CanaryHoldMinutes,
	}
}

// ToAppOf is ToApp for an app that already exists, under name: it stays what the app is, so a pull request's preview
// is still a preview when its deploy is rendered (EXC-660).
func (c DeployConfig) ToAppOf(app *App, name string) *App {
	target := c.ToApp(app.ID, app.ProjectID, name)
	target.PreviewOf = app.PreviewOf
	target.PreviewDatabase = app.PreviewDatabase
	return target
}

// Where a deploy was asked for: Studio, the API (CI or a script holding a
// token), the image watcher noticing that the app's tag moved, or the
// platform's own build of a pushed commit (EXC-547).
const (
	DeploySourceStudio       = "studio"
	DeploySourceAPI          = "api"
	DeploySourceImageWatcher = "image-watcher"
	DeploySourceGitBuild     = "git-build"
)

func IsDeploySource(source string) bool {
	return source == DeploySourceStudio || source == DeploySourceAPI || source == DeploySourceImageWatcher ||
		source == DeploySourceGitBuild
}

// DeployOrigin is who asked for a deploy, from where, and the commit the
// caller says the image was built from.
type DeployOrigin struct {
	Actor     string
	Source    string
	CommitSHA string
}

var commitSHA = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// ValidateCommitSHA accepts an abbreviated or full git object id; empty means none was given.
func ValidateCommitSHA(sha string) error {
	if sha != "" && !commitSHA.MatchString(sha) {
		return errors.New("commitSha must be 7 to 64 lowercase hex characters")
	}
	return nil
}

// PinImage names the image's repository at exactly digest, whatever tag or
// digest image named before.
func PinImage(image, digest string) string {
	name, _, hasDigest := strings.Cut(image, "@")
	if !hasDigest {
		if colon := strings.LastIndex(name, ":"); colon > strings.LastIndex(name, "/") {
			name = name[:colon]
		}
	}
	return name + "@" + digest
}

type Deploy struct {
	ID        string     `json:"id"`
	AppID     string     `json:"appId"`
	ProjectID string     `json:"projectId"`
	Revision  int        `json:"revision"`
	Image     string     `json:"image"`
	Spec      DeploySpec `json:"spec"`
	// ImageRef is the reference the caller named, when Image pins it to Digest.
	ImageRef  string `json:"imageRef,omitempty"`
	Digest    string `json:"digest,omitempty"`
	Source    string `json:"source,omitempty"`
	CommitSHA string `json:"commitSha,omitempty"`
	// Config never reaches the API response: it is marshaled directly by the
	// store, not through this struct's JSON tags.
	Config     DeployConfig `json:"-"`
	RedeployOf string       `json:"redeployOf,omitempty"`
	// SettingsNote, on a redeploy that is the newest deploy, says that the app's settings name another version (EXC-1624).
	// It is worked out when the deploy is answered and never stored.
	SettingsNote  string     `json:"settingsNote,omitempty"`
	Kind          string     `json:"kind"`
	Status        string     `json:"status"`
	FailureReason string     `json:"failureReason,omitempty"`
	CreatedBy     string     `json:"createdBy"`
	CreatedAt     time.Time  `json:"createdAt"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
	// Claimed says some replica has claimed this deploy's watch (set by ListUnfinished only):
	// a deploy never claimed was left by a replica from before claims, which keeps the old time-based grace.
	Claimed bool `json:"-"`
	// ImagePorts are the ports the deploy's image names, known only to the process that read the image for this deploy.
	ImagePorts []int32 `json:"-"`
	// Fenced, set on the copy a watch works on, says that watch lost its claim: it must write nothing more.
	Fenced func() bool `json:"-"`
}

// SlotDeployID is the id the copies of this deploy carry in the cluster. A switch back records a new entry
// for the version it sends traffic to, but that version's copies keep the id of the deploy that made them.
func (d *Deploy) SlotDeployID() string {
	report := d.Spec.Report
	if report != nil && report.Strategy != nil && report.Strategy.SwitchedBackAt != nil && d.RedeployOf != "" {
		return d.RedeployOf
	}
	return d.ID
}

// WithConfig is the app as it is when it runs config: every setting a deploy freezes follows the config,
// while the app's identity, status, disk and version stay.
func (a *App) WithConfig(config DeployConfig) *App {
	followed := config.ToApp(a.ID, a.ProjectID, a.Name)
	merged := *a
	merged.Image, merged.Env, merged.Port, merged.Internal = followed.Image, followed.Env, followed.Port, followed.Internal
	merged.InternalPorts, merged.Egress, merged.HealthCheckPath = followed.InternalPorts, followed.Egress, followed.HealthCheckPath
	merged.Args, merged.Replicas, merged.Tier = followed.Args, followed.Replicas, followed.Tier
	merged.PreDeployCommand, merged.PreDeployTimeoutSeconds = followed.PreDeployCommand, followed.PreDeployTimeoutSeconds
	merged.DeployTimeoutSeconds, merged.DeployStrategy, merged.StandbyMinutes = followed.DeployTimeoutSeconds, followed.DeployStrategy, followed.StandbyMinutes
	merged.CanaryPercent, merged.CanaryHoldMinutes = followed.CanaryPercent, followed.CanaryHoldMinutes
	return &merged
}

// EnvSummaries lists names and kinds only, never values.
func EnvSummaries(env []EnvVar) []EnvSummary {
	out := make([]EnvSummary, len(env))
	for i, v := range env {
		out[i] = EnvSummary{Name: v.Name, Kind: v.Kind}
	}
	return out
}
