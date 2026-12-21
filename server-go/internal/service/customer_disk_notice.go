package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	diskWarningSeverity = "WARNING"
	diskAlertIDFormat   = "%s-%s-%d"
	diskWarnMetric      = "disk.usage.80"
	diskCriticalMetric  = "disk.usage.90"
	uploadsMetric       = "uploads."
	// diskWarnAt and diskCriticalAt are the shares of the disk at which the owners are told; a level
	// closes five points below, so a figure hovering at a line is one notice, not one per crossing.
	diskWarnAt     = 80.0
	diskCriticalAt = 90.0
	diskCloseGap   = 5.0
	// diskMailAttempts bounds how many passes retry a mail that could not be sent.
	diskMailAttempts = 12
)

// UploadProblem is why a database's backup files are not reaching the object store.
type UploadProblem string

const (
	// UploadsFailing: CloudNativePG reports that archiving has failed for a while.
	UploadsFailing UploadProblem = "failing"
	// UploadsWaiting: more files wait for upload than the disk can spare, whatever archiving says.
	UploadsWaiting UploadProblem = "waiting"
)

// DiskNoticeConfig is what the mail needs from configuration.
type DiskNoticeConfig struct {
	From, FromName string
	// SupportEmail is the reply-to; empty leaves none.
	SupportEmail string
	// StudioURL is the Studio origin the mail links the project on.
	StudioURL string
}

// CustomerDiskNotices tells a project's owners and admins, by mail and by a project alert Studio
// shows, that its database disk is 80% and 90% full and that backup files are not being uploaded
// (EXC-1060). Until now only the platform's admins heard of an upload that failed, and a customer's
// database stopped on a full disk with no word. The disk figure is the volume's own, so it counts
// the customer's data and the WAL files waiting for upload (both live on the database volume).
// Each level is one project alert that opens when crossed and closes five points lower; the mail
// goes out when the alert opens, once, and a mail that cannot be sent is retried on later passes.
// A restart does not repeat it: the open alert is in the platform database.
type CustomerDiskNotices struct {
	alerts   *AlertingService
	audience OverBudgetAudience
	sender   email.Sender
	cfg      DiskNoticeConfig
	mu       sync.Mutex
	unsent   map[string]*diskMail
}

// diskMail is one notice not yet sent to everyone it names.
type diskMail struct {
	inst       *domain.DatabaseInstance
	alert      domain.Alert
	recipients []string
	attempts   int
}

// NewCustomerDiskNotices builds the notifier. A nil audience or sender leaves only the project alert.
func NewCustomerDiskNotices(alerts *AlertingService, audience OverBudgetAudience, sender email.Sender, cfg DiskNoticeConfig) *CustomerDiskNotices {
	cfg.StudioURL = strings.TrimRight(cfg.StudioURL, "/")
	return &CustomerDiskNotices{alerts: alerts, audience: audience, sender: sender, cfg: cfg, unsent: map[string]*diskMail{}}
}

// Disk takes one reading of how full the project's database disk is, in percent.
func (n *CustomerDiskNotices) Disk(ctx context.Context, inst *domain.DatabaseInstance, percent float64) {
	n.retry(ctx)
	warn := n.track(inst, diskWarnMetric, percent, diskWarnAt, diskWarningSeverity)
	critical := n.track(inst, diskCriticalMetric, percent, diskCriticalAt, alertSeverityCritical)
	switch {
	case critical.Raised != nil:
		n.tell(ctx, inst, *critical.Raised)
	case warn.Raised != nil:
		n.tell(ctx, inst, *warn.Raised)
	}
}

func (n *CustomerDiskNotices) track(inst *domain.DatabaseInstance, metric string, percent, at float64, severity string) AlertChange {
	breached := percent >= at || (percent >= at-diskCloseGap && n.isOpen(inst.ProjectID, metric))
	return n.alerts.Track(inst.ProjectID, metric, breached, func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, metric, inst.ProjectID, time.Now().UnixNano()),
			Severity: severity, Value: &percent, Threshold: float64Ptr(at),
			Message: fmt.Sprintf("The database disk is %.0f%% full, counting %s. At 100%% the database stops", percent, diskContents(inst)),
		}
	})
}

