package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// K8sMajorUpgrader moves a CNPG cluster to a newer major the way CNPG 1.26+
// does it: change the image, and the operator stops every instance and runs
// pg_upgrade --link in a Job on the primary's volume; replicas are cloned
// again. The same update points the WAL archiver at the new major's own
// archive, because pg_upgrade starts a new system at timeline 1.
//
// Put back: only when the Job failed, or never appeared. Reverting the image
// deletes a running Job, so one that is merely slow is left alone.
type K8sMajorUpgrader struct {
	client   k8s.KubeClient
	backups  safetyBackupTaker
	archives *MajorUpgradeArchives
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
	timings  K8sUpgradeTimings
}

// safetyBackupTaker takes a backup and returns once it completed.
type safetyBackupTaker interface {
	TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error)
}

// K8sUpgradeTimings bounds each wait; zero values take the defaults.
type K8sUpgradeTimings struct {
	Poll        time.Duration // between looks at the cluster
	JobAppear   time.Duration // the operator starts the Job within this
	JobMax      time.Duration // a Job still running after this is left to an operator
	PutBack     time.Duration // the old major serves again within this
	AllServing  time.Duration // every instance serves within this after the conversion
	ServingPoll time.Duration
}

func (t K8sUpgradeTimings) withDefaults() K8sUpgradeTimings {
	defaults := K8sUpgradeTimings{Poll: 10 * time.Second, JobAppear: 15 * time.Minute, JobMax: 3 * time.Hour,
		PutBack: 15 * time.Minute, AllServing: 4 * time.Hour, ServingPoll: 30 * time.Second}
	for _, field := range []struct{ value, fallback *time.Duration }{
		{&t.Poll, &defaults.Poll}, {&t.JobAppear, &defaults.JobAppear}, {&t.JobMax, &defaults.JobMax},
		{&t.PutBack, &defaults.PutBack}, {&t.AllServing, &defaults.AllServing}, {&t.ServingPoll, &defaults.ServingPoll},
	} {
		if *field.value <= 0 {
			*field.value = *field.fallback
		}
	}
	return t
}

type K8sMajorUpgraderConfig struct {
	Client   k8s.KubeClient
	Backups  safetyBackupTaker
	Archives *MajorUpgradeArchives
	Timings  K8sUpgradeTimings
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration) error
}

func NewK8sMajorUpgrader(cfg K8sMajorUpgraderConfig) *K8sMajorUpgrader {
	u := &K8sMajorUpgrader{client: cfg.Client, backups: cfg.Backups, archives: cfg.Archives,
		now: cfg.Now, sleep: cfg.Sleep, timings: cfg.Timings.withDefaults()}
	if u.now == nil {
		u.now = time.Now
	}
	if u.sleep == nil {
		u.sleep = sleepCtx
	}
	return u
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

const (
	backupLookupFailed    = "major upgrade %s: look for the backup: %v"
	cnpgPostgresContainer = "postgres"
	readOnlyBlocker       = "this database is read-only because its disk is nearly full; free space first"
	noArchiveBlocker      = "this database has no backup archive; turn on backups for this project"
	stillRunningPublic    = "the conversion is taking much longer than expected; it was left running and is checked again every few minutes, and the database is offline until it ends"
	notPutBackPublic      = "the upgrade failed and the database could not be started again on its old version"
	notRecordedPublic     = "the database was converted but the platform could not record it yet; it is checked again every few minutes"
)

// clusterUpgrade is what one run changes on the cluster, and back.
type clusterUpgrade struct {
	namespace, name              string
	fromImage, toImage           string
	fromStore, fromServer        string
	toArchive, toStore, toServer string
	fromMajor, toMajor           int64
	projectID                    string
}

func (u *K8sMajorUpgrader) plan(ctx context.Context, inst *domain.DatabaseInstance, run domain.MajorUpgrade) (clusterUpgrade, error) {
	fromImage, err := config.PostgresImage(run.FromVersion)
	if err != nil {
		return clusterUpgrade{}, err
	}
	toImage, err := config.PostgresImage(run.ToVersion)
	if err != nil {
		return clusterUpgrade{}, err
	}
	fromArchive, err := u.archives.Archive(ctx, inst, run.FromVersion)
	if err != nil {
		return clusterUpgrade{}, err
	}
	toArchive, err := u.archives.Archive(ctx, inst, run.ToVersion)
	if err != nil {
		return clusterUpgrade{}, err
	}
	var fromMajor, toMajor int64
	if _, err := fmt.Sscan(run.FromVersion, &fromMajor); err != nil {
		return clusterUpgrade{}, fmt.Errorf("major %q: %w", run.FromVersion, err)
	}
	if _, err := fmt.Sscan(run.ToVersion, &toMajor); err != nil {
		return clusterUpgrade{}, fmt.Errorf("major %q: %w", run.ToVersion, err)
	}
	return clusterUpgrade{
		namespace: inst.Namespace, name: inst.Infra.PostgresCluster(), projectID: inst.ProjectID,
		fromImage: fromImage, toImage: toImage,
		fromStore: k8s.ArchiveObjectStoreName(inst.ProjectID, fromArchive), fromServer: k8s.ArchiveServerName(fromArchive),
		toArchive: toArchive, toStore: k8s.ArchiveObjectStoreName(inst.ProjectID, toArchive), toServer: k8s.ArchiveServerName(toArchive),
		fromMajor: fromMajor, toMajor: toMajor,
	}, nil
}

func (u *K8sMajorUpgrader) getCluster(ctx context.Context, namespace, name string) (*unstructured.Unstructured, error) {
	cluster, err := u.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, name)
	if err != nil {
		return nil, err
	}
	return cluster.DeepCopy(), nil
}

