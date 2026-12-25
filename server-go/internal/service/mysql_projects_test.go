package service

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/features"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/mysqlkeepalive"
	"github.com/excalibase/provisioning-poc/internal/mysqltls"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/testca"
	corev1 "k8s.io/api/core/v1"
)

// ADR 0041, EXC-583: MySQL projects on MOCO.

func setupMySQLTest(t *testing.T) (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient) {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	mock.AutoReconcileClusters = true
	mock.WildcardExecOutput = "1\n"
	mysql := provisioner.NewMySQLProvisioner(mock)
	poll := provisioner.NewPoller(time.Millisecond, 100*time.Millisecond)
	mysql.SetPollers(poll, poll)
	svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, ""), mysql)
	svc.SetBackgroundRunner(func(run func()) { run() })
	return svc, store, mock
}

func mysqlProvisionRequest(version string) domain.ProvisioningRequest {
	return domain.ProvisioningRequest{ProjectName: "shop", OrgID: "org1", DBType: domain.MySQL, MySQLVersion: version}
}

func TestValidateMySQLRequest(t *testing.T) {
	if err := validateProvisioningRequest(mysqlProvisionRequest("")); err != nil {
		t.Errorf("a MySQL request naming no version takes the newest: %v", err)
	}
	if err := validateProvisioningRequest(mysqlProvisionRequest("8.4.9")); err != nil {
		t.Errorf("a catalogued version: %v", err)
	}
	refused := map[string]func(*domain.ProvisioningRequest){
		"unknown version":  func(r *domain.ProvisioningRequest) { r.MySQLVersion = "8.0.46" },
		"postgres version": func(r *domain.ProvisioningRequest) { r.PostgresVersion = "17" },
		"documentdb":       func(r *domain.ProvisioningRequest) { r.DocumentDB = true },
		"postgres settings": func(r *domain.ProvisioningRequest) {
			r.Parameters = map[string]string{"work_mem": "4MB"}
		},
		"a backup schedule": func(r *domain.ProvisioningRequest) {
			r.Backup = &domain.BackupSettings{Enabled: true, Schedule: "0 3 * * *"}
		},
	}
	for name, change := range refused {
		req := mysqlProvisionRequest("")
		change(&req)
		if err := validateProvisioningRequest(req); err == nil {
			t.Errorf("%s was accepted on a MySQL project", name)
		}
	}
	pg := provisionRequest("17")
	pg.MySQLVersion = "8.4.10"
	if err := validateProvisioningRequest(pg); err == nil {
		t.Error("a Postgres request naming a MySQL version was accepted")
	}
}

// A MySQL request with no MySQL provisioner registered is refused before any
// row or credential exists.
func TestProvisionMySQLRefusedWhenNotRegistered(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	if _, err := svc.Provision(context.Background(), mysqlProvisionRequest("")); err == nil ||
		!strings.Contains(err.Error(), "unsupported database type") {
		t.Fatalf("err = %v", err)
	}
	if all, _ := store.FindAll(); len(all) != 0 {
		t.Errorf("a refused request left %d rows", len(all))
	}
}