// Uploads takes one reading of whether the project's backup files are reaching the object store.
func (n *CustomerDiskNotices) Uploads(ctx context.Context, inst *domain.DatabaseInstance, problem UploadProblem, breached bool) {
	n.retry(ctx)
	change := n.alerts.Track(inst.ProjectID, uploadsMetric+string(problem), breached, func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf("%s%s-%s-%d", uploadsMetric, problem, inst.ProjectID, time.Now().UnixNano()),
			Severity: alertSeverityCritical,
			Message:  uploadsMessage(problem),
		}
	})
	if change.Raised != nil {
		n.tell(ctx, inst, *change.Raised)
	}
}

// diskContents is what fills the volume besides the data: a Postgres disk holds the WAL files waiting
// for upload, a MySQL disk its binary logs.
func diskContents(inst *domain.DatabaseInstance) string {
	if inst.DBType == domain.MySQL {
		return "your data and the binary logs kept on it"
	}
	return "your data and the files waiting to be uploaded as backups"
}

func uploadsMessage(problem UploadProblem) string {
	if problem == UploadsWaiting {
		return "Backup files are waiting to be uploaded faster than they leave. They pile up on the database disk, and a full disk stops the database. Your data is safe; the backups behind the waiting files are not yet in storage"
	}
	return "Backups of this database cannot be uploaded. The files waiting to be uploaded pile up on the database disk, and a full disk stops the database. Your data is safe; point-in-time recovery stops at the last upload"
}

func (n *CustomerDiskNotices) isOpen(projectID, metric string) bool {
	for _, open := range n.alerts.GetActiveAlertsForProject(projectID) {
		if open.Metric == metric {
			return true
		}
	}
	return false
}

// tell mails everyone who may be told of the alert. The alert already stands; a failure here only
// queues a retry.
func (n *CustomerDiskNotices) tell(ctx context.Context, inst *domain.DatabaseInstance, alert domain.Alert) {
	if n.audience == nil || n.sender == nil {
		return
	}
	_, recipients, err := n.audience.OrgAudience(ctx, inst.OrgID)
	if err != nil {
		log.Printf("customer disk notice: project %s: read who to tell: %v", inst.ProjectID, err)
		n.queue(inst, alert, nil)
		return
	}
	if len(recipients) == 0 {
		log.Printf("customer disk notice: project %s: no owner or admin with a verified email; the warning is in Studio only", inst.ProjectID)
		return
	}
	n.queue(inst, alert, recipients)
	n.retry(ctx)
}

func (n *CustomerDiskNotices) queue(inst *domain.DatabaseInstance, alert domain.Alert, recipients []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.unsent[alert.ID] = &diskMail{inst: inst, alert: alert, recipients: recipients}
}

// retry sends what is still unsent, to the people not yet reached, a bounded number of passes.
func (n *CustomerDiskNotices) retry(ctx context.Context) {
	n.mu.Lock()
	pending := make([]*diskMail, 0, len(n.unsent))
	for _, mail := range n.unsent {
		pending = append(pending, mail)
	}
	n.mu.Unlock()
	for _, mail := range pending {
		n.attempt(ctx, mail)
	}
}

func (n *CustomerDiskNotices) attempt(ctx context.Context, mail *diskMail) {
	sendCtx, cancel := context.WithTimeout(ctx, adminMailTimeout)
	defer cancel()
	var failures []error
	if mail.recipients == nil {
		_, recipients, err := n.audience.OrgAudience(sendCtx, mail.inst.OrgID)
		if err != nil {
			failures = append(failures, err)
		} else if len(recipients) == 0 {
			n.done(mail)
			return
		}
		mail.recipients = recipients
	}
	var remaining []string
	for _, recipient := range mail.recipients {
		if _, err := n.sender.Send(sendCtx, n.message(mail, recipient)); err != nil {
			failures = append(failures, err)
			remaining = append(remaining, recipient)
		}
	}
	mail.recipients = remaining
	mail.attempts++
	switch {
	case len(failures) == 0:
		n.done(mail)
	case mail.attempts >= diskMailAttempts:
		log.Printf("customer disk notice: project %s: giving up on the mail after %d passes: %v", mail.inst.ProjectID, mail.attempts, errors.Join(failures...))
		n.done(mail)
	}
}

func (n *CustomerDiskNotices) done(mail *diskMail) {
	n.mu.Lock()
	delete(n.unsent, mail.alert.ID)
	n.mu.Unlock()
}

func (n *CustomerDiskNotices) message(mail *diskMail, recipient string) email.Message {
	return email.Message{
		To: []string{recipient}, From: n.cfg.From, FromName: n.cfg.FromName, ReplyTo: n.cfg.SupportEmail,
		Subject: diskSubject(mail), TextBody: n.body(mail),
		Tags:           map[string]string{"kind": "database-disk"},
		IdempotencyKey: fmt.Sprintf("database-disk/%s/%s", mail.alert.ID, recipient),
	}
}

