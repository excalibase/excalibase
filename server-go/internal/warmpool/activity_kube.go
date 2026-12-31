package warmpool

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// activitySQL reads the app databases (every database but postgres and the
// templates): one counters line, then one line per session. Times are Unix
// milliseconds on the database's own clock. Housekeeping is an empty query
// (pgjdbc's ping), SELECT 1, or SET, RESET, SHOW and DISCARD statements alone:
// the engine opens each pool connection with two SETs in one query. The
// statement count needs pg_stat_statements, which every project database has
// (EXC-654); without it the query fails and the database stays awake.
//
// The platform's own statements carry platformsql.Marker after their first
// keyword (EXC-1082). Both housekeeping tests read the text without it, so a
// marked ping is still a ping and cannot keep a database awake.
const (
	markerPattern = `/\* excalibase:platform \*/ ?`
	// The two expressions read a statement text with the marker taken out.
	withoutQuery   = `regexp_replace(q.query, '` + markerPattern + `', '')`
	withoutSession = `regexp_replace(a.query, '` + markerPattern + `', '')`
	// platformRoles are the logins the platform and CloudNativePG work as on
	// their own; no client holds them.
	platformRoles = `'postgres', 'streaming_replica', 'cnpg_metrics_exporter', 'cdc_watcher', 'excalibase_scheduler'`
	// pingStatement matches a counted SELECT of one constant, a driver's or a
	// pool's ping. pingSession matches a session whose last query was only
	// housekeeping.
	pingStatement = `'^\s*select\s+\$\d+\s*;?\s*$'`
	pingSession   = `'^(\s*(select\s+1|(set|reset|show|discard)(\s[^;]*)?)?\s*;)*\s*(select\s+1|(set|reset|show|discard)(\s[^;]*)?)?\s*$'`
)

const activitySQL = `SELECT 'c|' || (extract(epoch FROM now()) * 1000)::bigint
  || '|' || (SELECT coalesce(sum(q.calls), 0) FROM :stats.pg_stat_statements q
    JOIN pg_database d ON d.oid = q.dbid JOIN pg_roles r ON r.oid = q.userid
    WHERE d.datallowconn AND NOT d.datistemplate AND d.datname <> 'postgres'
    AND r.rolname NOT IN (` + platformRoles + `)
    AND ` + withoutQuery + ` !~* ` + pingStatement + `)
  || '|' || (SELECT coalesce(extract(epoch FROM stats_reset)::bigint, 0) FROM :stats.pg_stat_statements_info)
UNION ALL
SELECT 's|' || (extract(epoch FROM a.backend_start) * 1000)::bigint
  || '|' || coalesce((extract(epoch FROM a.state_change) * 1000)::bigint, 0)
  || '|' || coalesce(a.state, '')
  || '|' || CASE WHEN ` + withoutSession + ` ~* ` + pingSession + ` THEN 'h' ELSE 'w' END
  || '|' || CASE WHEN a.backend_type = 'client backend' AND a.usename NOT IN (` + platformRoles + `) THEN 'c' ELSE 'p' END
FROM pg_stat_activity a JOIN pg_database d ON d.oid = a.datid
WHERE d.datallowconn AND NOT d.datistemplate AND d.datname <> 'postgres' AND a.pid <> pg_backend_pid()`

// activityScript reads as the superuser, so its names are pinned, and the
// statements view comes from the schema its extension is in.
const activityScript = `PGOPTIONS='-c search_path=pg_catalog,pg_temp' psql -U postgres -d postgres -AtX -v ON_ERROR_STOP=1 <<'SQL'
SELECT quote_ident(n.nspname) AS stats FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
  WHERE e.extname = 'pg_stat_statements' \gset
` + activitySQL + `;
SQL`

// PodExec runs a command in a pod's container.
type PodExec interface {
	ExecInPod(ctx context.Context, namespace, pod, container string, cmd []string) (string, error)
}

// KubeActivity samples a database's activity as postgres over the pod's own
// socket, connected to the postgres database, so reading is not activity.
type KubeActivity struct{ exec PodExec }

// NewKubeActivity returns the sampler.
func NewKubeActivity(exec PodExec) *KubeActivity { return &KubeActivity{exec: exec} }

// Sample reads one activity sample from the database's pod.
func (k *KubeActivity) Sample(ctx context.Context, namespace, pod string) (ActivitySample, error) {
	cmd := []string{"sh", "-c", activityScript}
	out, err := k.exec.ExecInPod(ctx, namespace, pod, postgresContainer, cmd)
	if err != nil {
		return ActivitySample{}, fmt.Errorf("read the activity of %s: %w", pod, err)
	}
	sample, err := parseActivity(out)
	if err != nil {
		return ActivitySample{}, fmt.Errorf("read the activity of %s: %w", pod, err)
	}
	return sample, nil
}

var errActivityUnreadable = errors.New("unreadable activity")

func parseActivity(out string) (ActivitySample, error) {
	var sample ActivitySample
	counters := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Split(line, "|")
		var err error
		switch {
		case fields[0] == "c" && len(fields) == 4:
			counters++
			err = parseCounters(&sample, fields[1:])
		case fields[0] == "s" && len(fields) == 6:
			var backend Backend
			backend, err = parseBackend(fields[1:])
			sample.Backends = append(sample.Backends, backend)
		default:
			err = fmt.Errorf("%w: line %q", errActivityUnreadable, line)
		}
		if err != nil {
			return ActivitySample{}, err
		}
	}
	if counters != 1 {
		return ActivitySample{}, fmt.Errorf("%w: %d counter lines", errActivityUnreadable, counters)
	}
	return sample, nil
}

func parseCounters(sample *ActivitySample, fields []string) error {
	numbers, err := parseInts(fields)
	if err != nil {
		return err
	}
	sample.At = time.UnixMilli(numbers[0])
	sample.Calls, sample.StatsReset = numbers[1], numbers[2]
	return nil
}

func parseBackend(fields []string) (Backend, error) {
	times, err := parseInts(fields[:2])
	if err != nil {
		return Backend{}, err
	}
	work, platform := fields[3], fields[4]
	if (work != "h" && work != "w") || (platform != "c" && platform != "p") {
		return Backend{}, fmt.Errorf("%w: session flags %q %q", errActivityUnreadable, work, platform)
	}
	return Backend{
		Started: time.UnixMilli(times[0]), Changed: time.UnixMilli(times[1]), State: fields[2],
		Work: work == "w", Platform: platform == "p",
	}, nil
}

func parseInts(fields []string) ([]int64, error) {
	numbers := make([]int64, len(fields))
	for i, field := range fields {
		number, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: %q is not a number", errActivityUnreadable, field)
		}
		numbers[i] = number
	}
	return numbers, nil
}
