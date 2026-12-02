package abuse

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// AuditActionEnvCodeRefused is the audit action written when an environment that loads outside code is refused.
const AuditActionEnvCodeRefused = "app.refused.env_code"

// AuditActionEnvCodeStopped is written when a running app is stopped because its stored environment loads outside code.
const AuditActionEnvCodeStopped = "app.stopped.env_code"

// AuditActionEnvCodeStopFailed is written when stopping such an app failed; it is still running.
const AuditActionEnvCodeStopFailed = "app.stop_failed.env_code"

// AuditActionEnvCodeHeldBack is written when the circuit breaker left such an app running for a person to review.
const AuditActionEnvCodeHeldBack = "app.held_back.env_code"

// AuditActionProxyRefused is the audit action written when an app is refused as a proxy.
const AuditActionProxyRefused = "app.refused.proxy"

// ErrProxyApp is what a refused app's error matches; handlers answer it 403.
var ErrProxyApp = errors.New("this app looks like a proxy or VPN node")

// ProxyRefusal is the refusal with what matched, for the caller's message.
type ProxyRefusal struct{ Finding Finding }

// Error stays generic on purpose: naming the signature or variables would teach
// how to get past the rule. Finding.Reason goes to the audit entry only.
func (e *ProxyRefusal) Error() string {
	return ErrProxyApp.Error() + ". Running proxies, VPNs or traffic relays is not allowed; if this is a mistake, contact support"
}

func (e *ProxyRefusal) Unwrap() error { return ErrProxyApp }

// AuditWriter is the audit sink a refusal is recorded in.
type AuditWriter interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// AppSubject is what is known of an app at the point it is created, changed or deployed.
type AppSubject struct {
	ProjectID, AppID, Name, Image string
	// EnvNames are variable names; the proxy rules read names only.
	EnvNames []string
	// EnvValues are the literal values, read only to refuse environments that load code from outside the image.
	// A secret or a reference has no value here. Values are never stored or logged.
	EnvValues map[string]string
	// Args and PreDeploy replace the image's command; they are read only for loader flags that point outside the image.
	Args, PreDeploy []string
	// OpaqueEnv are the variables whose value comes from a secret or a reference and cannot be read here.
	OpaqueEnv []string
	// DiskMounts are where the app's disk is mounted: anything written there is outside the image.
	DiskMounts []string
	Actor      string
	// Surface names where the request came in: create, update, secret, deploy or template.
	Surface string
}

// AppGuard refuses proxy apps while features.ProxyBlock is on, and images from blocked registries always.
type AppGuard struct {
	flags features.Flags
	audit AuditWriter
	sink  CodeLoadSink
}

// CodeLoadSighting is an environment that loads outside code, for a person to review.
type CodeLoadSighting struct {
	Subject   AppSubject
	Variables []string
}

// CodeLoadSink is told of each refused environment; it must not block or fail the refusal.
type CodeLoadSink interface {
	CodeLoadSeen(ctx context.Context, sighting CodeLoadSighting)
}

// WithCodeLoadSink sets where a refused environment is reported for review.
func (g *AppGuard) WithCodeLoadSink(sink CodeLoadSink) *AppGuard {
	g.sink = sink
	return g
}

// NewAppGuard: a nil audit still refuses, it only records nothing.
func NewAppGuard(flags features.Flags, audit AuditWriter) *AppGuard {
	return &AppGuard{flags: flags, audit: audit}
}

// Check returns a *ProxyRefusal for a proxy app and nil otherwise. A nil guard allows everything.
func (g *AppGuard) Check(ctx context.Context, subject AppSubject) error {
	if g == nil {
		return nil
	}
	if variables := CodeLoadVariablesOf(subject); len(variables) > 0 {
		g.recordCodeLoad(ctx, subject, variables)
		return &CodeLoadRefusal{Variables: variables}
	}
	if BlockedRegistry(subject.Image) {
		g.recordRegistry(ctx, subject)
		return &RegistryRefusal{Host: imageRegistryHost(subject.Image)}
	}
	if !features.Enabled(ctx, g.flags, features.ProxyBlock) {
		return nil
	}
	finding := FindProxy(subject.Image, subject.Name, subject.EnvNames)
	if finding == nil {
		return nil
	}
	g.record(ctx, subject, *finding)
	return &ProxyRefusal{Finding: *finding}
}

func (g *AppGuard) record(ctx context.Context, subject AppSubject, finding Finding) {
	if g.audit == nil {
		return
	}
	now := time.Now().UTC()
	details := fmt.Sprintf("surface=%s name=%q image=%q %s", subject.Surface, subject.Name, subject.Image, finding.Reason())
	entry := &domain.AuditEntry{
		UserID: subject.Actor, Action: AuditActionProxyRefused, Resource: "app", ResourceID: subject.AppID,
		ProjectID: subject.ProjectID, Details: strings.TrimSpace(details), Timestamp: &now,
	}
	if err := g.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit of a refused proxy app in project %s: %v", subject.ProjectID, err)
	}
}

func (g *AppGuard) recordRegistry(ctx context.Context, subject AppSubject) {
	if g.audit == nil {
		return
	}
	now := time.Now().UTC()
	details := fmt.Sprintf("surface=%s name=%q image=%q", subject.Surface, subject.Name, subject.Image)
	entry := &domain.AuditEntry{
		UserID: subject.Actor, Action: AuditActionRegistryRefused, Resource: "app", ResourceID: subject.AppID,
		ProjectID: subject.ProjectID, Details: details, Timestamp: &now,
	}
	if err := g.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit of a refused registry in project %s: %v", subject.ProjectID, err)
	}
}

// recordCodeLoad audits the refusal by variable names, never values, and hands it to the review sink.
func (g *AppGuard) recordCodeLoad(ctx context.Context, subject AppSubject, variables []string) {
	if g.sink != nil {
		g.sink.CodeLoadSeen(ctx, CodeLoadSighting{Subject: subject, Variables: variables})
	}
	if g.audit == nil {
		return
	}
	now := time.Now().UTC()
	details := fmt.Sprintf("surface=%s name=%q image=%q variables=%s", subject.Surface, subject.Name, subject.Image, strings.Join(variables, ","))
	entry := &domain.AuditEntry{
		UserID: subject.Actor, Action: AuditActionEnvCodeRefused, Resource: "app", ResourceID: subject.AppID,
		ProjectID: subject.ProjectID, Details: details, Timestamp: &now,
	}
	if err := g.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit of a refused environment in project %s: %v", subject.ProjectID, err)
	}
}

// CodeLoadVariablesOf lists what in the subject loads code from outside the image: variable names, "args" or "preDeployCommand".
func CodeLoadVariablesOf(subject AppSubject) []string {
	writable := writableSet(subject.DiskMounts)
	found := codeLoadVariables(subject.EnvValues, writable)
	if commandLoadsCode(subject.Args, subject.EnvValues, subject.OpaqueEnv, writable) {
		found = append(found, "args")
	}
	if commandLoadsCode(subject.PreDeploy, subject.EnvValues, subject.OpaqueEnv, writable) {
		found = append(found, "preDeployCommand")
	}
	for _, name := range OpaqueCodeVariables(subject.OpaqueEnv) {
		if !slices.Contains(found, name) {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found
}
