package hostmonitor

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/enginestats"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// Client connections by state, the server's cap and the database's size, as
// CNPG's exporter reports them on Kubernetes. Every name is pg_catalog's and
// the database arrives as psql's quoted variable :'db'.
const (
	postgresFiguresSQL = `SELECT pg_catalog.count(*) FILTER (WHERE backend_type OPERATOR(pg_catalog.=) 'client backend'),
	pg_catalog.count(*) FILTER (WHERE backend_type OPERATOR(pg_catalog.=) 'client backend' AND state OPERATOR(pg_catalog.~~) 'idle%'),
	pg_catalog.current_setting('max_connections')::pg_catalog.int4, pg_catalog.pg_database_size(:'db') FROM pg_catalog.pg_stat_activity;
`
	// A DocumentDB project's documents live in the postgres database (EXC-531).
	documentDBFiguresSQL = `SELECT pg_catalog.count(*) FILTER (WHERE backend_type OPERATOR(pg_catalog.=) 'client backend'),
	pg_catalog.count(*) FILTER (WHERE backend_type OPERATOR(pg_catalog.=) 'client backend' AND state OPERATOR(pg_catalog.~~) 'idle%'),
	pg_catalog.current_setting('max_connections')::pg_catalog.int4,
	pg_catalog.pg_database_size(:'db') OPERATOR(pg_catalog.+) pg_catalog.pg_database_size('postgres') FROM pg_catalog.pg_stat_activity;
`
)

// probeConninfo runs the probe as the superuser in the maintenance database,
// never the customer's, with every setting an owner could attach pinned (EXC-623).
const probeConninfo = "dbname=postgres options='-c search_path=pg_catalog,pg_temp -c role=none -c local_preload_libraries= " +
	"-c session_preload_libraries= -c default_transaction_read_only=on -c statement_timeout=5s'"

// Execer runs a command in a managed container, as the provisioners do.
type Execer interface {
	ExecInContainerStdin(ctx context.Context, containerID string, cmd []string, stdin string) (string, error)
}

// probeEvery is how often one project's database is asked for its figures,
// however often its Metrics page is read.
const probeEvery = 50 * time.Second

// probed is a project's last Postgres answer; a failed one holds nil figures.
type probed struct {
	at          time.Time
	connections *service.DatabaseConnections
	size        *int64
	full        *service.FullLook
}

// Databases reads database containers for the metrics loop.
type Databases struct {
	monitor *Monitor
	exec    Execer
	now     func() time.Time
	mu      sync.Mutex
	probes  map[string]probed
	// stillUnsignedAfter is the wait between the two looks at a full database (EXC-1471).
	stillUnsignedAfter time.Duration
}

func NewDatabases(monitor *Monitor, exec Execer) *Databases {
	return &Databases{monitor: monitor, exec: exec, now: time.Now, probes: map[string]probed{},
		stillUnsignedAfter: service.StillUnsignedAfter}
}

// DatabaseFigures joins the container's last sample with what Postgres says.
func (d *Databases) DatabaseFigures(ctx context.Context, inst *domain.DatabaseInstance) (service.SingleHostFigures, error) {
	var figures service.SingleHostFigures
	sample, sampled := d.monitor.Latest(inst.Namespace)
	if !sampled {
		container, err := d.monitor.deps.Engine.Inspect(ctx, inst.Namespace)
		if errors.Is(err, enginestats.ErrNotFound) {
			return figures, nil
		}
		if err != nil {
			return figures, err
		}
		sample = domain.ContainerSample{State: container.State}
	}
	figures.Running = sample.State == "running"
	if !figures.Running {
		return figures, nil
	}
	figures.CPUCores, figures.MemoryBytes = sample.CPUCores, sample.MemoryBytes
	if d.exec != nil {
		switch inst.DBType {
		case domain.PostgreSQL:
			d.addProbed(ctx, inst, &figures, d.probePostgres)
		case domain.MySQL:
			d.addProbed(ctx, inst, &figures, d.probeMySQL)
		}
	}
	return figures, nil
}

