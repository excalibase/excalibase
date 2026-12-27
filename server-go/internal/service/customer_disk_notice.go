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

	"github.com/excalibase/provisioning-poc/internal/config"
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
	// diskFlushBudget bounds one mail pass, diskReadBudget one read of a project's open alerts, diskPruneEvery
	// how often the mail log is pruned, and diskClaimRecheck how long a notice whose mail another leader holds
	// is left before it is looked at again.
	diskFlushBudget  = 2 * time.Minute
	diskReadBudget   = 10 * time.Second
	diskPruneEvery   = time.Hour
	diskClaimRecheck = 5 * time.Minute
	// diskStillAfter is the age from which a mail says the problem is still there.
	diskStillAfter = 24 * time.Hour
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
	// Claim takes the right to mail one alert to one recipient: true for the first caller, false for
	// every later one while the claim stands, so two leaders never mail the same person the same notice.
	Claim(ctx context.Context, alertID, recipient string) (bool, error)
	// Release gives a claim back, after a send that failed, so that the mail is not lost.
	Release(ctx context.Context, alertID, recipient string) error
	// Prune drops the records old enough to be of no use.
	Prune(ctx context.Context) error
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
// admins, so a restart or a new leader sends what was not sent and never what was. Each mail is claimed
// before it is sent and the claim is given back when the send fails, so two replicas that both think
// they lead mail once. A mail that fails is retried with a growing wait, by time and not by how often
// the loop calls. A notice that is still open after a day is mailed all the same, worded as still the
// case: a warning before the disk fills is never dropped. Only a notice that has closed is not mailed.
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
	prunedAt  time.Time
}

// diskTries is what one notice's mail has done so far in this process.
type diskTries struct {
	count   int
	next    time.Time
	reached map[string]bool
	// held names the recipients whose claim this process still holds, a release having failed.
	held map[string]bool
}

// NewCustomerDiskNotices builds the notifier. A nil audience, sender or log leaves only the project alert.
func NewCustomerDiskNotices(alerts *AlertingService, instances storage.InstanceStore, audience OverBudgetAudience, sender email.Sender, log DiskMailLog, cfg DiskNoticeConfig) *CustomerDiskNotices {
	cfg.StudioURL = strings.TrimRight(cfg.StudioURL, "/")
	return &CustomerDiskNotices{alerts: alerts, instances: instances, audience: audience, sender: sender, log: log, cfg: cfg,
		now: time.Now, tries: map[string]*diskTries{}}
}

// Disk takes one reading of how full the project's database disk is, in percent.
// The project's open alerts are read once, within diskReadBudget, for both levels; a table that cannot
// be read leaves every alert as it is.
func (n *CustomerDiskNotices) Disk(ctx context.Context, inst *domain.DatabaseInstance, percent float64) {
	n.disk(ctx, inst, percent, diskMessage)
}

// DataDisk is Disk for a database measured as its own data against its plan's disk. line is the size
// the files of one that was opened again over its plan's disk may reach, zero for any other: that one is
// told so, and not that it turns read-only at the plan's size.
func (n *CustomerDiskNotices) DataDisk(ctx context.Context, inst *domain.DatabaseInstance, percent float64, line int64) {
	if ctx.Err() != nil {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, diskReadBudget)
	open, err := n.alerts.OpenForProject(readCtx, inst.ProjectID)
	cancel()
	if err != nil {
		log.Printf(openAlertsUnread, inst.ProjectID, err)
		return
	}
	over := line > 0 && percent > diskOverPlanAt
	n.track(open, inst, diskOverPlanMetric, boolPercent(over, percent), diskOverPlanAt, diskWarningSeverity, overPlanMessage(line))
	if over {
		percent = 0 // the levels' words are not true of it: they close
	}
	n.track(open, inst, diskWarnMetric, percent, diskWarnAt, diskWarningSeverity, dataDiskMessage)
	n.track(open, inst, diskCriticalMetric, percent, diskCriticalAt, alertSeverityCritical, dataDiskMessage)
}

// boolPercent is percent while its alert applies, and nothing once it does not.
func boolPercent(applies bool, percent float64) float64 {
	if applies {
		return percent
	}
	return 0
}

const (
	diskOverPlanMetric = "disk.usage.100"
	diskOverPlanAt     = 100.0
)