func diskSubject(mail *diskMail) string {
	name := cleanName(mail.inst.ProjectName)
	switch {
	case strings.HasPrefix(mail.alert.Metric, uploadsMetric):
		return fmt.Sprintf("Backups of your database %q are not being uploaded", name)
	case mail.alert.Metric == diskCriticalMetric:
		return fmt.Sprintf("Your database %q disk is over 90%% full", name)
	}
	return fmt.Sprintf("Your database %q disk is over 80%% full", name)
}

func (n *CustomerDiskNotices) body(mail *diskMail) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nProject %q: %s.\n\n", cleanName(mail.inst.ProjectName), mail.alert.Message)
	if mail.alert.Value != nil {
		fmt.Fprintf(&b, "The disk is %.0f%% full now.\n\n", *mail.alert.Value)
	}
	b.WriteString("What to do\nDelete data you no longer need, or move the database to a plan with a bigger disk. ")
	b.WriteString("Deleting only helps while the database is running: on a full disk it stops.\n")
	if n.cfg.StudioURL != "" {
		fmt.Fprintf(&b, "See it in Studio: %s/project/%s\n", n.cfg.StudioURL, mail.inst.ProjectID)
	}
	b.WriteString("\nWe send each of these once when the level is crossed, not on every check.\n" + mailSignOff)
	return b.String()
}

// SetDiskNotices tells the project's owners of a filling disk from every sample of it.
func (s *MetricsService) SetDiskNotices(notices *CustomerDiskNotices) { s.diskNotices = notices }

func (s *MetricsService) tellCustomerOfDisk(ctx context.Context, inst *domain.DatabaseInstance, metrics *domain.DatabaseMetrics) {
	if s.diskNotices != nil && metrics != nil && metrics.DiskUsagePercent != nil {
		s.diskNotices.Disk(ctx, inst, *metrics.DiskUsagePercent)
	}
}

// CustomerUploads takes readings of whether a project's backup files reach the object store.
type CustomerUploads interface {
	Uploads(ctx context.Context, inst *domain.DatabaseInstance, problem UploadProblem, breached bool)
}

// ProjectsByNamespace maps the namespace of each Kubernetes Postgres project to the project.
type ProjectsByNamespace func(ctx context.Context) (map[string]*domain.DatabaseInstance, error)

// ProjectsOfNamespaces reads the projects in store by namespace.
func ProjectsOfNamespaces(store storage.InstanceStore) ProjectsByNamespace {
	return func(context.Context) (map[string]*domain.DatabaseInstance, error) {
		instances, err := store.FindAll()
		if err != nil {
			return nil, fmt.Errorf(listProjectsFailed, err)
		}
		byNamespace := map[string]*domain.DatabaseInstance{}
		for _, inst := range instances {
			if hasCluster(inst) && inst.DeploymentMode != domain.ModeDocker {
				byNamespace[inst.Namespace] = inst
			}
		}
		return byNamespace, nil
	}
}

// customerLink is what the upload monitors hold to reach a project's owners.
type customerLink struct {
	notices  CustomerUploads
	projects ProjectsByNamespace
	mu       sync.Mutex
	read     time.Time
	cached   map[string]*domain.DatabaseInstance
}

// customerProjectsFor is how long the project list is reused: a pass asks per cluster.
const customerProjectsFor = 30 * time.Second

func (c *customerLink) byNamespace(ctx context.Context) (map[string]*domain.DatabaseInstance, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached != nil && time.Since(c.read) < customerProjectsFor {
		return c.cached, nil
	}
	read, err := c.projects(ctx)
	if err != nil {
		return nil, err
	}
	c.cached, c.read = read, time.Now()
	return read, nil
}

// tell passes one reading on to the project of namespace; a namespace with no project, or a project
// list that cannot be read, tells nobody and changes nothing.
func (c *customerLink) tell(ctx context.Context, namespace string, problem UploadProblem, breached bool) {
	if c == nil || c.notices == nil || c.projects == nil {
		return
	}
	byNamespace, err := c.byNamespace(ctx)
	if err != nil {
		log.Printf("customer disk notice: %v", err)
		return
	}
	if inst := byNamespace[namespace]; inst != nil {
		c.notices.Uploads(ctx, inst, problem, breached)
	}
}