func provisionMySQL(t *testing.T, svc *ProvisioningService, store *storage.FileSystemStore, version string) *domain.DatabaseInstance {
	t.Helper()
	resp, err := svc.Provision(context.Background(), mysqlProvisionRequest(version))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if resp.Status != "ACTIVE" {
		t.Fatalf("status %s: %s", resp.Status, resp.FailureReason)
	}
	inst, err := store.FindByProjectID(resp.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

func TestProvisionMySQLProject(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	if inst.DBType != domain.MySQL || inst.MySQLVersion != config.DefaultMySQLVersion() || inst.PostgresVersion != "" {
		t.Errorf("recorded %s mysql=%q postgres=%q", inst.DBType, inst.MySQLVersion, inst.PostgresVersion)
	}
	if inst.Host != k8s.MySQLPrimaryHost(inst.Infra, inst.Namespace) || inst.Port == nil || *inst.Port != 3306 {
		t.Errorf("endpoint %s:%v", inst.Host, inst.Port)
	}
	if inst.BackupEnabled == nil || !*inst.BackupEnabled || inst.BackupSchedule != config.DefaultBackupSchedule {
		t.Errorf("a Free MySQL project is backed up once a day; recorded %v %q", inst.BackupEnabled, inst.BackupSchedule)
	}
	for _, cmd := range mock.ExecCommands {
		if strings.Contains(cmd, "psql") {
			t.Errorf("Postgres SQL ran against a MySQL project: %s", cmd)
		}
	}
	if len(mock.HelmReleases) != 0 {
		t.Errorf("a watcher was deployed for a MySQL project: %v", mock.HelmReleases)
	}
	if _, ok := mock.CRDs[inst.Namespace+"/"+inst.ProjectID+"-mysql"]; !ok {
		t.Error("no MySQLCluster")
	}
}

func TestUpgradeMySQLMovesToTheNewestPatch(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "8.4.9")
	newest := config.DefaultMySQLVersion()
	runMySQLVersion(t, mock, inst.Namespace, newest)
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, newest); err != nil {
		t.Fatalf("UpgradeVersion: %v", err)
	}
	image, _ := config.MySQLImage(newest)
	if got := k8s.MySQLClusterImage(mock.CRDs[inst.Namespace+"/"+inst.ProjectID+"-mysql"]); got != image {
		t.Errorf("image %s", got)
	}
	again, _ := store.FindByProjectID(inst.ProjectID)
	if again.MySQLVersion != newest {
		t.Errorf("recorded %s", again.MySQLVersion)
	}
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, newest); err != nil {
		t.Errorf("repeating the upgrade it already has: %v", err)
	}
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, "8.4.9"); err == nil {
		t.Error("a downgrade was accepted")
	}
}

// Changes only a Postgres cluster takes are refused, not attempted; the
// plan a MySQL cluster runs reads like any other.
func TestPostgresOnlyClusterChangesRefuseMySQL(t *testing.T) {
	svc, store, _ := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	if err := svc.TuneParameters(context.Background(), inst.ProjectID, map[string]string{"work_mem": "8MB"}); !errors.Is(err, ErrNotForMySQL) {
		t.Errorf("TuneParameters: %v", err)
	}
	// The Free plan's disk is fixed (EXC-1244 grows MySQL disks up to the plan's).
	if err := svc.ResizeStorage(context.Background(), inst.ProjectID, "10Gi"); !errors.Is(err, ErrStorageAbovePlan) {
		t.Errorf("ResizeStorage: %v", err)
	}
	settings, err := svc.ClusterSettings(context.Background(), inst.ProjectID)
	if err != nil || settings.Instances != 1 || settings.Memory != "1Gi" || len(settings.TunableParameters) != 0 {
		t.Errorf("ClusterSettings: %+v %v", settings, err)
	}
}

func TestDeprovisionMySQLLeavesNothing(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	if err := svc.SetDeletionProtection(inst.ProjectID, false); err != nil {
		t.Fatal(err)
	}
	if err := svc.Deprovision(context.Background(), inst.ProjectID); err != nil {
		t.Fatalf("Deprovision: %v", err)
	}
	if mock.Namespaces[inst.Namespace] {
		t.Error("namespace left")
	}
	if slices.ContainsFunc(mock.Calls, func(c string) bool { return strings.Contains(c, "-postgres") }) {
		t.Errorf("a Postgres resource was touched: %v", mock.Calls)
	}
	if got, _ := store.FindByProjectID(inst.ProjectID); got != nil {
		t.Error("row left")
	}
}

// A resumed MySQL project has no CDC watcher to put back (realtime on MySQL
// is a later phase); the Postgres watcher must never be installed for it.
func TestRestartReplicationSkipsMySQL(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	if err := svc.RestartReplication(context.Background(), inst); err != nil {
		t.Fatalf("RestartReplication: %v", err)
	}
	if len(mock.HelmReleases) != 0 {
		t.Errorf("a watcher was installed: %v", mock.HelmReleases)
	}
}

