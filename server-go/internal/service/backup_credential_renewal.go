package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// renewalTimeout bounds one project's renewal, so a hung store cannot stall
// every other project's.
const renewalTimeout = 30 * time.Second

// renewalPassTimeout bounds one whole pass, so a leadership check or a project list that never
// answers (the platform database's pool was exhausted in EXC-746) ends with the pass and the
// next one starts, instead of holding the renewer until every login has expired. One login costs
// a read and, when due, a write, against a client limit of 20 requests a second, so 5,000 logins
// need about 8 minutes; the cap leaves room for twice that. A pass that is cut resumes where it stopped.
const renewalPassTimeout = 15 * time.Minute

// errListPending is the answer while an earlier project list has still not come back.
var errListPending = errors.New("the previous project list has not answered yet")

// BackupCredentialRenewerConfig wires the renewer.
type BackupCredentialRenewerConfig struct {
	Instances storage.InstanceStore
	Kube      k8s.KubeClient
	// Storage is the platform store credentials are derived from.
	Storage BackupStorageSource
	Issuer  *BackupCredentialIssuer
	Now     func() time.Time
}

// BackupCredentialRenewer keeps every archiving project's temporary
// credential alive. The Barman Cloud sidecar reads the Secret on each WAL
// segment (its cache lives 10 s), so replacing the Secret's data is enough;
// nothing restarts. A renewal that fails is logged and counted, and the
// credential it could not replace keeps working until its expiry, so an
// outage shorter than half the lifetime costs nothing.
type BackupCredentialRenewer struct {
	cfg BackupCredentialRenewerConfig
	// alerts raises a platform alert for a project whose renewal keeps failing
	// (EXC-784); unset, failures are only logged and counted.
	alerts *failureAlerts
	// pause waits between looks at a CronJob MOCO is still rewriting.
	pause func(context.Context, time.Duration)
	// passTimeout bounds one pass; renewalPassTimeout when zero.
	passTimeout time.Duration
	// listing is set while a project list is in flight, so a list that hangs is not stacked on.
	listing atomic.Bool
	// resumeAt is the project the last cut pass had not yet visited; the next pass starts there.
	resumeAt atomic.Pointer[string]
	// olderKey counts, within one pass, the logins found on a key other than the current one.
	olderKey atomic.Int32
}

// RenewalReport is what one pass did.
type RenewalReport struct {
	Renewed int
	Failed  []error
	// OnOlderKey counts the logins this pass found signed with a key other than the current one,
	// which it renews at once: an old key may be deleted from the store only when a pass finds none.
	OnOlderKey int
	// failures and healthy name the projects a pass could and could not renew,
	// for the alert; a failed project listing names none.
	failures map[string]error
	healthy  []string
	listed   bool
}

// NewBackupCredentialRenewer builds a renewer.
func NewBackupCredentialRenewer(cfg BackupCredentialRenewerConfig) *BackupCredentialRenewer {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &BackupCredentialRenewer{cfg: cfg}
}

// SetAlerts raises a platform alert, mailed through notifier when it is set,
// for a project whose renewal has failed on every pass for after.
func (r *BackupCredentialRenewer) SetAlerts(alerts *AlertingService, notifier AlertNotifier, after time.Duration) {
	r.alerts = newFailureAlerts(alerts, notifier, after, renewalMetricPrefix, describeRenewalFailure)
}

// RenewDue replaces every archiving project's credential that has less than
// the renewal window left.
func (r *BackupCredentialRenewer) RenewDue(ctx context.Context) (report RenewalReport) {
	ctx, cancel := r.bounded(ctx)
	defer cancel()
	report = RenewalReport{failures: map[string]error{}}
	defer r.finishPass(ctx, &report)
	metrics.ResetBackupCredentialsExpiry()
	r.olderKey.Store(0)
	resumeFrom := r.resumeAt.Load()
	instances, err := r.listProjects(ctx)
	if err != nil {
		r.resumeAt.Store(resumeFrom)
		report.Failed = append(report.Failed, fmt.Errorf("list projects: %w", err))
		return report
	}
	report.listed = true
	r.resumeAt.Store(nil)
	for _, inst := range r.startingAtResume(instances, resumeFrom) {
		if !archivesToObjectStore(inst) {
			continue
		}
		if ctx.Err() != nil {
			// Projects not visited are neither failing nor healthy: their alerts are left as they are.
			// The next pass starts at this one, so a fleet too big for one pass is still reached.
			id := inst.ProjectID
			r.resumeAt.Store(&id)
			report.listed = false
			report.Failed = append(report.Failed, fmt.Errorf("the pass ran out of time before project %s: %w", inst.ProjectID, ctx.Err()))
			break
		}
		r.renewOne(ctx, inst, &report)
	}
	return report
}

