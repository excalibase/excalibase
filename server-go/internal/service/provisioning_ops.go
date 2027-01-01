package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	postgresSuffix = "-postgres"
	errGetCRDFmt   = "get cluster CRD: %w"
)

// UpgradeVersion re-pins the CNPG Cluster onto the catalogue's image for the
// project's own major, which triggers a rolling restart onto the newest patch.
func (s *ProvisioningService) UpgradeVersion(ctx context.Context, projectID, newVersion string) error {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	if inst, err := s.GetInstance(projectID); err == nil && inst.DBType == domain.MySQL {
		return s.upgradeMySQL(ctx, projectID, newVersion)
	}
	// Resolve before touching the cluster: an unsupported major must fail
	// without having patched anything.
	image, err := config.PostgresImage(newVersion)
	if err != nil {
		return err
	}

	inst, release, err := s.holdProject(ctx, projectID, OperationUpgrade, requireActive)
	if err != nil {
		return err
	}
	defer release()
	// A major change needs pg_upgrade, which is not verified for our operator.
	if inst.PostgresVersion != newVersion {
		return fmt.Errorf("project %s runs postgres %q; moving it to major %q is a major upgrade, which is not supported", projectID, inst.PostgresVersion, newVersion)
	}

	clusterName := inst.Infra.PostgresCluster()
	existing, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, clusterName)
	if err != nil {
		return fmt.Errorf(errGetCRDFmt, err)
	}

	spec := existing.Object["spec"].(map[string]interface{})
	spec["imageName"] = image

	// The fetched object carries its resourceVersion, which a create-first
	// apply is refused for; an update keeps the concurrency check.
	return s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, existing)
}

// HoldForMaintenanceUpdate claims the project against every other cluster
// operation (resize, tier change, upgrade, restore) for an automatic patch
// update and returns it as stored; a project that is not active is refused.
// Call release when the update ends.
func (s *ProvisioningService) HoldForMaintenanceUpdate(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
	return s.holdProject(ctx, projectID, OperationUpgrade, requireActive)
}

// CheckMaintenanceAllowed refuses a project whose organisation is suspended or
// blocked by the abuse guard; an update must not wake what was cut off.
func (s *ProvisioningService) CheckMaintenanceAllowed(ctx context.Context, projectID string) error {
	return s.orgGuard.CheckProject(ctx, projectID)
}

// ErrLogsUnavailable is a log backend that did not answer.
var ErrLogsUnavailable = errors.New("the database's logs are not available right now")

// ErrLogsNotOffered is an install that has no log search for its databases; it is
// not a failure, so a caller shows it as a plain "not offered".
var ErrLogsNotOffered = errors.New("log search is not turned on for this single host: switch on host monitoring to search the database's logs")

var errLogsOnSingleHost = fmt.Errorf("%w: %w", ErrLogsUnavailable, ErrLogsNotOffered)

// maxLokiAnswer bounds one Loki reply: 5000 lines with their labels.
const maxLokiAnswer = 32 << 20

// ErrInvalidLogSearch is a search term the log read cannot use.
var ErrInvalidLogSearch = errors.New("the log search term must be printable text of at most 200 characters")

// maxLogSearchTerm bounds the Logs page's search term.
const maxLogSearchTerm = 200

// defaultLogSearchWindow is how far back stored logs are read when no range is asked.
const defaultLogSearchWindow = time.Hour

// LogSearch narrows a read of a project's database log.
type LogSearch struct {
	Lines int
	// Term is matched literally and case-insensitively; empty keeps every line.
	Term string
	// Since is how far back Loki is searched; zero is an hour. The live pod log
	// has only what the pod printed since it started.
	Since time.Duration
	// After marks a live-tail poll: the time of the last line the caller holds. A poll reads from there and no
	// further, and is never read a second time.
	After time.Time
	// singleHost is the project's mode, set by SearchProjectLogs: the marker hides plain lines only there.
	singleHost bool
}

// LogPage is one search's lines and, with retention per plan on, how long
// the project's logs are kept (zero otherwise).
type LogPage struct {
	Lines   string
	KeptFor time.Duration
}

// GetLogs returns the last N lines of the project's database pod log.
func (s *ProvisioningService) GetLogs(ctx context.Context, projectID string, lines int) (string, error) {
	return s.SearchLogs(ctx, projectID, LogSearch{Lines: lines})
}