// Preflight runs the database checks on the primary. See MajorUpgrader.
func (u *K8sMajorUpgrader) Preflight(ctx context.Context, inst *domain.DatabaseInstance, target string) ([]string, error) {
	cluster, err := u.getCluster(ctx, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return nil, fmt.Errorf("%w: read cluster: %v", ErrMajorUpgradeCheckUnavailable, err)
	}
	if _, _, ok := k8s.ClusterArchive(cluster); !ok {
		return []string{noArchiveBlocker}, nil
	}
	if _, held := k8s.ReadDiskReadOnly(cluster); held {
		return []string{readOnlyBlocker}, nil
	}
	primary, _, _ := unstructured.NestedString(cluster.Object, "status", "currentPrimary")
	if primary == "" {
		return nil, fmt.Errorf("%w: the cluster has no primary", ErrMajorUpgradeCheckUnavailable)
	}
	out, err := u.client.ExecInPodStdin(ctx, inst.Namespace, primary, cnpgPostgresContainer, []string{"sh", "-s"}, preflightScript())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMajorUpgradeCheckUnavailable, err)
	}
	findings, err := parsePreflight(out)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMajorUpgradeCheckUnavailable, err)
	}
	return preflightBlockers(findings, inst.DatabaseName, target, nil), nil
}

// TakeBackup takes a CNPG backup and waits for it. See MajorUpgrader.
func (u *K8sMajorUpgrader) TakeBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	return u.backups.TakeSafetyBackup(ctx, inst)
}

// KeepsBackup: CloudNativePG's backup plugin deletes the records of backups
// that are not in the archive the cluster writes to now (EXC-1321), so the
// one taken before is kept only while the cluster writes the old archive and
// the record is still there. See MajorUpgrader.
func (u *K8sMajorUpgrader) KeepsBackup(ctx context.Context, inst *domain.DatabaseInstance, run domain.MajorUpgrade) bool {
	if run.SafetyBackupID == "" {
		return false
	}
	plan, err := u.plan(ctx, inst, run)
	if err != nil {
		log.Printf(backupLookupFailed, inst.ProjectID, err)
		return false
	}
	cluster, err := u.getCluster(ctx, plan.namespace, plan.name)
	if err != nil {
		log.Printf(backupLookupFailed, inst.ProjectID, err)
		return false
	}
	store, server, ok := k8s.ClusterArchive(cluster)
	if !ok || store != plan.fromStore || server != plan.fromServer {
		return false
	}
	exists, err := u.client.CRDExists(ctx, k8s.CNPGBackupGVR, plan.namespace, run.SafetyBackupID)
	if err != nil {
		log.Printf(backupLookupFailed, inst.ProjectID, err)
	}
	return err == nil && exists
}

// Convert points the cluster at the new major and watches the operator
// convert it. See MajorUpgrader.
func (u *K8sMajorUpgrader) Convert(ctx context.Context, inst *domain.DatabaseInstance, run domain.MajorUpgrade, progress UpgradeProgress) UpgradeOutcome {
	if err := progress.Step(ctx, domain.MajorUpgradeStepConverting); err != nil {
		return stopped(run, err)
	}
	plan, err := u.plan(ctx, inst, run)
	if err != nil {
		return nothingChanged(run, err)
	}
	if err := u.ensureArchiveStore(ctx, plan); err != nil {
		return nothingChanged(run, err)
	}
	started := u.now()
	if err := u.pointCluster(ctx, plan, plan.toImage, plan.toStore, plan.toServer); err != nil {
		image, known := u.imageAfterFailedWrite(ctx, plan)
		if known && image != plan.toImage {
			return nothingChanged(run, err)
		}
		// Applied, or unknown: the watch puts the old major back if no
		// conversion starts, which is harmless if the write never landed.
		log.Printf("major upgrade %s: point cluster: %v; watching in case it applied", plan.projectID, err)
	}
	if err := progress.WritesStopped(ctx, started); err != nil {
		return leftRunning(err)
	}
	return u.watch(ctx, run, plan, progress, started)
}