func overPlanMessage(line int64) diskWords {
	return func(inst *domain.DatabaseInstance, _ float64) string {
		wayOut := biggerPlanWayOut
		if inst.Tier == domain.Standard || inst.Tier == domain.Enterprise {
			wayOut = largerDiskWayOut
		}
		remove, again := "Delete or drop what you do not need", secondOpening
		if inst.DocumentDB {
			remove, again = "Delete documents or drop collections you do not need", documentSecondOpening
		}
		return fmt.Sprintf("Your database is over your plan's disk size. Writing works as long as its files do not grow past %.1f GB. "+
			"%s, or %s. "+again, float64(line)/float64(bytesPerGiB), remove, wayOut)
	}
}

func (n *CustomerDiskNotices) disk(ctx context.Context, inst *domain.DatabaseInstance, percent float64, message diskWords) {
	if ctx.Err() != nil {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, diskReadBudget)
	open, err := n.alerts.OpenForProject(readCtx, inst.ProjectID)
	cancel()
	if err != nil {
		log.Printf(openAlertsUnread, inst.ProjectID, err)
		return
	}
	n.track(open, inst, diskWarnMetric, percent, diskWarnAt, diskWarningSeverity, message)
	n.track(open, inst, diskCriticalMetric, percent, diskCriticalAt, alertSeverityCritical, message)
}

