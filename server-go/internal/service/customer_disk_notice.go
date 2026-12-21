package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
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
	// diskMailGiveUp is the age after which an unsent notice is dropped, and diskFlushBudget bounds one mail pass.
	diskMailGiveUp  = 24 * time.Hour
	diskFlushBudget = 2 * time.Minute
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

// DiskMailLog remembers, across restarts and leader changes, which notices have been mailed.
type DiskMailLog interface {
	// Sent says, for each alert id, whether its mail has been sent (or given up).
	Sent(ctx context.Context, alertIDs []string) (map[string]bool, error)
	// MarkSent records that the alert's mail is done.
	MarkSent(ctx context.Context, alertID string) error
}

// CustomerDiskNotices tells a project's owners and admins, by mail and by a project alert Studio
// shows, that its database disk is 80% and 90% full and that backup files are not being uploaded
// (EXC-1060). Until now only the platform's admins heard of an upload that failed, and a customer's
// database stopped on a full disk with no word. The disk figure is the volume's own, so it counts
// the customer's data and the WAL files waiting for upload (both live on the database volume).
//
// Disk and Uploads only open and close project alerts: each level is one alert that opens when
// crossed and closes five points lower. The mail is a separate pass (Flush), once per metrics tick:
// every open notice that the DiskMailLog does not list as sent is mailed to the org's owners and
// admins, so a restart or a new leader sends what was not sent and never what was. A mail that
// fails is retried with a growing wait, by time and not by how often the loop calls, and given up
// after a day (a notice that old would only be noise).
type CustomerDiskNotices struct {
	alerts    *AlertingService
	instances storage.InstanceStore
	audience  OverBudgetAudience
	sender    email.Sender
	log       DiskMailLog
	cfg       DiskNoticeConfig
	now       func() time.Time
	running   atomic.Bool
	mu        sync.Mutex
	tries     map[string]*diskTries
}

// diskTries is what one notice's mail has done so far in this process.
type diskTries struct {
	count   int
	next    time.Time
	reached map[string]bool
}

// NewCustomerDiskNotices builds the notifier. A nil audience, sender or log leaves only the project alert.
func NewCustomerDiskNotices(alerts *AlertingService, instances storage.InstanceStore, audience OverBudgetAudience, sender email.Sender, log DiskMailLog, cfg DiskNoticeConfig) *CustomerDiskNotices {
	cfg.StudioURL = strings.TrimRight(cfg.StudioURL, "/")
	return &CustomerDiskNotices{alerts: alerts, instances: instances, audience: audience, sender: sender, log: log, cfg: cfg,
		now: time.Now, tries: map[string]*diskTries{}}
}

// Disk takes one reading of how full the project's database disk is, in percent.
func (n *CustomerDiskNotices) Disk(_ context.Context, inst *domain.DatabaseInstance, percent float64) {
	n.track(inst, diskWarnMetric, percent, diskWarnAt, diskWarningSeverity)
	n.track(inst, diskCriticalMetric, percent, diskCriticalAt, alertSeverityCritical)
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
func (n *CustomerDiskNotices) Uploads(_ context.Context, inst *domain.DatabaseInstance, problem UploadProblem, breached bool) {
	n.alerts.Track(inst.ProjectID, uploadsMetric+string(problem), breached, func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf("%s%s-%s-%d", uploadsMetric, problem, inst.ProjectID, time.Now().UnixNano()),
			Severity: alertSeverityCritical,
			Message:  uploadsMessage(problem),
		}
	})
}

// Reconcile closes every open upload warning of one kind whose project is not still failing. keep holds
// the namespaces that are still failing, or that the check could not look at this time; a project that
// no longer exists is closed, and one whose record cannot be read is left as it is.
func (n *CustomerDiskNotices) Reconcile(_ context.Context, problem UploadProblem, keep map[string]bool) {
	metric := uploadsMetric + string(problem)
	for _, open := range n.alerts.GetActiveAlerts() {
		if open.ProjectID == "" || open.Metric != metric {
			continue
		}
		inst, err := n.instances.FindByProjectID(open.ProjectID)
		switch {
		case err != nil:
			log.Printf("customer disk notice: project %s: %v", open.ProjectID, err)
		case inst == nil || !keep[inst.Namespace]:
			n.alerts.Track(open.ProjectID, metric, false, nil)
		}
	}
}