// stopped ends a conversion that changed nothing: a lost run is left to its
// owner, anything else reports nothing changed.
func stopped(run domain.MajorUpgrade, cause error) UpgradeOutcome {
	if errors.Is(cause, errRunTakenOver) {
		return UpgradeOutcome{Cause: cause}
	}
	return nothingChanged(run, cause)
}

// leftRunning ends the watch of a conversion that may already be under way:
// a lost run is left to its owner, anything else to recovery.
func leftRunning(cause error) UpgradeOutcome {
	if errors.Is(cause, errRunTakenOver) {
		return UpgradeOutcome{Cause: cause}
	}
	return unsettled(cause)
}

// lostRun is non-nil when the run is no longer this actor's, by cause or by
// a fresh check. A check the database cannot answer leaves the run to the
// fence, which is read again after it: the fence may be met meanwhile.
func lostRun(ctx context.Context, cause error, progress UpgradeProgress) error {
	if fence := runLostBy(ctx); fence != nil {
		return fmt.Errorf("%w (stopped at: %v)", fence, cause)
	}
	if errors.Is(cause, errRunTakenOver) {
		return cause
	}
	if err := progress.Hold(ctx); errors.Is(err, errRunTakenOver) {
		return fmt.Errorf("%w (stopped at: %v)", err, cause)
	}
	if fence := runLostBy(ctx); fence != nil {
		return fmt.Errorf("%w (stopped at: %v)", fence, cause)
	}
	return nil
}

func nothingChanged(run domain.MajorUpgrade, cause error) UpgradeOutcome {
	return UpgradeOutcome{RolledBack: true, Cause: cause,
		Public: fmt.Sprintf("the upgrade could not start, so nothing was changed; the database is still on Postgres %s", run.FromVersion)}
}

func specImage(cluster *unstructured.Unstructured) string {
	image, _, _ := unstructured.NestedString(cluster.Object, "spec", "imageName")
	return image
}

// ensureArchiveStore creates the new major's ObjectStore as a copy of the
// one the cluster archives to now. An existing one is left as it is.
func (u *K8sMajorUpgrader) ensureArchiveStore(ctx context.Context, plan clusterUpgrade) error {
	cluster, err := u.getCluster(ctx, plan.namespace, plan.name)
	if err != nil {
		return fmt.Errorf("read cluster: %w", err)
	}
	if _, _, ok := k8s.ClusterArchive(cluster); !ok {
		return k8s.ErrClusterHasNoArchive
	}
	if exists, err := u.client.CRDExists(ctx, k8s.ObjectStoreGVR, plan.namespace, plan.toStore); err == nil && exists {
		return nil
	}
	current, err := u.client.GetCRD(ctx, k8s.ObjectStoreGVR, plan.namespace, plan.fromStore)
	if err != nil {
		return fmt.Errorf("read backup store %s: %w", plan.fromStore, err)
	}
	next, err := k8s.BuildArchiveObjectStore(current.DeepCopy(), plan.projectID, plan.toArchive)
	if err != nil {
		return err
	}
	return u.client.ApplyCRD(ctx, k8s.ObjectStoreGVR, plan.namespace, next)
}

// pointCluster sets image and archive in one update, again on a conflict.
func (u *K8sMajorUpgrader) pointCluster(ctx context.Context, plan clusterUpgrade, image, store, server string) error {
	var err error
	for attempt := 0; attempt < clusterUpdateAttempts; attempt++ {
		var cluster *unstructured.Unstructured
		if cluster, err = u.getCluster(ctx, plan.namespace, plan.name); err != nil {
			return err
		}
		if err = k8s.SetClusterArchive(cluster, image, store, server); err != nil {
			return err
		}
		if err = u.client.UpdateCRD(ctx, k8s.CNPGClusterGVR, plan.namespace, cluster); !apierrors.IsConflict(err) {
			return err
		}
	}
	return err
}

// clusterReadAttempts bounds the reads that settle whether a failed write
// landed.
const clusterReadAttempts = 5