// A project created without a database can take a MySQL one later.
func TestAddingAMySQLDatabaseToAProjectWithout(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	created := createWithoutDatabase(t, svc)
	if _, err := svc.AddDatabase(context.Background(), created.ProjectID, domain.ProvisioningRequest{DBType: domain.MySQL}); err != nil {
		t.Fatalf("AddDatabase: %v", err)
	}
	inst, _ := store.FindByProjectID(created.ProjectID)
	if inst.NoDatabase || inst.DBType != domain.MySQL || inst.MySQLVersion != config.DefaultMySQLVersion() || inst.Status != "ACTIVE" {
		t.Errorf("recorded noDatabase=%v %s %q %s", inst.NoDatabase, inst.DBType, inst.MySQLVersion, inst.Status)
	}
	if _, ok := mock.CRDs[inst.Namespace+"/"+inst.ProjectID+"-mysql"]; !ok {
		t.Error("no MySQLCluster")
	}
}

// A MySQL Free project is admitted on what it really asks for, MySQL's 1Gi
// floor, not the 512Mi a Postgres Free project fits in.
func TestMySQLIsAdmittedOnItsMemoryFloor(t *testing.T) {
	svc, _, mock := setupMySQLTest(t)
	svc.capacityHeadroomPercent = 0
	free, _ := config.GetTierConfig(domain.Free)
	mysqlFree, _ := config.MySQLPlan(free)
	_, postgresMem, _ := TierResourceFootprint(free)
	_, mysqlMem, _ := TierResourceFootprint(mysqlFree)
	room := postgresMem + (mysqlMem-postgresMem)/2
	mock.Capacity = k8s.ClusterCapacity{AllocatableCPUMilli: 32000, AllocatableMemBytes: room,
		Nodes: []k8s.NodeCapacity{{Name: "node-0", AllocatableCPUMilli: 32000, AllocatableMemBytes: room}}}

	if _, err := svc.Provision(context.Background(), mysqlProvisionRequest("")); err == nil {
		t.Fatal("a MySQL project was admitted without room for its 1Gi")
	}
	if _, err := svc.Provision(context.Background(), provisionRequest("17")); err != nil {
		t.Errorf("a Postgres Free project fits the same room: %v", err)
	}
}

// A MySQL add interrupted by a restart is cleaned up by the MySQL
// provisioner; the Postgres one would leave the MOCO cluster behind.
func TestRecoveringAnInterruptedMySQLAddRemovesTheMOCOCluster(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	created := createWithoutDatabase(t, svc)
	inst, _ := store.FindByProjectID(created.ProjectID)
	image, _ := config.MySQLImage(config.DefaultMySQLVersion())
	cluster, _ := k8s.BuildMySQLCluster(k8s.MySQLClusterOpts{ProjectID: inst.ProjectID, Namespace: inst.Namespace, Image: image,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "1Gi", CPU: "0.5"}})
	if err := mock.ApplyCRD(context.Background(), k8s.MOCOClusterGVR, inst.Namespace, cluster); err != nil {
		t.Fatal(err)
	}
	inst.DBType, inst.MySQLVersion, inst.Status = domain.MySQL, config.DefaultMySQLVersion(), string(domain.StatusProvisioning)
	if err := store.UpdateIfStatus(inst, string(domain.StatusActive)); err != nil {
		t.Fatal(err)
	}
	if recovered := svc.RecoverInterruptedDatabaseAdds(context.Background()); len(recovered) != 1 {
		t.Fatalf("recovered %v", recovered)
	}
	if _, left := mock.CRDs[inst.Namespace+"/"+k8s.MySQLClusterName(inst.Infra)]; left {
		t.Error("the MOCO cluster of the interrupted add was left behind")
	}
}

func TestAProjectWithoutADatabaseRefusesAMySQLVersion(t *testing.T) {
	svc, _, _ := setupMySQLTest(t)
	_, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "apps only", OrgID: "org1", OwnerID: testUser1, NoDatabase: true, MySQLVersion: "8.4.10",
	})
	if !errors.Is(err, ErrDatabaseSettingsWithoutDatabase) {
		t.Errorf("err = %v", err)
	}
}