// SearchLogs returns the last matching lines of the project's database log.
func (s *ProvisioningService) SearchLogs(ctx context.Context, projectID string, search LogSearch) (string, error) {
	page, err := s.SearchProjectLogs(ctx, projectID, search)
	return page.Lines, err
}

// SearchProjectLogs returns the last matching lines of the project's database log.
// Prefers Loki when configured (it keeps logs across pod restarts) and reads
// the pod's log through the Kubernetes API when Loki is unset or does not answer.
// Either way only the project's own namespace is read, and no further back
// than the project's plan keeps logs.
func (s *ProvisioningService) SearchProjectLogs(ctx context.Context, projectID string, search LogSearch) (LogPage, error) {
	if err := validateLogSearchTerm(search.Term); err != nil {
		return LogPage{}, err
	}
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return LogPage{}, err
	}
	search.singleHost = inst.DeploymentMode == domain.ModeDocker
	search = search.fromLastLine(time.Now())
	if s.k8sClient == nil || search.singleHost {
		return s.searchSingleHostLogs(ctx, inst, search)
	}
	page := LogPage{KeptFor: s.logsKeptFor(ctx, inst)}
	if page.KeptFor > 0 && search.Since > page.KeptFor {
		search.Since = page.KeptFor
	}

	lokiAnswered := false
	if s.lokiURL != "" {
		out, err := s.getLogsFromLoki(ctx, s.lokiURL, databaseLinesOnly(databaseLogSelector(inst), inst), projectID, search)
		if err == nil && out != "" {
			page.Lines = out
			return page, nil
		}
		// No lines yet (a pod the collector has not shipped) or no answer: the live pod log.
		lokiAnswered = err == nil
	}

	lines, err := readShown(search, tailLines(search, inst), false, func(limit int) (string, int, error) {
		out, err := s.primaryPodLog(ctx, inst, int64(limit), search.Since)
		return out, strings.Count(out, "\n"), err
	})
	if err != nil {
		log.Printf("logs of %s: pod log: %v", projectID, err)
		if lokiAnswered {
			return page, nil
		}
		return LogPage{}, ErrLogsUnavailable
	}
	page.Lines = lines
	return page, nil
}

// SingleHostLogs is the engine's log of one container.
type SingleHostLogs interface {
	Logs(ctx context.Context, container string, tail int, since time.Time) (string, error)
}

// SetSingleHostLogs lets a single host search its database containers' logs.
func (s *ProvisioningService) SetSingleHostLogs(logs SingleHostLogs) { s.singleHostLogs = logs }

// searchSingleHostLogs reads what the engine kept of the database container's
// output since it was created; the container is the project's own, by id.
func (s *ProvisioningService) searchSingleHostLogs(ctx context.Context, inst *domain.DatabaseInstance, search LogSearch) (LogPage, error) {
	if inst.DeploymentMode != domain.ModeDocker || inst.Namespace == "" {
		return LogPage{}, ErrLogsUnavailable
	}
	if s.singleHostLogs == nil && s.hostLogStore == "" {
		return LogPage{}, errLogsOnSingleHost
	}
	if s.hostLogStore != "" {
		return s.searchHostLogStore(ctx, inst, search)
	}
	return s.readEngineLog(ctx, inst, search)
}

// readEngineLog is what the engine kept of the database container's output.
func (s *ProvisioningService) readEngineLog(ctx context.Context, inst *domain.DatabaseInstance, search LogSearch) (LogPage, error) {
	if s.singleHostLogs == nil {
		return LogPage{}, ErrLogsUnavailable
	}
	var since time.Time
	if search.Since > 0 {
		since = time.Now().Add(-search.Since)
	}
	lines, err := readShown(search, tailLines(search, inst), false, func(limit int) (string, int, error) {
		out, err := s.singleHostLogs.Logs(ctx, inst.Namespace, limit, since)
		return withoutPlainJobLines(out, inst), strings.Count(out, "\n"), err
	})
	if err != nil {
		log.Printf("logs of %s: engine log: %v", inst.ProjectID, err)
		return LogPage{}, ErrLogsUnavailable
	}
	return LogPage{Lines: lines}, nil
}