// imageAfterFailedWrite reads the cluster's image after an update that
// failed; known is false when the cluster could not be read.
func (u *K8sMajorUpgrader) imageAfterFailedWrite(ctx context.Context, plan clusterUpgrade) (image string, known bool) {
	for attempt := 0; attempt < clusterReadAttempts; attempt++ {
		if u.sleep(ctx, u.timings.Poll) != nil {
			return "", false
		}
		if cluster, err := u.getCluster(ctx, plan.namespace, plan.name); err == nil {
			return specImage(cluster), true
		}
	}
	return "", false
}

// unsettled leaves a conversion that may still finish for recovery to check.
func unsettled(cause error) UpgradeOutcome {
	return UpgradeOutcome{Unsettled: true, Public: stillRunningPublic, Cause: cause}
}

// notRecorded leaves converted data whose record failed for recovery, which
// reads the run again and records it.
func notRecorded(cause error) UpgradeOutcome {
	return UpgradeOutcome{Unsettled: true, Public: notRecordedPublic, Cause: cause}
}

// watch waits for the operator to convert the data, putting the old major
// back when the conversion failed or never started. Past JobMax it stops
// watching without deciding: recovery checks the run again later.
func (u *K8sMajorUpgrader) watch(ctx context.Context, run domain.MajorUpgrade, plan clusterUpgrade, progress UpgradeProgress, started time.Time) UpgradeOutcome {
	sawJob := false
	for {
		if err := u.sleep(ctx, u.timings.Poll); err != nil {
			return unsettled(err)
		}
		elapsed := u.now().Sub(started)
		cluster, err := u.getCluster(ctx, plan.namespace, plan.name)
		if err != nil {
			log.Printf("major upgrade %s: read cluster: %v", plan.projectID, err)
			if elapsed >= u.timings.JobMax {
				return unsettled(fmt.Errorf("cluster unreadable after %s: %w", elapsed, err))
			}
			continue
		}
		if major, ok := k8s.ClusterDataMajor(cluster); ok && major == plan.toMajor {
			if err := progress.Converted(ctx, u.now()); err != nil {
				return notRecorded(err)
			}
			return UpgradeOutcome{Converted: true}
		}
		state := u.jobState(ctx, plan, started)
		sawJob = sawJob || state != k8s.UpgradeJobAbsent
		switch {
		case state == k8s.UpgradeJobFailed:
			return u.putBack(ctx, run, plan, progress, errors.New("the pg_upgrade job failed"))
		case !sawJob && elapsed >= u.timings.JobAppear:
			return u.putBack(ctx, run, plan, progress, errors.New("the operator never started the pg_upgrade job"))
		case elapsed >= u.timings.JobMax:
			return unsettled(fmt.Errorf("pg_upgrade still running after %s", elapsed))
		}
	}
}

// jobClockSkew allows for the API server's clock running behind ours.
const jobClockSkew = time.Minute

func (u *K8sMajorUpgrader) jobState(ctx context.Context, plan clusterUpgrade, started time.Time) k8s.UpgradeJobState {
	jobs, err := u.client.ListCRDs(ctx, k8s.JobGVR, plan.namespace)
	if err != nil {
		log.Printf("major upgrade %s: list jobs: %v", plan.projectID, err)
		return k8s.UpgradeJobRunning // unknown: neither put back nor counted as absent
	}
	return k8s.MajorUpgradeJobState(jobs, plan.name, started.Add(-jobClockSkew))
}

// putBack points the cluster at the old image and archive again and waits
// for it to serve on the old major.
func (u *K8sMajorUpgrader) putBack(ctx context.Context, run domain.MajorUpgrade, plan clusterUpgrade, progress UpgradeProgress, why error) UpgradeOutcome {
	if lost := lostRun(ctx, why, progress); lost != nil {
		return UpgradeOutcome{Cause: lost}
	}
	log.Printf("major upgrade %s: putting Postgres %s back: %v", plan.projectID, run.FromVersion, why)
	if err := u.pointCluster(ctx, plan, plan.fromImage, plan.fromStore, plan.fromServer); err != nil {
		return UpgradeOutcome{Public: notPutBackPublic, Cause: fmt.Errorf("%v; put back: %w", why, err)}
	}
	deadline := u.now().Add(u.timings.PutBack)
	for u.now().Before(deadline) {
		if err := u.sleep(ctx, u.timings.Poll); err != nil {
			break
		}
		cluster, err := u.getCluster(ctx, plan.namespace, plan.name)
		if err != nil {
			continue
		}
		if major, ok := k8s.ClusterDataMajor(cluster); ok && major == plan.fromMajor && k8s.ClusterPrimaryServing(cluster) {
			return UpgradeOutcome{RolledBack: true, Cause: why}
		}
	}
	if lost := runLostBy(ctx); lost != nil {
		return UpgradeOutcome{Cause: fmt.Errorf("%w (putting back: %v)", lost, why)}
	}
	return UpgradeOutcome{Public: notPutBackPublic, Cause: fmt.Errorf("%v; the old major did not serve within %s", why, u.timings.PutBack)}
}