// A MySQL project is deleted with its cluster.
func TestDeprovisionRemovesAMySQLProject(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	inst := provisionMySQL(t, svc, store, "")
	if err := svc.SetDeletionProtection(inst.ProjectID, false); err != nil {
		t.Fatal(err)
	}
	if err := svc.Deprovision(context.Background(), inst.ProjectID); err != nil {
		t.Fatalf("Deprovision: %v", err)
	}
	if _, left := mock.CRDs[inst.Namespace+"/"+k8s.MySQLClusterName(inst.Infra)]; left {
		t.Error("the cluster was left behind")
	}
}

// ADR 0041 decision 5: the platform users exist and their logins are filed in
// vault as MySQL records, each on the database it works in.
func TestMySQLProjectFilesItsPlatformLogins(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	vault := svc.vault.(*fakeVault)
	databases := map[string]string{roleAdmin: "app", roleApp: "app", roleAuthAdmin: "auth", roleWatcher: "app"}
	for role, database := range databases {
		record, err := vault.Get(vaultCredentialPath(inst.ProjectID, role))
		if err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if record["sslrootcert"] != string(k8s.MockMySQLCA()["tls.crt"]) {
			t.Errorf("%s record does not carry the project's server CA (EXC-589)", role)
		}
		if record["engine"] != "mysql" || record["tls"] != "required" || record["database"] != database ||
			record["username"] != role || record["port"] != "3306" || len(record["password"]) < 32 ||
			record["host"] != k8s.MySQLPrimaryHost(inst.Infra, inst.Namespace) {
			t.Errorf("%s record %v", role, record)
		}
	}
	if inst.Username != roleAdmin {
		t.Errorf("owner login %q", inst.Username)
	}
	created := strings.Join(mock.ExecStdin, "\n")
	for role := range databases {
		if !strings.Contains(created, "CREATE USER IF NOT EXISTS '"+role+"'@'%'") {
			t.Errorf("%s was not created", role)
		}
	}
}