func (n *CustomerDiskNotices) track(open []domain.Alert, inst *domain.DatabaseInstance, metric string, percent, at float64, severity string, message diskWords) AlertChange {
	breached := percent >= at || (percent >= at-diskCloseGap && findAlert(open, metric) != nil)
	return n.alerts.TrackAmong(open, inst.ProjectID, metric, breached, func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, metric, inst.ProjectID, time.Now().UnixNano()),
			Severity: severity, Value: &percent, Threshold: float64Ptr(at),
			Message: message(inst, at),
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

// openAlertsUnread is what is logged when a project's alerts cannot be read.
const openAlertsUnread = "customer disk notice: project %s: read its open alerts: %v"

// diskWords words the warning at a level.
type diskWords func(inst *domain.DatabaseInstance, at float64) string

// dataDiskPrefix starts the warning of a database measured as its own data.
const dataDiskPrefix = "Your database has used over"

// dataDiskMessage warns of a database measured as its own data: the platform's files have their own room.
func dataDiskMessage(inst *domain.DatabaseInstance, at float64) string {
	message := fmt.Sprintf(dataDiskPrefix+" %.0f%% of its plan's disk with your own data", at)
	if !config.DiskGuardEnabled() {
		return message
	}
	if inst.DocumentDB {
		return message + ". At 100% it becomes read-only: reading, deleting and dropping still work, adding and changing data is refused"
	}
	return message + ". At 100% it becomes read-only: reading still works"
}

// diskMessage is the warning at a level. What a full Postgres disk does depends on the plan; a full MySQL one
// refuses writes and goes on reading (EXC-1244).
func diskMessage(inst *domain.DatabaseInstance, at float64) string {
	if inst.DBType == domain.MySQL {
		// The Free plan's disk is fixed, and a single host has neither a plan disk to move to nor one to grow.
		wayOut := "You can also make the disk larger in Project settings, up to the largest your plan allows, " +
			"or move to a bigger plan. "
		switch {
		case inst.DeploymentMode == domain.ModeDocker:
			wayOut = ""
		case inst.Tier == domain.Free:
			wayOut = "You can also move to a bigger plan. "
		}
		return fmt.Sprintf(mysqlDiskMessage, at, wayOut)
	}
	return fmt.Sprintf(databaseDiskMessage, at, whatAFullDiskDoes(inst))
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
	critical, readOnly := map[string]bool{}, map[string]bool{}
	for _, alert := range open {
		if alert.Metric == diskCriticalMetric {
			critical[alert.ProjectID] = true
		}
		if isReadOnlyMetric(alert.Metric) {
			readOnly[alert.ProjectID] = true
		}
	}
	live := map[string]bool{}
	for _, alert := range open {
		live[alert.ID] = true
		if sent[alert.ID] || ctx.Err() != nil {
			continue
		}
		if readOnly[alert.ProjectID] && strings.HasPrefix(alert.Metric, "disk.usage.") {
			n.settle(ctx, alert)
			continue
		}
		n.deliver(ctx, alert, critical[alert.ProjectID])
	}
	n.forgetClosed(live)
	n.pruneLog(ctx)
}

// pruneLog drops old mail records, at most once an hour, from this one place.
func (n *CustomerDiskNotices) pruneLog(ctx context.Context) {
	now := n.now()
	n.mu.Lock()
	due := n.prunedAt.IsZero() || now.Sub(n.prunedAt) >= diskPruneEvery
	if due {
		n.prunedAt = now
	}
	n.mu.Unlock()
	if !due {
		return
	}
	if err := n.log.Prune(ctx); err != nil {
		log.Printf("customer disk notice: prune the mail log: %v", err)
	}
}

// openNotices are the open project alerts this notifier raised, oldest first.
func (n *CustomerDiskNotices) openNotices() []domain.Alert {
	var out []domain.Alert
	for _, alert := range n.alerts.GetActiveAlerts() {
		if alert.ProjectID != "" && noticeKindOf(alert.Metric).tag != "" {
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

// deliver mails one notice, or settles it without a mail: one for a project that is gone or has nobody to
// tell, and the 80% notice when the 90% one speaks for it. Only open notices get here, so a notice that
// is still open is mailed however old it is.
func (n *CustomerDiskNotices) deliver(ctx context.Context, alert domain.Alert, criticalOpen bool) {
	if alert.Metric == diskWarnMetric && criticalOpen {
		n.settle(ctx, alert)
		return
	}
	if n.tooYoung(alert) {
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
	lost, failed := n.sendAll(ctx, inst, alert, recipients, tries)
	switch {
	case failed != nil:
		n.backoff(tries, failed)
	case lost:
		// Another leader holds a claim: its send may still fail and give the claim back, so this notice
		// is not settled here. It is looked at again later; once that leader settles it, it is skipped.
		tries.next = n.now().Add(diskClaimRecheck)
	default:
		n.settle(ctx, alert)
	}
}

// sendAll mails the notice to each recipient not yet reached. Each mail is claimed first, and the claim is
// given back if the send fails. lost says some recipient's claim is held by another leader.
func (n *CustomerDiskNotices) sendAll(ctx context.Context, inst *domain.DatabaseInstance, alert domain.Alert, recipients []string, tries *diskTries) (lost bool, err error) {
	var failures []error
	for _, recipient := range recipients {
		if tries.reached[recipient] {
			continue
		}
		if !tries.held[recipient] {
			won, claimErr := n.log.Claim(ctx, n.claimID(alert), recipient)
			if claimErr != nil {
				failures = append(failures, fmt.Errorf("claim the mail: %w", claimErr))
				continue
			}
			if !won {
				lost = true
				continue
			}
		}
		sendCtx, cancel := context.WithTimeout(ctx, adminMailTimeout)
		_, sendErr := n.sender.Send(sendCtx, n.message(inst, alert, recipient))
		cancel()
		if sendErr != nil {
			failures = append(failures, sendErr)
			n.release(ctx, alert, recipient, tries)
			continue
		}
		delete(tries.held, recipient)
		tries.reached[recipient] = true
	}
	return lost, errors.Join(failures...)
}

// release gives the claim of a failed send back, on a context that outlives the pass: a claim left behind
// would stop every leader from ever mailing this person. A release that fails is remembered, so this
// process still sends on the next try.
func (n *CustomerDiskNotices) release(ctx context.Context, alert domain.Alert, recipient string, tries *diskTries) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), diskReadBudget)
	defer cancel()
	if err := n.log.Release(releaseCtx, n.claimID(alert), recipient); err != nil {
		log.Printf("ERROR: customer disk notice: give back the claim on the mail of %s: %v", alert.ID, err)
		tries.held[recipient] = true
		return
	}
	delete(tries.held, recipient)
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
		tries = &diskTries{reached: map[string]bool{}, held: map[string]bool{}}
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
		Subject: noticeSubject(inst, alert, n.stillOpen(alert)), TextBody: n.body(inst, alert),
		Tags:           map[string]string{"kind": noticeKindOf(alert.Metric).tag},
		IdempotencyKey: fmt.Sprintf("%s/%s/%s", noticeKindOf(alert.Metric).tag, alert.ID, recipient),
	}
}

// stillOpen is a notice that has been open for over a day by the time it is mailed.
func (n *CustomerDiskNotices) stillOpen(alert domain.Alert) bool {
	return alert.Timestamp != nil && n.now().Sub(alert.Timestamp.Time) > diskStillAfter
}

func diskSubject(inst *domain.DatabaseInstance, alert domain.Alert, still bool) string {
	name := cleanName(inst.ProjectName)
	switch {
	case strings.HasPrefix(alert.Metric, uploadsMetric):
		if still {
			return fmt.Sprintf("Backups of your database %q are still not being uploaded", name)
		}
		return fmt.Sprintf("Backups of your database %q are not being uploaded", name)
	case alert.Metric == diskOverPlanMetric:
		return fmt.Sprintf("Your database %q is over its plan's disk size", name)
	case alert.Metric == diskCriticalMetric:
		if still {
			return fmt.Sprintf("Your database %q disk is still over 90%% full", name)
		}
		return fmt.Sprintf("Your database %q disk is over 90%% full", name)
	}
	if still {
		return fmt.Sprintf("Your database %q disk is still over 80%% full", name)
	}
	return fmt.Sprintf("Your database %q disk is over 80%% full", name)
}

func (n *CustomerDiskNotices) body(inst *domain.DatabaseInstance, alert domain.Alert) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nProject %q: %s.\n\n", cleanName(inst.ProjectName), alert.Message)
	if n.stillOpen(alert) {
		fmt.Fprintf(&b, "This was first raised %s ago and is still the case.\n\n", sinceText(n.now().Sub(alert.Timestamp.Time)))
	}
	text := noticeText(alert, inst)
	if text.now != "" {
		b.WriteString(text.now + "\n\n")
	}
	b.WriteString(text.advice)
	if n.cfg.StudioURL != "" {
		fmt.Fprintf(&b, "See it in Studio: %s/project/%s\n", n.cfg.StudioURL, inst.ProjectID)
	}
	b.WriteString("\n" + text.footer + "\n" + mailSignOff)
	return b.String()
}