// Recover ends a run whose driver stopped before recording the conversion.
// See MajorUpgrader.
func (u *K8sMajorUpgrader) Recover(ctx context.Context, inst *domain.DatabaseInstance, run domain.MajorUpgrade, progress UpgradeProgress) UpgradeOutcome {
	plan, err := u.plan(ctx, inst, run)
	if err != nil {
		return UpgradeOutcome{Public: notPutBackPublic, Cause: err}
	}
	cluster, err := u.getCluster(ctx, plan.namespace, plan.name)
	if err != nil {
		return UpgradeOutcome{Public: notPutBackPublic, Cause: err}
	}
	if major, ok := k8s.ClusterDataMajor(cluster); ok && major == plan.toMajor {
		if err := progress.Converted(ctx, u.now()); err != nil {
			return notRecorded(err)
		}
		return UpgradeOutcome{Converted: true}
	}
	if specImage(cluster) != plan.toImage {
		return nothingChanged(run, errors.New("the cluster was never pointed at the new major"))
	}
	started := u.now()
	if run.WritesStoppedAt != nil {
		started = *run.WritesStoppedAt
	} else if err := progress.WritesStopped(ctx, started); err != nil {
		return leftRunning(err)
	}
	if err := progress.Step(ctx, domain.MajorUpgradeStepConverting); err != nil {
		return leftRunning(err)
	}
	return u.watch(ctx, run, plan, progress, started)
}

// WaitServing waits for every instance to serve; replicas are cloned again
// after a conversion. See MajorUpgrader.
func (u *K8sMajorUpgrader) WaitServing(ctx context.Context, inst *domain.DatabaseInstance) error {
	name := inst.Infra.PostgresCluster()
	deadline := u.now().Add(u.timings.AllServing)
	for {
		cluster, err := u.getCluster(ctx, inst.Namespace, name)
		if err == nil && k8s.ClusterFullyServing(cluster) {
			return nil
		}
		if !u.now().Before(deadline) {
			return fmt.Errorf("cluster %s not fully serving within %s", name, u.timings.AllServing)
		}
		if err := u.sleep(ctx, u.timings.ServingPoll); err != nil {
			return err
		}
	}
}

// Cleanup has nothing to remove: the old archive's store is kept for
// restores of earlier points. See MajorUpgrader.
func (u *K8sMajorUpgrader) Cleanup(context.Context, *domain.DatabaseInstance, domain.MajorUpgrade) {
	// The converted cluster is the only copy; nothing else was made.
}

// afterUpgradeScript updates every extension in every database, then builds
// planner statistics, which pg_upgrade does not carry, in stages.
const afterUpgradeScript = `set -u
export PGOPTIONS='` + superuserSessionOptions + ` -c statement_timeout=0'
psql -X -A -t -q -v ON_ERROR_STOP=1 -U postgres -d postgres \
  -c "SELECT datname FROM pg_catalog.pg_database WHERE datallowconn AND NOT datistemplate" |
while IFS= read -r db; do
  printf '%s\n' "SELECT pg_catalog.format('ALTER EXTENSION %I UPDATE', extname) FROM pg_catalog.pg_extension" '\gexec' |
    psql -X -q -U postgres -d "$db" || echo "extension update failed in a database" >&2
done
vacuumdb --all --analyze-in-stages -U postgres
`

const afterStepsWarning = "statistics or extensions could not be refreshed after the upgrade; queries may be slow until ANALYZE runs"

// AfterSteps runs afterUpgradeScript on the primary. See MajorUpgrader.
func (u *K8sMajorUpgrader) AfterSteps(ctx context.Context, inst *domain.DatabaseInstance) []string {
	cluster, err := u.getCluster(ctx, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		log.Printf("major upgrade %s: after steps: %v", inst.ProjectID, err)
		return []string{afterStepsWarning}
	}
	primary, _, _ := unstructured.NestedString(cluster.Object, "status", "currentPrimary")
	if _, err := u.client.ExecInPodStdin(ctx, inst.Namespace, primary, cnpgPostgresContainer, []string{"sh", "-s"}, afterUpgradeScript); err != nil {
		log.Printf("major upgrade %s: after steps: %v", inst.ProjectID, err)
		return []string{afterStepsWarning}
	}
	return nil
}