func TestMySQLCredentialsAreMySQLConnectionStrings(t *testing.T) {
	svc, store, _ := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	creds, err := svc.GetCredentials(context.Background(), inst.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Engine != "mysql" || creds.Username != "admin" || creds.Password != "" || creds.SSLMode != "VERIFY_IDENTITY" ||
		creds.ConnectionURL != strings.ReplaceAll(hostPortPlaceholders.Replace(domain.MySQLURL(hostSentinel, portSentinel, "admin", passwordSentinel, "app")), passwordSentinel, "<password>") ||
		creds.JDBCURL != hostPortPlaceholders.Replace(domain.MySQLJDBCURL(hostSentinel, portSentinel, "app")) {
		t.Errorf("credentials %+v", creds)
	}
}

// Rotation replaces the MySQL logins through ALTER USER on the primary, sent
// on stdin, and files them back as MySQL records; the watcher is left as is.
func TestRotatingMySQLCredentials(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	svc.SetCredentialVerifier(&fakeRoleVerifier{})
	inst := provisionMySQL(t, svc, store, "")
	vault := svc.vault.(*fakeVault)
	before := map[string]string{}
	for _, role := range []string{roleAdmin, roleApp, roleAuthAdmin, roleWatcher} {
		record, _ := vault.Get(vaultCredentialPath(inst.ProjectID, role))
		before[role] = record["password"]
	}
	stdinBefore := len(mock.ExecStdin)
	creds, err := svc.RotateCredentials(context.Background(), inst.ProjectID)
	if err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	for _, role := range []string{roleAdmin, roleApp, roleAuthAdmin} {
		record, _ := vault.Get(vaultCredentialPath(inst.ProjectID, role))
		if record["password"] == before[role] || record["engine"] != "mysql" || record["username"] != role {
			t.Errorf("%s not rotated as a MySQL login: %v", role, record)
		}
		if !strings.Contains(strings.Join(mock.ExecStdin[stdinBefore:], "\n"), "ALTER USER '"+role+"'@'%' IDENTIFIED BY '"+record["password"]+"'") {
			t.Errorf("%s: no ALTER USER on stdin", role)
		}
	}
	if record, _ := vault.Get(vaultCredentialPath(inst.ProjectID, roleAuthAdmin)); record["database"] != "auth" {
		t.Errorf("auth_admin record moved off its database: %v", record)
	}
	if record, _ := vault.Get(vaultCredentialPath(inst.ProjectID, roleWatcher)); record["password"] != before[roleWatcher] {
		t.Error("the watcher login was rotated")
	}
	if creds.Engine != "mysql" || !strings.HasPrefix(creds.ConnectionURL, "mysql://admin:") {
		t.Errorf("answered %+v", creds)
	}
	for _, cmd := range mock.ExecCommands {
		if strings.Contains(cmd, "psql") {
			t.Errorf("Postgres ran against a MySQL project: %s", cmd)
		}
	}
}

// EXC-589: a rotated login keeps the CA its clients verify the server with.
func TestRotatingMySQLCredentialsKeepsTheServerCA(t *testing.T) {
	svc, store, _ := setupMySQLTest(t)
	svc.SetCredentialVerifier(&fakeRoleVerifier{})
	inst := provisionMySQL(t, svc, store, "")
	if _, err := svc.RotateCredentials(context.Background(), inst.ProjectID); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	for _, role := range []string{roleAdmin, roleApp, roleAuthAdmin} {
		record, _ := svc.vault.Get(vaultCredentialPath(inst.ProjectID, role))
		if record["sslrootcert"] != string(k8s.MockMySQLCA()["tls.crt"]) {
			t.Errorf("%s lost its server CA in the rotation", role)
		}
	}
}

// The verifier opens MySQL over TLS, verifying the server against the
// project's CA and its recorded host even through a port-forward (EXC-589),
// and names no database, so every platform user, auth_admin included, can be
// proved.
func TestMySQLVerifyConfig(t *testing.T) {
	port := 3306
	host := "moco-p-mysql-primary.ns.svc.cluster.local"
	inst := &domain.DatabaseInstance{DBType: domain.MySQL, Host: host, Port: &port}
	ca := testca.New(t, "p MySQL CA")
	config, err := mysqlVerifyConfig(inst, "auth_admin", "pw", dsnOverrides{}, ca.PEM)
	if err != nil {
		t.Fatal(err)
	}
	if config.Addr != host+":3306" || config.User != "auth_admin" ||
		config.Passwd != "pw" || config.DBName != "" || config.Net != mysqlkeepalive.DialName {
		t.Errorf("config %+v", config)
	}
	forwarded, err := mysqlVerifyConfig(inst, "admin", "pw", dsnOverrides{host: "127.0.0.1", port: "13306"}, ca.PEM)
	if err != nil || forwarded.Addr != "127.0.0.1:13306" {
		t.Fatalf("override: %v %v", forwarded, err)
	}
	for _, c := range []*mysql.Config{config, forwarded} {
		if c.TLS == nil || c.TLS.ServerName != host {
			t.Fatalf("TLS %+v", c.TLS)
		}
		if _, err := ca.Issue(t, host).Cert.Verify(x509.VerifyOptions{Roots: c.TLS.RootCAs, DNSName: host}); err != nil {
			t.Errorf("the project's certificate is refused: %v", err)
		}
		if _, err := testca.New(t, "other").Issue(t, host).Cert.Verify(x509.VerifyOptions{Roots: c.TLS.RootCAs, DNSName: host}); err == nil {
			t.Error("another CA's certificate is accepted")
		}
	}
	if _, err := mysqlVerifyConfig(inst, "admin", "pw", dsnOverrides{}, ""); !errors.Is(err, mysqltls.ErrNoServerCA) {
		t.Errorf("no CA: %v", err)
	}
}

func TestAMySQLOwnerIsCreatedWithTheChosenPasswordAndShownOnlyAsATemplate(t *testing.T) {
	svc, store, _ := setupMySQLTest(t)
	svc.SetFeatures(features.NewStatic())
	request := mysqlProvisionRequest("")
	request.OwnerPassword = chosenOwnerPassword
	resp, err := svc.Provision(context.Background(), request)
	if err != nil || resp.Status != "ACTIVE" {
		t.Fatalf("Provision: %v %+v", err, resp)
	}
	inst, err := store.FindByProjectID(resp.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.OwnerPassword(inst.ProjectID); got != chosenOwnerPassword {
		t.Errorf("the vault holds %q for the MySQL owner", got)
	}
	creds, err := svc.GetCredentials(context.Background(), inst.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if creds.Password != "" || strings.Contains(creds.ConnectionURL, chosenOwnerPassword) ||
		!strings.Contains(creds.ConnectionURL, "<password>@<host>:<port>") || !strings.Contains(creds.JDBCURL, "<host>:<port>") {
		t.Errorf("credentials %+v", creds)
	}
}

// EXC-1084: the refusal says what is true now, not the old hourly / 6-hourly plan schedules.
func TestErrMySQLBackupScheduleFixed_NamesTheDailyBackup(t *testing.T) {
	text := ErrMySQLBackupScheduleFixed.Error()
	for _, stale := range []string{"hourly", "6 hours", "Standard", "Free"} {
		if strings.Contains(text, stale) {
			t.Errorf("the refusal still says %q: %s", stale, text)
		}
	}
	if !strings.Contains(text, "once a day") {
		t.Errorf("the refusal does not name the daily backup: %s", text)
	}
}

// The row says what the servers run: an upgrade whose rollout never completes is not recorded, and asking
// again records it once the servers are on it.
func TestUpgradeMySQLIsRecordedOnlyOnceTheServersRunIt(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "8.4.9")
	newest := config.DefaultMySQLVersion()
	recorded := func() string {
		row, err := store.FindByProjectID(inst.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		return row.MySQLVersion
	}

	runMySQLVersion(t, mock, inst.Namespace, "8.4.9")
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, newest); err != nil {
		t.Fatalf("UpgradeVersion: %v", err)
	}
	if got := recorded(); got != "8.4.9" {
		t.Fatalf("recorded %s while the servers still run 8.4.9", got)
	}

	runMySQLVersion(t, mock, inst.Namespace, newest)
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, newest); err != nil {
		t.Fatalf("asking again: %v", err)
	}
	if got := recorded(); got != newest {
		t.Errorf("recorded %s once the servers run %s", got, newest)
	}
}

// runMySQLVersion puts the project's one instance on version, as the operator's rollout would.
func runMySQLVersion(t *testing.T, mock *k8s.MockClient, namespace, version string) {
	t.Helper()
	image, err := config.MySQLImage(version)
	if err != nil {
		t.Fatal(err)
	}
	if mock.Pods == nil {
		mock.Pods = map[string][]corev1.Pod{}
	}
	mock.Pods[namespace] = []corev1.Pod{{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "mysqld", Image: image}}}}}
}

// EXC-1241: a rollout that never completes is said on the project, not only in the log, and the sentence goes
// once the upgrade is asked for again or the servers run it.
func TestAMySQLUpgradeThatDoesNotFinishIsSaidOnTheProject(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "8.4.9")
	newest := config.DefaultMySQLVersion()
	said := func() string {
		row, err := store.FindByProjectID(inst.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		return row.FailureReason
	}

	runMySQLVersion(t, mock, inst.Namespace, "8.4.9")
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, newest); err != nil {
		t.Fatalf("UpgradeVersion: %v", err)
	}
	if want := fmt.Sprintf(MySQLUpgradeUnfinishedFormat, newest); said() != want {
		t.Fatalf("project says %q, want %q", said(), want)
	}

	runMySQLVersion(t, mock, inst.Namespace, newest)
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, newest); err != nil {
		t.Fatalf("asking again: %v", err)
	}
	if said() != "" {
		t.Errorf("project still says %q once the servers run %s", said(), newest)
	}
}