// addProbed answers the project's last probe while it is fresh, else probes.
func (d *Databases) addProbed(ctx context.Context, inst *domain.DatabaseInstance, figures *service.SingleHostFigures,
	probe func(context.Context, *domain.DatabaseInstance) (*service.DatabaseConnections, *int64, *service.FullLook)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	last, seen := d.probes[inst.ProjectID]
	if !seen || d.now().Sub(last.at) >= probeEvery {
		last = probed{at: d.now()}
		last.connections, last.size, last.full = probe(ctx, inst)
		d.probes[inst.ProjectID] = last
	}
	figures.Connections, figures.SizeBytes, figures.Full = last.connections, last.size, last.full
}

// probeMySQL reads the size information_schema reports for the project's
// schema, as root over the socket with the statement on stdin (EXC-898).
func (d *Databases) probeMySQL(ctx context.Context, inst *domain.DatabaseInstance) (*service.DatabaseConnections, *int64, *service.FullLook) {
	statement, ok := service.MySQLSizeStatement(inst.DatabaseName)
	if !ok {
		return nil, nil, nil
	}
	client := []string{"mysql", "--socket=" + provisioner.MySQLSocket, "-uroot", "--batch", "--skip-column-names"}
	out, err := d.exec.ExecInContainerStdin(ctx, inst.Namespace, client, statement)
	if err != nil {
		log.Printf("metrics of %s: mysql size: %v", inst.ProjectID, err)
		if strings.Contains(err.Error(), "Too many connections") {
			// Our own backup can hold the one place MySQL keeps for its root, so this is full and not strangers.
			return nil, nil, &service.FullLook{Refused: true}
		}
		return nil, nil, nil
	}
	size, err := service.ParseMySQLSize(out)
	if err != nil {
		log.Printf("metrics of %s: mysql size: unexpected answer", inst.ProjectID)
		return nil, nil, nil
	}
	return nil, &size, nil
}

func (d *Databases) probePostgres(ctx context.Context, inst *domain.DatabaseInstance) (*service.DatabaseConnections, *int64, *service.FullLook) {
	query := postgresFiguresSQL
	if inst.DocumentDB {
		query = documentDBFiguresSQL
	}
	database := inst.DatabaseName
	if database == "" {
		database = "postgres"
	}
	out, err := d.exec.ExecInContainerStdin(ctx, inst.Namespace,
		[]string{"psql", probeConninfo, "-U", "postgres", "-XAt", "-F", "|", "-v", "ON_ERROR_STOP=1", "-v", "db=" + database}, query)
	if err != nil {
		log.Printf("metrics of %s: postgres figures: %v", inst.ProjectID, err)
		if strings.Contains(err.Error(), "too many clients already") {
			return nil, nil, d.lookAtFull(ctx, inst)
		}
		return nil, nil, nil
	}
	values, ok := parseFigures(out)
	if !ok {
		log.Printf("metrics of %s: postgres figures: unexpected answer", inst.ProjectID)
		return nil, nil, nil
	}
	return &service.DatabaseConnections{Total: int(values[0]), Idle: int(values[1]), Max: int(values[2])}, &values[3], nil
}

// parseFigures reads the last line psql printed: four integers.
func parseFigures(out string) ([4]int64, bool) {
	var values [4]int64
	lines := strings.Split(strings.TrimSpace(out), "\n")
	fields := strings.Split(strings.TrimSpace(lines[len(lines)-1]), "|")
	if len(fields) != len(values) {
		return values, false
	}
	for i, field := range fields {
		value, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return values, false
		}
		values[i] = value
	}
	return values, true
}

// lookAtFull asks a Postgres that gave no figures whether it is full, and who fills it.
func (d *Databases) lookAtFull(ctx context.Context, inst *domain.DatabaseInstance) *service.FullLook {
	ask := func() (service.FullLook, error) {
		out, err := d.exec.ExecInContainerStdin(ctx, inst.Namespace, service.PostgresLookCommand(), "")
		if err != nil {
			return service.FullLook{}, err
		}
		return service.ParsePostgresLook(out)
	}
	look, err := ask()
	if err != nil || !look.Refused {
		return nil
	}
	look = service.ConfirmStrangers(ctx, look, d.stillUnsignedAfter, ask)
	return &look
}