func uploadsMessage(problem UploadProblem) string {
	if problem == UploadsWaiting {
		return "Backup files are waiting to be uploaded faster than they leave. They pile up on the database disk, and a full disk stops the database. Your data is safe; the backups behind the waiting files are not yet in storage"
	}
	return "Backups of this database cannot be uploaded. The files waiting to be uploaded pile up on the database disk, and a full disk stops the database. Your data is safe; point-in-time recovery stops at the last upload"
}

// diskContents is what fills the volume besides the data: a Postgres disk holds the WAL files waiting
// for upload, a MySQL disk its binary logs.
func diskContents(inst *domain.DatabaseInstance) string {
	if inst.DBType == domain.MySQL {
		return "your data and the binary logs kept on it"
	}
	return "your data and the files waiting to be uploaded as backups"
}

func (n *CustomerDiskNotices) isOpen(projectID, metric string) bool {
	for _, open := range n.alerts.GetActiveAlertsForProject(projectID) {
		if open.Metric == metric {
			return true
		}
	}
	return false
}

// FlushAsync runs the mail pass beside the caller, so a mailer that does not answer never holds the
// metrics loop; a pass still running makes this a no-op.
func (n *CustomerDiskNotices) FlushAsync(ctx context.Context) {
	if !n.running.CompareAndSwap(false, true) {
		return
	}
	detached := context.WithoutCancel(ctx)
	go func() {
		defer n.running.Store(false)
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("ERROR: customer disk notice: mail pass panicked: %v", recovered)
			}
		}()
		n.Flush(detached)
	}()
}

// Flush mails every open notice not yet sent, within one overall limit.
func (n *CustomerDiskNotices) Flush(ctx context.Context) {
	if n.audience == nil || n.sender == nil || n.log == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, diskFlushBudget)
	defer cancel()
	open := n.openNotices()
	ids := make([]string, len(open))
	for i, alert := range open {
		ids[i] = alert.ID
	}
	sent, err := n.log.Sent(ctx, ids)
	if err != nil {
		log.Printf("customer disk notice: read what was sent: %v", err)
		return
	}
	critical := map[string]bool{}
	for _, alert := range open {
		if alert.Metric == diskCriticalMetric {
			critical[alert.ProjectID] = true
		}
	}
	live := map[string]bool{}
	for _, alert := range open {
		live[alert.ID] = true
		if sent[alert.ID] || ctx.Err() != nil {
			continue
		}
		n.deliver(ctx, alert, critical[alert.ProjectID])
	}
	n.forgetClosed(live)
}

// openNotices are the open project alerts this notifier raised, oldest first.
func (n *CustomerDiskNotices) openNotices() []domain.Alert {
	var out []domain.Alert
	for _, alert := range n.alerts.GetActiveAlerts() {
		if alert.ProjectID != "" && (strings.HasPrefix(alert.Metric, "disk.usage.") || strings.HasPrefix(alert.Metric, uploadsMetric)) {
			out = append(out, alert)
		}
	}
	return out
}

func (n *CustomerDiskNotices) forgetClosed(live map[string]bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id := range n.tries {
		if !live[id] {
			delete(n.tries, id)
		}
	}
}

// deliver mails one notice, or settles it without a mail: one older than a day, one for a project that
// is gone or has nobody to tell, and the 80% notice when the 90% one speaks for it.
func (n *CustomerDiskNotices) deliver(ctx context.Context, alert domain.Alert, criticalOpen bool) {
	if alert.Timestamp != nil && n.now().Sub(alert.Timestamp.Time) > diskMailGiveUp {
		log.Printf("customer disk notice: project %s: giving up on a mail %s old", alert.ProjectID, n.now().Sub(alert.Timestamp.Time).Round(time.Minute))
		n.settle(ctx, alert)
		return
	}
	if alert.Metric == diskWarnMetric && criticalOpen {
		n.settle(ctx, alert)
		return
	}
	tries := n.triesOf(alert.ID)
	if n.now().Before(tries.next) {
		return
	}
	inst, err := n.instances.FindByProjectID(alert.ProjectID)
	if err != nil {
		n.backoff(tries, err)
		return
	}
	if inst == nil {
		n.settle(ctx, alert)
		return
	}
	_, recipients, err := n.audience.OrgAudience(ctx, inst.OrgID)
	if err != nil {
		n.backoff(tries, err)
		return
	}
	if len(recipients) == 0 {
		log.Printf("customer disk notice: project %s: no owner or admin with a verified email; the warning is in Studio only", alert.ProjectID)
		n.settle(ctx, alert)
		return
	}
	if failed := n.sendAll(ctx, inst, alert, recipients, tries); failed != nil {
		n.backoff(tries, failed)
		return
	}
	n.settle(ctx, alert)
}