// primaryPodLog is the live log of the database container on the primary.
// Never a command on /controller/log/postgres.csv: CNPG's collector reads that pipe.
func (s *ProvisioningService) primaryPodLog(ctx context.Context, inst *domain.DatabaseInstance, lines int64, window time.Duration) (string, error) {
	if window <= 0 {
		window = defaultLogSearchWindow
	}
	if inst.DBType != domain.MySQL {
		return s.k8sClient.PodLogSince(ctx, inst.Namespace, inst.Infra.PostgresPrimaryPod(), postgresContainer, lines, window)
	}
	// MOCO moves the primary on failover; its cluster status names the current one.
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return "", err
	}
	return s.k8sClient.PodLogSince(ctx, inst.Namespace, k8s.MySQLPrimaryPod(cluster), mysqlContainer, lines, window)
}

func validateLogSearchTerm(term string) error {
	if len(term) > maxLogSearchTerm || !utf8.ValidString(term) {
		return ErrInvalidLogSearch
	}
	for _, r := range term {
		if unicode.IsControl(r) {
			return ErrInvalidLogSearch
		}
	}
	return nil
}

// databaseLogSelector selects the database container of the project's own
// pods, by labels the collector sets from Kubernetes metadata.
func databaseLogSelector(inst *domain.DatabaseInstance) string {
	if inst.DBType == domain.MySQL {
		return mysqlLogSelector(inst.Namespace, inst.ProjectID)
	}
	return withoutPlatformJobs(postgresLogSelector(inst.Namespace, inst.Infra), inst)
}

func postgresLogSelector(namespace string, names domain.InfraNames) string {
	// The container keeps out the sidecars and the init container (EXC-1080).
	return fmt.Sprintf("{namespace=%s,cnpg_io_cluster=%s,container=%s}",
		strconv.Quote(namespace), strconv.Quote(names.PostgresCluster()), strconv.Quote(postgresContainer))
}

// mysqlLogSelector is MOCO's mysqld container, which writes the error log to
// stdout; the agent and slow-log sidecars share its pod.
func mysqlLogSelector(namespace, projectID string) string {
	return fmt.Sprintf("{namespace=%s,app_kubernetes_io_instance=%s,container=%s}",
		strconv.Quote(namespace), strconv.Quote(k8s.MySQLClusterName(domain.NewInfraNames(projectID))), strconv.Quote(mysqlContainer))
}

// getLogsFromLoki queries Loki for the last matching lines of the selected
// pods. Returns plain-text concatenated lines (one per row) so the existing
// handler-side response shape stays unchanged.
func (s *ProvisioningService) getLogsFromLoki(ctx context.Context, base, selector, projectID string, search LogSearch) (string, error) {
	window := search.Since
	if window <= 0 {
		window = defaultLogSearchWindow
	}
	// The term is not sent to Loki: it would drop lines before they are redacted, so a search could tell a hidden
	// word from an absent one (EXC-1072). The selector alone picks the lines; the term filters them here.
	end := time.Now()
	start := end.Add(-window)
	// Newest first across the streams: the lines kept are the newest that match.
	return readShown(search, logFetchLines(search), true, func(limit int) (string, int, error) {
		return queryLoki(ctx, fmt.Sprintf("%s/loki/api/v1/query_range?query=%s&start=%d&end=%d&limit=%d&direction=backward",
			base, urlEscape(selector), start.UnixNano(), end.UnixNano(), limit), projectID)
	})
}

