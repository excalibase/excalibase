package provisioner

import (
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// A DocumentDB project on a single Docker or Podman host (EXC-576) is the
// Kubernetes shape without the operator: the catalogue's DocumentDB image as
// the database container, and the upstream gateway as a second container in
// its network namespace, where it reaches Postgres on loopback as the sidecar
// does in the pod.
//
// The catalogue image is a CloudNativePG image: no entrypoint, so the
// container's command initialises the data directory itself, then runs
// postgres with DocumentDB's settings and the platform's pg_hba on the
// command line, where a restored data directory cannot override them.

const (
	// documentDBDataVolume is the image's postgres home, owned by its user,
	// so the anonymous volume there starts writable; PGDATA is beneath it.
	documentDBDataVolume = "/var/lib/postgresql"
	// DocumentDBDataDir is the data directory inside the database container.
	DocumentDBDataDir = documentDBDataVolume + "/data"
	// documentDBSocketDir is where the image's postgres puts its socket.
	documentDBSocketDir = "/var/run/postgresql"
	documentDBHBAFile   = "/tmp/excalibase_pg_hba.conf"
	// SIGINT is postgres's fast shutdown, and the gateway leaves on it; both
	// ignore or linger on the engine's default SIGTERM.
	documentDBStopSignal = "SIGINT"
)

// DocumentDBImageOwner is the uid and gid the catalogue image's postgres runs
// as; a restored data directory must belong to them.
var DocumentDBImageOwner = FileOwner{UID: 26, GID: 102}

// FileOwner is who owns the files a tar written into a container carries.
type FileOwner struct{ UID, GID int }

// DatabaseContainerName is a project's database container, Postgres or
// DocumentDB.
// postgresContainerRole is the role the Postgres container plays in a database's infra names.
const postgresContainerRole = "postgres"

func DatabaseContainerName(projectID string) string {
	return domain.NewInfraNames(projectID).DockerContainer(postgresContainerRole)
}

// DocumentDBGatewayName is the gateway container's name.
func DocumentDBGatewayName(projectID string) string {
	return domain.NewInfraNames(projectID).DockerContainer("documentdb")
}

// DocumentDBDatabaseSpec is the database container of a DocumentDB project,
// for a new project and a restored one alike; owner is the project's login.
func DocumentDBDatabaseSpec(projectID, major, dbName, password, owner string, limits ContainerLimits, ports DocumentDBPorts) (ContainerSpec, error) {
	image, err := config.DockerDocumentDBImage(major)
	if err != nil {
		return ContainerSpec{}, err
	}
	return ContainerSpec{
		Name:  DatabaseContainerName(projectID),
		Image: image,
		Env: map[string]string{
			"PGDATA":            DocumentDBDataDir,
			"POSTGRES_DB":       dbName,
			"POSTGRES_PASSWORD": password,
		},
		Cmd:        []string{"bash", "-c", documentDBStartScript(owner, dbName)},
		Ports:      map[string]string{"5432": ports.Postgres, strconv.Itoa(config.DocumentDBGatewayPort): ports.Mongo},
		Limits:     limits,
		DataVolume: documentDBDataVolume,
		Project:    projectID,
		StopSignal: documentDBStopSignal,
	}, nil
}

// documentDBStartScript initialises an empty data directory the way the
// official image's entrypoint does (superuser password, the project's
// database), writes the platform's pg_hba and runs postgres.
func documentDBStartScript(owner, dbName string) string {
	return `set -eu
if [ ! -s "$PGDATA/PG_VERSION" ]; then
  pwfile=$(mktemp)
  printf '%s' "$POSTGRES_PASSWORD" > "$pwfile"
  initdb -D "$PGDATA" -U ` + defaultPostgresSuperuser + ` --pwfile="$pwfile" --auth-local=trust --auth-host=scram-sha-256 -E UTF8 --locale=C.UTF-8 >/dev/null
  rm -f "$pwfile"
  printf 'CREATE DATABASE "%s";\n' "${POSTGRES_DB//\"/\"\"}" | postgres --single -D "$PGDATA" postgres >/dev/null
fi
cat > ` + documentDBHBAFile + ` <<'HBA'
` + strings.Join(DocumentDBHBA(owner, dbName), "\n") + `
HBA
exec postgres -D "$PGDATA" ` + strings.Join(documentDBServerArgs(), " ")
}

// documentDBServerArgs are postgres's settings, quoted for the shell. They
// are config.DocumentDB*'s, as the Kubernetes cluster spec sets them.
func documentDBServerArgs() []string {
	settings := [][2]string{
		{"listen_addresses", "*"},
		{"log_line_prefix", SingleHostLogLinePrefix},
		{"hba_file", documentDBHBAFile},
		{"shared_preload_libraries", strings.Join(config.DocumentDBPreloadLibraries(), ",")},
		{config.DocumentDBCronDatabaseSetting, config.DocumentDBDatabase},
		{"cron.host", documentDBSocketDir},
		{"documentdb.localhost_connection_string", "host=" + documentDBSocketDir},
	}
	args := make([]string, 0, len(settings))
	for _, setting := range settings {
		args = append(args, "-c '"+setting[0]+"="+setting[1]+"'")
	}
	return args
}

// DocumentDBHBA is the database's pg_hba. Kubernetes' rules for the network
// and loopback, where the gateway opens sessions as itself and as the roles
// clients log in as: the owner and the Mongo users, never the superuser, whom
// no password admits from the network. The
// socket, which only the container's own postgres user can reach (the gateway
// shares the network, not the filesystem), is trusted, as the official image
// trusts it. An owner that is not a plain role name gets no line. The reader
// reaches only the project's database.
func DocumentDBHBA(owner, dbName string) []string {
	lines := []string{"local all all trust", "local replication all trust"}
	roles := []string{config.DocumentDBGatewayRole}
	if domain.ValidateMasterUsername(owner) == nil {
		roles = append(roles, owner)
	}
	for _, role := range append(roles, "+"+config.DocumentDBMongoUsersGroup) {
		lines = append(lines, "host all "+role+" 127.0.0.1/32 trust", "host all "+role+" ::1/128 trust")
	}
	lines = append(lines, pgroles.ReaderHBA("host", dbName)...)
	return append(lines,
		"host all +"+config.DocumentDBMongoUsersGroup+" all reject",
		superuserNetworkReject,
		"host all all all scram-sha-256")
}

// bootstrapDocumentDB creates what the gateway logs in as, before it starts,
// as CloudNativePG's initdb does on Kubernetes. Idempotent.
func (p *DockerPostgreSQLProvisioner) bootstrapDocumentDB(ctx context.Context, containerID string) error {
	script := documentDBBootstrapScript(p.documentDBRealtime)
	_, err := dbscript.Psql(ctx, script, p.scriptInto(containerID, psqlScript(config.DocumentDBDatabase)))
	if err != nil {
		return fmt.Errorf("bootstrap %s: %w", config.DocumentDBExtension, err)
	}
	return nil
}

// psqlScript runs statements from stdin, stopping at the first error.
func psqlScript(database string) []string {
	return []string{"psql", "-U", defaultPostgresSuperuser, "-d", database, "-q", "-v", "ON_ERROR_STOP=1", "-f", "-"}
}

// documentDBReadyTimeout covers initdb on a slow disk before postgres listens.
const documentDBReadyTimeout = 3 * time.Minute

// provisionDocumentDB builds a DocumentDB project: the database, the objects
// the gateway needs, then the gateway. A failure leaves the containers for the
// provision's failure handling, as a Postgres project's is left.
func (p *DockerPostgreSQLProvisioner) provisionDocumentDB(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, owner string, cb StageCallback) (*ProvisioningResult, error) {
	limits, err := LimitsForTier(tier)
	if err != nil {
		return nil, err
	}
	databaseLimits, gatewayLimits := DocumentDBLimits(limits)
	dbName := databaseNameOrDefault(req.DatabaseName)
	superuserPassword := generatePassword()
	ports, err := p.DocumentDBPorts(ctx, req.ProjectName)
	if err != nil {
		return nil, err
	}
	spec, err := DocumentDBDatabaseSpec(req.ProjectName, req.PostgresVersion, dbName, superuserPassword, owner, databaseLimits, ports)
	if err != nil {
		return nil, err
	}
	cb(domain.StageContainerCreation)
	containerID, err := CreateOnNewDataVolume(ctx, p.docker, spec)
	if err != nil {
		return nil, fmt.Errorf("create container: %w", err)
	}
	if err := p.StartHoldingPort(ctx, containerID); err != nil {
		return nil, fmt.Errorf("start container: %w", err)
	}
	cb(domain.StageWaitingForReady)
	if err := p.startDatabase(ctx, containerID, dbName, documentDBReadyTimeout); err != nil {
		return nil, err
	}
	if err := p.setCreationSettings(ctx, containerID, dbName, tier, documentDBReadyTimeout); err != nil {
		return nil, err
	}
	cb(domain.StageCredentialGeneration)
	if err := p.enableArchive(ctx, req, containerID, dbName, DocumentDBImageOwner, documentDBReadyTimeout, tier); err != nil {
		return nil, err
	}
	if p.documentDBRealtime {
		if err := p.decodeLogically(ctx, containerID, slotWALCap(tier)); err != nil {
			return nil, err
		}
	}
	if err := p.bootstrapDocumentDB(ctx, containerID); err != nil {
		return nil, err
	}
	ownerPassword, err := p.createOwner(ctx, containerID, dbName, owner)
	if err != nil {
		return nil, err
	}
	if err := StartDocumentDBGateway(ctx, p.docker, req.ProjectName, containerID, gatewayLimits); err != nil {
		return nil, err
	}
	cb(domain.StageCompleted)
	return &ProvisioningResult{
		Host:         spec.Name,
		Port:         5432,
		DatabaseName: dbName,
		Username:     owner,
		Password:     ownerPassword,
		Namespace:    containerID,
		// Postgres serves no TLS here, as for a Postgres project; the gateway does.
		SSLMode: "disable",
	}, nil
}