// startingAtResume is the list turned so it begins at the project the last cut pass stopped before,
// wrapping round to the front; the whole list when there is none or it is gone.
func (r *BackupCredentialRenewer) startingAtResume(instances []*domain.DatabaseInstance, from *string) []*domain.DatabaseInstance {
	if from == nil {
		return instances
	}
	at := slices.IndexFunc(instances, func(inst *domain.DatabaseInstance) bool { return inst.ProjectID == *from })
	if at <= 0 {
		return instances
	}
	return append(slices.Clone(instances[at:]), instances[:at]...)
}

// renewOne renews one project within its own time limit and records the outcome.
func (r *BackupCredentialRenewer) renewOne(ctx context.Context, inst *domain.DatabaseInstance, report *RenewalReport) {
	projectCtx, cancel := context.WithTimeout(ctx, renewalTimeout)
	renewed, err := r.renewProjectSafely(projectCtx, inst)
	r.keepUploadSetting(projectCtx, inst)
	cancel()
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		report.failures[inst.ProjectID] = err
		metrics.CountBackupCredentialRenewal(false)
		return
	}
	report.healthy = append(report.healthy, inst.ProjectID)
	if renewed {
		report.Renewed++
		metrics.CountBackupCredentialRenewal(true)
	}
}

// finishPass raises the pass's alerts and says how many logins are still on an older key.
func (r *BackupCredentialRenewer) finishPass(ctx context.Context, report *RenewalReport) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("ERROR: backup credential renewal: closing the pass panicked: %v\n%s", recovered, debug.Stack())
		}
	}()
	report.OnOlderKey = int(r.olderKey.Load())
	// 0 is published only by a pass that looked at every login: a count of what a pass could read is a
	// lower bound, so it stands when positive and is unknown otherwise.
	if report.listed && (len(report.Failed) == 0 || report.OnOlderKey > 0) {
		metrics.SetBackupLoginsOnOlderKey(report.OnOlderKey)
	} else {
		metrics.ClearBackupLoginsOnOlderKey()
	}
	if report.OnOlderKey > 0 {
		log.Printf("backup credential renewal: %d login(s) found signed with a key other than the current one; the older key must stay in the object store until a pass finds none", report.OnOlderKey)
	}
	if r.alerts != nil && report.listed {
		r.alerts.track(ctx, r.cfg.Now(), report.failures, report.healthy)
	}
}

// bounded is ctx limited to one pass.
func (r *BackupCredentialRenewer) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	if r.passTimeout > 0 {
		return context.WithTimeout(ctx, r.passTimeout)
	}
	return context.WithTimeout(ctx, renewalPassTimeout)
}

// listProjects reads the projects, giving up when ctx ends: the store's read takes no context, so it
// runs on its own goroutine, and only one is ever in flight.
func (r *BackupCredentialRenewer) listProjects(ctx context.Context) ([]*domain.DatabaseInstance, error) {
	if !r.listing.CompareAndSwap(false, true) {
		return nil, errListPending
	}
	type listed struct {
		instances []*domain.DatabaseInstance
		err       error
	}
	answer := make(chan listed, 1)
	go func() {
		// The flag is cleared before the answer is handed back, so a pass that starts the moment this
		// one returns is never refused for a list that has in fact answered.
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("ERROR: backup credential renewal: project list panicked: %v\n%s", recovered, debug.Stack())
				r.listing.Store(false)
				answer <- listed{err: fmt.Errorf("project list panicked: %v", recovered)}
			}
		}()
		instances, err := r.cfg.Instances.FindAll()
		r.listing.Store(false)
		answer <- listed{instances, err}
	}()
	select {
	case got := <-answer:
		return got.instances, got.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// renewProjectSafely is renewProject with a panic turned into that project's failure: one project's
// bad data must not end the process, which would crash-loop the platform while every login ran out.
func (r *BackupCredentialRenewer) renewProjectSafely(ctx context.Context, inst *domain.DatabaseInstance) (renewed bool, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("ERROR: backup credential renewal: project %s panicked: %v\n%s", inst.ProjectID, recovered, debug.Stack())
			renewed, err = false, fmt.Errorf("renewal panicked: %v", recovered)
		}
	}()
	return r.renewProject(ctx, inst)
}

// archivesToObjectStore is a Kubernetes project with backups whose teardown
// has not started.
func archivesToObjectStore(inst *domain.DatabaseInstance) bool {
	return inst.DeploymentMode != domain.ModeDocker && !inst.NoDatabase &&
		inst.BackupEnabled != nil && *inst.BackupEnabled &&
		!domain.IsDeletionStatus(inst.Status) && inst.Status != string(domain.StageFailed)
}

// projectCredentials is where a project's credential lives and how it is
// written, by engine: CNPG reads its own key names, MOCO's jobs the AWS ones.
type projectCredentials struct {
	secret string
	prefix string
	render func(*domain.S3Credentials) (map[string][]byte, error)
}