// queryLoki is one read's lines, newest first, and how many Loki gave.
func queryLoki(ctx context.Context, u, projectID string) (string, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, "GET", u, nil)
	if err != nil {
		log.Printf("logs of %s: loki request: %v", projectID, err)
		return "", 0, ErrLogsUnavailable
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// The client error names Loki's internal address: log it, answer only that logs are unavailable.
		log.Printf("logs of %s: loki query: %v", projectID, err)
		return "", 0, ErrLogsUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Printf("logs of %s: loki returned %d", projectID, resp.StatusCode)
		return "", 0, ErrLogsUnavailable
	}

	var body struct {
		Data struct {
			Result []struct {
				Values [][]string `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxLokiAnswer)).Decode(&body); err != nil {
		log.Printf("logs of %s: loki decode: %v", projectID, err)
		return "", 0, ErrLogsUnavailable
	}

	var values [][]string
	for _, stream := range body.Data.Result {
		values = append(values, stream.Values...)
	}
	count := len(values)
	return newestFirstText(values), count, nil
}

func urlEscape(s string) string {
	return url.QueryEscape(s)
}

// SetMaintenanceWindow sets the maintenance window config.
func (s *ProvisioningService) SetMaintenanceWindow(ctx context.Context, projectID string, cfg domain.MaintenanceWindowConfig) error {
	var err error
	if !cfg.KeepWindow {
		cfg, err = normalizeMaintenanceWindow(cfg)
	}
	if err != nil {
		return err
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationMaintenance, anyStatus)
	if err != nil {
		return err
	}
	defer release()
	if !cfg.KeepWindow {
		inst.MaintenanceWindow = cfg.Window
		inst.MaintenanceWindowDurationMinutes = &cfg.DurationMinutes
	}
	if cfg.AutoUpgrade != nil {
		inst.AutoMinorVersionUpgrade = cfg.AutoUpgrade
	}
	if err := s.store.UpdateIfStatus(inst, inst.Status); err != nil {
		return err
	}
	if cfg.AutoUpgrade != nil && s.maintenanceChoices != nil {
		if err := s.maintenanceChoices.RecordMaintenanceChoice(ctx, projectID, time.Now().UTC()); err != nil {
			return fmt.Errorf("record maintenance choice: %w", err)
		}
	}
	return nil
}

// GetMaintenanceWindow returns the maintenance window config.
func (s *ProvisioningService) GetMaintenanceWindow(projectID string) (*domain.MaintenanceWindowConfig, error) {
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return nil, err
	}
	dur := 0
	if inst.MaintenanceWindowDurationMinutes != nil {
		dur = *inst.MaintenanceWindowDurationMinutes
	}
	autoUpgrade := domain.TakesPartInMaintenance(inst)
	cfg := &domain.MaintenanceWindowConfig{
		Window:          inst.MaintenanceWindow,
		DurationMinutes: dur,
		AutoUpgrade:     &autoUpgrade,

		MinDurationMinutes: MinMaintenanceWindowMinutes,
	}
	// A database with no window of its own is updated in the default one.
	slot, slotErr := domain.ParseMaintenanceSlot(cfg.Window, cfg.DurationMinutes)
	if slotErr == nil {
		cfg.Window = fmt.Sprintf("%s %02d:%02d", strings.ToLower(slot.Weekday.String()), slot.Hour, slot.Minute)
		cfg.DurationMinutes = int(slot.Duration / time.Minute)
		cfg.WindowTooShort = cfg.DurationMinutes < MinMaintenanceWindowMinutes
		// A window shorter than a roll and its rollback never runs: no next run to promise.
		if domain.UpdatesRun(inst) && slot.Duration >= maintenanceBudget {
			next := s.nextMaintenanceRun(projectID, slot, time.Now())
			cfg.NextRunAt = &next
		}
	}
	if s.maintenanceSkips != nil {
		skip, err := s.maintenanceSkips.MaintenanceSkip(context.Background(), projectID)
		if err != nil {
			log.Printf("maintenance %s: read skip: %v", projectID, err)
		}
		cfg.LastSkip = skip
	}
	return cfg, nil
}

// nextMaintenanceRun is when the updates next act: the open window's start while
// it is unserved, else the opening a week on once its run is done.
func (s *ProvisioningService) nextMaintenanceRun(projectID string, slot domain.MaintenanceSlot, now time.Time) time.Time {
	next := slot.NextStart(now, maintenanceBudget)
	history, ok := s.maintenanceSkips.(MaintenanceHistoryReader)
	if !ok {
		return next
	}
	latest, err := history.MaintenanceUpdates(context.Background(), projectID, 1)
	if err != nil {
		log.Printf("maintenance %s: read history: %v", projectID, err)
		return next
	}
	if len(latest) == 1 && latest[0].Window.Equal(next) {
		return next.AddDate(0, 0, 7)
	}
	return next
}

// ErrProjectNotActive refuses a cluster change on a project that is not
// running: paused, failed, being built, deleted or restored.
var ErrProjectNotActive = errors.New("this change needs an active project")

// statusAdmission decides, under the lease, whether an operation may act on
// a project in the given status.
type statusAdmission func(projectID, status string) error

// anyStatus admits every status; the store still refuses a row a teardown owns.
func anyStatus(string, string) error { return nil }

// requireServable refuses a project being deleted or restored.
func requireServable(projectID, status string) error {
	if domain.IsNotServable(status) {
		return fmt.Errorf("%w: %s", notServableErr(status), projectID)
	}
	return nil
}

// requireActive admits only a settled, running project.
func requireActive(projectID, status string) error {
	if status != string(domain.StatusActive) {
		return fmt.Errorf("project %s is %s; %w", projectID, status, ErrProjectNotActive)
	}
	return nil
}

// holdProject takes the project's lifecycle lease and reads the row under it,
// so the operation acts on the project as it is now rather than as a caller
// saw it. The row's status is what the operation's write is then pinned to.
func (s *ProvisioningService) holdProject(ctx context.Context, projectID string,
	op ProjectOperation, admit statusAdmission) (*domain.DatabaseInstance, func(), error) {

	release, claimed, err := s.claimer().Claim(ctx, projectID, op)
	if err != nil {
		return nil, nil, fmt.Errorf("claim project for %s: %w", op, err)
	}
	if !claimed {
		return nil, nil, s.refuseBusy(ctx, projectID)
	}
	inst, err := s.getInstanceBounded(ctx, projectID)
	if err == nil {
		err = admit(projectID, inst.Status)
	}
	if err == nil {
		err = refuseOnReplica(inst, op)
	}
	if err == nil {
		err = s.refuseOnSourceWithReplicas(inst, op)
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return inst, release, nil
}

// busyRefusal is ErrProjectOperationRunning in words that say what the project is doing.
type busyRefusal struct{ sentence string }

func (b busyRefusal) Error() string { return b.sentence }
func (busyRefusal) Unwrap() error   { return ErrProjectOperationRunning }

// busyWith names the work a project's status shows; other holders leave none there.
var busyWith = map[string]string{
	string(domain.StatusPausing): "paused", string(domain.StatusRestoring): "restored", string(domain.StatusUpgrading): "upgraded",
}

func (s *ProvisioningService) refuseBusy(ctx context.Context, projectID string) error {
	inst, err := s.getInstanceBounded(ctx, projectID)
	if err == nil && (deletionRecorded(inst) || bareDeletionRecorded(inst)) {
		return busyRefusal{ErrScheduledForDeletion.Error()}
	}
	if err == nil && busyWith[inst.Status] != "" {
		return busyRefusal{fmt.Sprintf("This project is being %s. Try again when it is done", busyWith[inst.Status])}
	}
	return fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
}

// ErrReplicaReadOnly refuses a change a read replica cannot take while it streams: it writes to the database, or
// reshapes a cluster that has nothing of its own to reshape. Promoting the replica lifts it (EXC-956).
var ErrReplicaReadOnly = errors.New("a read replica refuses this until it is promoted")

// refusedOnReplica are the operations that run writes in the database, change its copies, or restore it.
var refusedOnReplica = map[ProjectOperation]bool{
	OperationCopies: true, OperationServerless: true, OperationTierChange: true, OperationMajorUpgrade: true, OperationRoleReconcile: true,
	OperationRotation: true, OperationReaderLogin: true, OperationRuntimeLogin: true, OperationMongoUsers: true,
	OperationDocumentDBRealtime: true, OperationAddDatabase: true, OperationRestore: true,
	// A replica takes its settings from its source, and a hot standby refuses lower limits than its source holds.
	OperationTune: true, OperationRetryFailed: true,
}

func refuseOnReplica(inst *domain.DatabaseInstance, op ProjectOperation) error {
	if inst.IsReadReplica() && refusedOnReplica[op] {
		return fmt.Errorf("%w (%s)", ErrReplicaReadOnly, op)
	}
	return nil
}

func generatePassword(length int) string {
	b := make([]byte, length)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)[:length]
}

// orgIDPattern allows lowercase alphanumerics, hyphens, and underscores so
// both DNS-style slugs and UUIDs (which include hyphens) pass through.
var orgIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// errBackupRetentionRange is the one retention ceiling every install has; a hosted platform's own limit is lower
// and says so (see hostedRefusal).
var errBackupRetentionRange = errors.New("backup retention must be 365 days or fewer")

// validateProvisioningRequest performs cheap preflight checks that catch bad input
// before any side effect. Fails return plain errors (not StageError) because no
// project record exists yet — callers surface them as 400 Bad Request.
func validateProvisioningRequest(req domain.ProvisioningRequest) error {
	if err := validateProjectIdentity(req); err != nil {
		return err
	}
	return validateDatabaseRequest(req)
}

// validateProjectIdentity checks the project's name and organisation.
func validateProjectIdentity(req domain.ProvisioningRequest) error {
	if strings.TrimSpace(req.ProjectName) == "" {
		return fmt.Errorf("project name is required")
	}
	if _, ok := domain.NormalizeProjectName(req.ProjectName); !ok {
		return fmt.Errorf("project name must be %d characters or fewer", domain.MaxProjectNameLength)
	}

	org := strings.TrimSpace(req.OrgID)
	if org == "" {
		return fmt.Errorf("org id is required")
	}
	if len(org) > 36 {
		return fmt.Errorf("org id must be 36 characters or fewer")
	}
	if !orgIDPattern.MatchString(org) {
		return fmt.Errorf("org id must contain only lowercase letters, digits, hyphen, or underscore")
	}
	return nil
}

// validateDatabaseRequest checks the settings a database is created with.
func validateDatabaseRequest(req domain.ProvisioningRequest) error {
	if err := checkDatabaseType(req.DBType); err != nil {
		return err
	}
	if req.DBType == domain.MySQL {
		return validateMySQLDatabaseRequest(req)
	}
	if req.MySQLVersion != "" {
		return fmt.Errorf("mysqlVersion applies only to a MySQL project")
	}
	// EXC-408: the major is required and is checked against the image
	// catalogue. There is deliberately no default: silently provisioning on a
	// major the caller did not ask for is how a project ends up on bits nobody
	// chose.
	version := strings.TrimSpace(req.PostgresVersion)
	if version == "" {
		return fmt.Errorf("postgresVersion is required (supported: %s)", config.SupportedPostgresMajorsMessage())
	}
	if _, ok := config.LookupPostgresMajor(version); !ok {
		return fmt.Errorf("postgres version %q is not supported (supported: %s)", version, config.SupportedPostgresMajorsMessage())
	}
	if req.DocumentDB && !config.DocumentDBSupported(version) {
		return fmt.Errorf("DocumentDB is not available on postgres %s (available on: %s)", version, config.DocumentDBMajorsMessage())
	}

	if req.Backup != nil && req.Backup.Enabled {
		if req.Backup.Retention < 0 {
			return fmt.Errorf("backup retention must be non-negative")
		}
		if req.Backup.Retention > 365 {
			return errBackupRetentionRange
		}
	}
	return validateOwnerAndTags(req)
}

// canonicalPostgresMajor returns the catalogue's spelling of the major a
// validated request names. What is stored has to be the catalogue's exact
// value, not whatever the caller typed, because every later resolution — the
// restore image above all — is an exact lookup against the catalogue.
func canonicalPostgresMajor(version string) (string, error) {
	entry, ok := config.LookupPostgresMajor(version)
	if !ok {
		return "", fmt.Errorf("postgres version %q is not supported (supported: %s)", version, config.SupportedPostgresMajorsMessage())
	}
	return entry.Major, nil
}

// allocateProjectID returns a fresh project id no registered project holds
// and no deleted one ever held. Every project id in the platform — provisioned
// or restored — comes from here, so no caller can name the project it is
// creating.
func allocateProjectID(store storage.InstanceStore) (string, error) {
	return allocateProjectIDFrom(store, generateProjectRef)
}

func allocateProjectIDFrom(store storage.InstanceStore, draw func() string) (string, error) {
	if store == nil {
		return "", errors.New("allocate project id: instance store not configured")
	}
	for i := 0; i < projectRefAttempts; i++ {
		ref := draw()
		existing, err := store.FindByProjectID(ref)
		if err != nil {
			return "", fmt.Errorf("check project id availability: %w", err)
		}
		if existing != nil {
			continue
		}
		issued, err := keyEverIssued(store, ref)
		if err != nil {
			return "", err
		}
		if !issued {
			return ref, nil
		}
	}
	return "", fmt.Errorf("failed to generate unique project ref after %d attempts", projectRefAttempts)
}

// keyEverIssued asks the store's record of every key it ever issued. An
// error refuses the key: it is never read as "unused".
func keyEverIssued(store storage.InstanceStore, key string) (bool, error) {
	issued, err := store.DatabaseKeyEverIssued(key)
	if err != nil {
		return false, fmt.Errorf("check issued database keys: %w", err)
	}
	return issued, nil
}

// projectRefAttempts bounds the collision retry loop.
const projectRefAttempts = 5

// ErrProjectIDTaken is returned when an operation would build a new project
// on an id another project already holds.
var ErrProjectIDTaken = errors.New("target project id is already registered")

// ErrTargetProjectIDMissing is returned when a restore reaches an adapter
// without a platform-generated target id.
var ErrTargetProjectIDMissing = errors.New("restore: target project id was not allocated")

// assertProjectIDAvailable is the last gate before a restore creates
// namespaces, containers or vault entries: the id must be allocated by the
// platform and still free. Callers run it before any side effect (EXC-415).
func assertProjectIDAvailable(store storage.InstanceStore, projectID string) error {
	if projectID == "" {
		return ErrTargetProjectIDMissing
	}
	if store == nil {
		return errors.New("restore: instance store not configured")
	}
	existing, err := store.FindByProjectID(projectID)
	if err != nil {
		return fmt.Errorf("check target project id: %w", err)
	}
	if existing != nil {
		return ErrProjectIDTaken
	}
	issued, err := keyEverIssued(store, projectID)
	if err != nil {
		return err
	}
	if issued {
		return ErrProjectIDTaken
	}
	return nil
}

// generateProjectRef returns an opaque immutable identifier for a project,
// e.g. "proj-a3k9fx7b2k". Hyphen separator (not underscore) so the ref is a
// valid DNS-1123 label for use directly as K8s namespace, CNPG cluster,
// vault path segment and URL path.
// 10-char alphabet [a-z0-9] → 36^10 ≈ 3.6e15 combinations; collision probability
// with 1M projects is ~10^-4, defended by a retry-on-collision check in the caller.
func generateProjectRef() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 10)
	rand.Read(b)
	out := make([]byte, 10)
	for i, x := range b {
		out[i] = alphabet[int(x)%len(alphabet)]
	}
	return "proj-" + string(out)
}

// defaultProjectReadTimeout bounds the project read made while a lifecycle
// lock is held: the lock must never wait on a full pool without a deadline.
const defaultProjectReadTimeout = 5 * time.Second

// contextInstanceFinder is an InstanceStore that can bound its project read.
type contextInstanceFinder interface {
	FindByProjectIDContext(ctx context.Context, projectID string) (*domain.DatabaseInstance, error)
}

// getInstanceBounded is GetInstance that gives up after the read timeout when
// the store can honour a context.
func (s *ProvisioningService) getInstanceBounded(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	finder, ok := s.store.(contextInstanceFinder)
	if !ok {
		return s.GetInstance(projectID)
	}
	timeout := s.projectReadTimeout
	if timeout <= 0 {
		timeout = defaultProjectReadTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	inst, err := finder.FindByProjectIDContext(readCtx, projectID)
	if err != nil {
		// Our own deadline, not the caller leaving: the pool had no connection
		// in time, which the handlers answer as a retryable 503.
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, fmt.Errorf("%w: reading project %s: %v", storage.ErrPoolBusy, projectID, err)
		}
		return nil, err
	}
	if inst == nil {
		return nil, fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	return inst, nil
}

// DatabaseClusterName is the name of the cluster whose pods carry the database:
// the value of cnpg.io/cluster for Postgres and of app.kubernetes.io/instance for MySQL.
func DatabaseClusterName(mysql bool, projectID string) string {
	if mysql {
		return k8s.MySQLClusterName(domain.NewInfraNames(projectID))
	}
	return domain.NewInfraNames(projectID).PostgresCluster()
}

const mongoFirstCharAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// generateMongoPassword is generatePassword with a first character that is
// alphanumeric: a leading "-" or "_" reads as an option to mongosh and
// drivers. The first character is drawn fresh and uniformly (rejection
// sampling, no modulo skew); the rest are untouched.
func generateMongoPassword(length int) string {
	password := []byte(generatePassword(length))
	password[0] = uniformAlphanumeric()
	return string(password)
}

func uniformAlphanumeric() byte {
	limit := byte(256 - 256%len(mongoFirstCharAlphabet))
	var b [1]byte
	for {
		_, _ = rand.Read(b[:])
		if b[0] < limit {
			return mongoFirstCharAlphabet[int(b[0])%len(mongoFirstCharAlphabet)]
		}
	}
}

// newMongoPassword is the one source of every Mongo login's password; tests
// replace it to pin that each creation site draws from it.
var newMongoPassword = func() string { return generateMongoPassword(mongoUserPasswordLength) }