func (n *CustomerDiskNotices) sendAll(ctx context.Context, inst *domain.DatabaseInstance, alert domain.Alert, recipients []string, tries *diskTries) error {
	var failures []error
	for _, recipient := range recipients {
		if tries.reached[recipient] {
			continue
		}
		sendCtx, cancel := context.WithTimeout(ctx, adminMailTimeout)
		_, err := n.sender.Send(sendCtx, n.message(inst, alert, recipient))
		cancel()
		if err != nil {
			failures = append(failures, err)
			continue
		}
		tries.reached[recipient] = true
	}
	return errors.Join(failures...)
}

// settle records the notice as done; a record that cannot be written leaves it to the next pass.
func (n *CustomerDiskNotices) settle(ctx context.Context, alert domain.Alert) {
	if err := n.log.MarkSent(ctx, alert.ID); err != nil {
		log.Printf("customer disk notice: record the mail of %s as sent: %v", alert.ID, err)
	}
}

func (n *CustomerDiskNotices) triesOf(id string) *diskTries {
	n.mu.Lock()
	defer n.mu.Unlock()
	tries := n.tries[id]
	if tries == nil {
		tries = &diskTries{reached: map[string]bool{}}
		n.tries[id] = tries
	}
	return tries
}

// backoff waits one minute after the first failure and doubles up to half an hour.
func (n *CustomerDiskNotices) backoff(tries *diskTries, cause error) {
	tries.count++
	wait := min(time.Minute<<min(tries.count-1, 5), 30*time.Minute)
	tries.next = n.now().Add(wait)
	log.Printf("customer disk notice: mail failed (attempt %d, next in %s): %v", tries.count, wait, cause)
}

func (n *CustomerDiskNotices) message(inst *domain.DatabaseInstance, alert domain.Alert, recipient string) email.Message {
	return email.Message{
		To: []string{recipient}, From: n.cfg.From, FromName: n.cfg.FromName, ReplyTo: n.cfg.SupportEmail,
		Subject: diskSubject(inst, alert), TextBody: n.body(inst, alert),
		Tags:           map[string]string{"kind": "database-disk"},
		IdempotencyKey: fmt.Sprintf("database-disk/%s/%s", alert.ID, recipient),
	}
}

func diskSubject(inst *domain.DatabaseInstance, alert domain.Alert) string {
	name := cleanName(inst.ProjectName)
	switch {
	case strings.HasPrefix(alert.Metric, uploadsMetric):
		return fmt.Sprintf("Backups of your database %q are not being uploaded", name)
	case alert.Metric == diskCriticalMetric:
		return fmt.Sprintf("Your database %q disk is over 90%% full", name)
	}
	return fmt.Sprintf("Your database %q disk is over 80%% full", name)
}

func (n *CustomerDiskNotices) body(inst *domain.DatabaseInstance, alert domain.Alert) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nProject %q: %s.\n\n", cleanName(inst.ProjectName), alert.Message)
	if alert.Value != nil {
		fmt.Fprintf(&b, "The disk is %.0f%% full now.\n\n", *alert.Value)
	}
	b.WriteString("What to do\nDelete data you no longer need, or move the database to a plan with a bigger disk. ")
	b.WriteString("Deleting only helps while the database is running: on a full disk it stops.\n")
	if n.cfg.StudioURL != "" {
		fmt.Fprintf(&b, "See it in Studio: %s/project/%s\n", n.cfg.StudioURL, inst.ProjectID)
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
	// Reconcile closes the open warnings of one kind whose namespace is not in keep.
	Reconcile(ctx context.Context, problem UploadProblem, keep map[string]bool)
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

// reconcile closes the project warnings of one kind for every namespace not in keep.
func (c *customerLink) reconcile(ctx context.Context, problem UploadProblem, keep map[string]bool) {
	if c != nil && c.notices != nil {
		c.notices.Reconcile(ctx, problem, keep)
	}
}