func credentialsOf(inst *domain.DatabaseInstance) projectCredentials {
	if inst.DBType == domain.MySQL {
		return projectCredentials{
			secret: k8s.MySQLBackupAccessName,
			prefix: k8s.MOCOBackupPrefix(inst.Namespace, inst.Infra),
			render: k8s.MySQLBackupAccessNameData,
		}
	}
	return projectCredentials{
		secret: k8s.BackupCredentialsSecretName,
		prefix: k8s.BarmanObjectPrefix(inst.ProjectID),
		render: k8s.BackupCredentialsSecretData,
	}
}

func (r *BackupCredentialRenewer) renewProject(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	held := credentialsOf(inst)
	current, err := r.cfg.Kube.GetSecret(ctx, inst.Namespace, held.secret)
	if err != nil {
		if domain.IsBuildingStatus(inst.Status) || inst.Status == string(domain.StatusRestoring) {
			return false, nil // its pipeline has not written the secret yet
		}
		return false, fmt.Errorf("read backup credentials: %w", err)
	}
	store, ok := r.cfg.Storage.BackupStorage()
	if !ok {
		return false, ErrBackupStorageNotConfigured
	}
	if err := sameStore(current, store); err != nil {
		if inst.DBType == domain.MySQL {
			return true, r.moveMySQLToStore(ctx, inst, held, current, store)
		}
		return true, r.moveToStore(ctx, inst, held, current, store)
	}
	if !r.due(inst.ProjectID, current, store) {
		return false, nil
	}
	creds, err := r.cfg.Issuer.RenewPrefix(ctx, store, inst.ProjectID, held.prefix)
	if err != nil {
		return false, err
	}
	data, err := held.render(creds)
	if err != nil {
		return false, err
	}
	if err := r.cfg.Kube.UpdateSecret(ctx, inst.Namespace, held.secret, data); err != nil {
		return false, fmt.Errorf("write backup credentials: %w", err)
	}
	metrics.SetBackupCredentialsExpiry(inst.ProjectID, creds.ExpiresAt)
	return true, nil
}

// due is a credential past half its life, of unknown expiry, or derived from
// a platform key that is no longer the current one.
func (r *BackupCredentialRenewer) due(projectID string, current map[string][]byte, store *domain.S3Credentials) bool {
	expiry, err := k8s.BackupCredentialsExpiry(current)
	if err != nil {
		return true
	}
	metrics.SetBackupCredentialsExpiry(projectID, expiry)
	if string(current[k8s.BackupCredentialsIssuedByKey]) != k8s.BackupKeyFingerprint(store) {
		r.olderKey.Add(1)
		return true
	}
	return expiry.Sub(r.cfg.Now()) <= r.cfg.Issuer.RenewWithin()
}

// sameStore names a project whose credential is for a store other than the
// platform's: its ObjectStore still names the old bucket and endpoint, and a
// credential for the new one would only make archiving fail quietly. A
// CloudNativePG project is moved to the new store (moveToStore); a MySQL one
// is moved by moveMySQLToStore.
func sameStore(current map[string][]byte, store *domain.S3Credentials) error {
	bucket, endpoint := string(current[k8s.BackupCredentialsBucketKey]), string(current[k8s.BackupCredentialsEndpointKey])
	if (bucket != "" && bucket != store.Bucket) || (endpoint != "" && endpoint != store.Endpoint) {
		return fmt.Errorf("the project archives to bucket %q at %q but the platform store is now bucket %q at %q", bucket, endpoint, store.Bucket, store.Endpoint)
	}
	return nil
}

// Start renews on a timer while this replica leads. The first pass runs at
// once, so a replica that was down past half-life catches up immediately.
func (r *BackupCredentialRenewer) Start(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		r.renewIfLeader(ctx, leader)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.renewIfLeader(ctx, leader)
			}
		}
	}()
	return cancel
}

func (r *BackupCredentialRenewer) renewIfLeader(ctx context.Context, leader LeaderChecker) {
	ctx, cancel := r.bounded(ctx)
	defer cancel()
	if ok, err := safeIsLeader(ctx, leader); err != nil || !ok {
		metrics.ResetBackupCredentialsExpiry()
		metrics.ClearBackupLoginsOnOlderKey()
		if err != nil {
			log.Printf("ERROR: backup credential renewal: leadership check: %v", err)
		}
		return
	}
	report := r.RenewDue(ctx)
	for _, err := range report.Failed {
		log.Printf("ERROR: backup credential renewal: %v (WAL archiving stops when the current credential expires)", err)
	}
	if report.Renewed > 0 {
		log.Printf("backup credential renewal: renewed %d project credential(s)", report.Renewed)
	}
}

// safeIsLeader is the leadership check with a panic turned into an error.
func safeIsLeader(ctx context.Context, leader LeaderChecker) (leading bool, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("ERROR: backup credential renewal: leadership check panicked: %v\n%s", recovered, debug.Stack())
			leading, err = false, fmt.Errorf("leadership check panicked: %v", recovered)
		}
	}()
	return leader.IsLeader(ctx)
}