// sinceText is an age in days from two days on, in hours before.
func sinceText(age time.Duration) string {
	if age >= 48*time.Hour {
		return fmt.Sprintf("%d days", int(age.Hours()/24))
	}
	return fmt.Sprintf("%d hours", int(age.Hours()))
}

// ReconcileDisk closes the open disk, connection, CPU, memory and restart warnings of a project that is gone or paused: nothing samples its disk
// any more, so nothing else would close them. A project whose record cannot be read is left as it is, and a
// project that is merely not ACTIVE for now (upgrading, restoring) keeps its warning.
func (n *CustomerDiskNotices) ReconcileDisk(ctx context.Context) {
	for _, open := range n.alerts.GetActiveAlerts() {
		if ctx.Err() != nil {
			return
		}
		kind := noticeKindOf(open.Metric)
		if open.ProjectID == "" || (!kind.sampled && !kind.closeWhenDeleted) {
			continue
		}
		inst, err := n.instances.FindByProjectID(open.ProjectID)
		switch {
		case err != nil:
			log.Printf("customer disk notice: project %s: %v", open.ProjectID, err)
		case inst == nil || (kind.sampled && inst.Status == string(domain.StatusPaused)) || domain.IsDeletionStatus(inst.Status):
			n.alerts.Track(open.ProjectID, open.Metric, false, nil)
		}
	}
}

// SetDiskNotices tells the project's owners of a filling disk from every sample of it.
func (s *MetricsService) SetDiskNotices(notices *CustomerDiskNotices) { s.diskNotices = notices }

func (s *MetricsService) tellCustomerOfDisk(ctx context.Context, inst *domain.DatabaseInstance, metrics *domain.DatabaseMetrics) {
	if s.diskNotices != nil && metrics != nil && metrics.DiskUsagePercent != nil {
		if metrics.DiskHeld {
			return // read-only says it all, and the hold closed what no longer applies
		}
		if metrics.DiskCountsDataOnly {
			s.diskNotices.DataDisk(ctx, inst, *metrics.DiskUsagePercent, metrics.DiskLineBytes)
			return
		}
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
