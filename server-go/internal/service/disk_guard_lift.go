package service

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// A DELETE leaves the files as large as they were; once the database has vacuumed, the room inside them
// is used by the next writes. A database held for the size of its files is therefore looked into, and
// only then: the look reads every table's free space map, which may fail or take long, so no hold is ever
// decided by it (EXC-1260).
const (
	probeEvery = 10 * time.Minute
	// probeFresh is how long an answer counts, and probeDrift how much the files may have moved since it
	// was asked for.
	probeFresh = 2 * time.Minute
	probeDrift = int64(64) << 20
	// probeBudget bounds one look, run beside the guard's own.
	probeBudget    = 10 * time.Minute
	reusableMarker = "reusable="
)

// probeState is the last look into one database's files.
type probeState struct {
	running       bool
	asked, done   time.Time
	files, reused int64
	answered      bool
}

// liftMargin is the room a database is lifted with: what it may still grow before its plan's disk, or
// before the line it was given.
func liftMargin(planDisk int64) int64 {
	mark := readOnlyMark(planDisk)
	return leaveMark(mark) - mark
}

// liftByRoomInside lifts a hold on a database whose files are over its plan's disk when there is room
// inside them, and more of it used by nothing than at the last such lift. Free room that the database
// cannot use (a low fillfactor) reads as free every time, so it lifts once and never again.
func (g *DiskGuard) liftByRoomInside(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured,
	space diskSpace) (lifted bool, err error) {
	answer, ok := g.probed(ctx, inst, cluster, space.data)
	if !ok {
		return false, nil
	}
	margin, used := liftMargin(space.size), space.data-answer
	last := k8s.ReadDiskLine(cluster)
	if used > space.size-margin || (last.Files != 0 && used >= last.Used) || space.volumeRoom < margin {
		return false, nil
	}
	line := k8s.DiskLine{Files: space.data + margin, Used: used}
	return g.change(ctx, inst, func(_ *domain.DatabaseInstance, fresh *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return k8s.WithDiskLine(k8s.WithoutDiskReadOnly(fresh), line), nil
	})
}

// probed is the free room inside the files, from a look that is recent and was taken at this size. When
// there is none and one is due, it is started beside the guard's look.
func (g *DiskGuard) probed(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured, files int64) (int64, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	state := g.probes[inst.ProjectID]
	if state.answered && now.Sub(state.done) <= probeFresh && max(files-state.files, state.files-files) <= probeDrift {
		state.answered = false
		g.probes[inst.ProjectID] = state
		return state.reused, true
	}
	if state.running || (!state.asked.IsZero() && now.Sub(state.asked) < probeEvery) {
		return 0, false
	}
	g.probes[inst.ProjectID] = probeState{running: true, asked: now, files: files}
	pod := primaryOf(inst, cluster)
	g.passes.Add(1)
	go func() {
		defer g.passes.Done()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeBudget)
		defer cancel()
		free, err := g.reusableBytes(ctx, inst, pod)
		if err != nil {
			log.Printf("disk guard: project %s: the free room inside its files: %v", inst.ProjectID, err)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		g.probes[inst.ProjectID] = probeState{asked: now, done: g.now(), files: files, reused: free, answered: err == nil}
	}()
	return 0, false
}

// reusableScript reads the free space maps and leaves the database as it found it. The tables are read
// in batches, each in a transaction of its own that is rolled back, so that the look never holds a lock
// for more than a few seconds: a customer's TRUNCATE or DROP is the way out and must not wait on it. A
// lock it cannot have, or a batch that takes too long, ends the look, to be tried again later.
//
// The extension is made in a schema with a name nobody can have taken; where somebody with the right to
// has installed it already, that one is used. The search path is pinned, so that nothing a customer made
// can stand in for what is called. %[1]s is the schema to make.
const reusableScript = `SET search_path = pg_catalog, pg_temp;
SET lock_timeout = '1s';
SET statement_timeout = '3s';
WITH installed AS (
  SELECT quote_ident(n.nspname) AS schema FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
  WHERE e.extname = 'pg_freespacemap'
), probe AS (
  SELECT coalesce((SELECT schema FROM installed), '%[1]s') AS schema, NOT EXISTS (SELECT 1 FROM installed) AS make
), relation AS (
  SELECT c.oid, pg_relation_size(c.oid) / current_setting('block_size')::bigint AS blocks
  FROM pg_class c WHERE c.relkind IN ('r', 'm', 't') AND c.relpersistence <> 't'
), part AS (
  SELECT oid, f AS first, least(f + 49999, blocks - 1) AS last, least(blocks - f, 50000) AS blocks
  FROM relation, generate_series(0, blocks - 1, 50000) f WHERE blocks > 0
), batched AS (
  SELECT oid, first, last, div(sum(blocks) OVER w, 50000) + (row_number() OVER w) / 200 AS batch
  FROM part WINDOW w AS (ORDER BY oid, first)
), script AS (
  SELECT batch, probe.make, format('SELECT ''reusable='' || coalesce(sum(%%s.pg_freespace(p.r::regclass, b)), 0) ' ||
    'FROM (VALUES %%s) p(r, f, l) CROSS JOIN LATERAL generate_series(p.f, p.l) b',
    probe.schema, string_agg(format('(%%s::oid, %%s::bigint, %%s::bigint)', oid, first, last), ', ')) AS reading
  FROM batched CROSS JOIN probe GROUP BY batch, probe.make, probe.schema
)
SELECT u.statement FROM script CROSS JOIN LATERAL unnest(ARRAY[
  'BEGIN READ WRITE',
  CASE WHEN make THEN 'CREATE SCHEMA %[1]s' END,
  CASE WHEN make THEN 'CREATE EXTENSION pg_freespacemap WITH SCHEMA %[1]s' END,
  reading,
  'ROLLBACK']) WITH ORDINALITY u(statement, n)
WHERE u.statement IS NOT NULL
ORDER BY batch, u.n
\gexec
`

func (g *DiskGuard) reusableBytes(ctx context.Context, inst *domain.DatabaseInstance, pod string) (int64, error) {
	dbName := inst.DatabaseName
	if inst.DocumentDB {
		dbName = config.DocumentDBDatabase
	}
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return 0, err
	}
	measure := fmt.Sprintf(reusableScript, fmt.Sprintf("excalibase_probe_%x", suffix))
	// psql exits 0 on half a script, which would add up fewer batches.
	output, err := dbscript.Psql(ctx, measure, func(ctx context.Context, script string) (string, error) {
		exec := func(ctx context.Context, cmd []string, stdin string) (string, error) {
			return g.projects.k8sClient.ExecInPodStdin(ctx, inst.Namespace, pod, postgresContainer, cmd, stdin)
		}
		return pastOwnersTimeout(ctx, exec, dbName, func(versionNum int) (string, error) {
			command := []string{"psql", "-X", "-q", "-tA", "-v", psqlStopOnError, "-U", defaultPostgresSuperuser,
				"-d", conninfoWith(dbName, versionNum, pgroles.QuietSessionOptions()), "-f", "-"}
			return exec(ctx, command, script)
		})
	})
	if err != nil {
		return 0, err
	}
	return sumReusable(output)
}

// sumReusable adds up what each batch read. A database with no table has none.
func sumReusable(output string) (int64, error) {
	var total int64
	for _, line := range strings.Split(output, "\n") {
		figure, found := strings.CutPrefix(strings.TrimSpace(line), reusableMarker)
		if !found {
			continue
		}
		bytes, err := strconv.ParseInt(figure, 10, 64)
		if err != nil {
			return 0, fmt.Errorf(badReadingFormat, errDiskReading, output)
		}
		total += bytes
	}
	return total, nil
}

// carryDiskLine gives a new project restored from a database that was opened again over its plan's disk
// the same line: its files are a copy of those. A source that cannot be read gives none.
func carryDiskLine(ctx context.Context, client k8s.KubeClient, namespace, source string, cluster *unstructured.Unstructured) *unstructured.Unstructured {
	live, err := client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, source)
	if err != nil {
		return cluster
	}
	if line := k8s.ReadDiskLine(live); line.Files != 0 {
		return k8s.WithDiskLine(cluster, line)
	}
	return cluster
}

// dropLine forgets the line once the files are under the plan's disk again.
func (g *DiskGuard) dropLine(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured, space diskSpace) error {
	if k8s.ReadDiskLine(cluster).Files == 0 || space.data > space.size-liftMargin(space.size) {
		return nil
	}
	_, err := g.change(ctx, inst, func(_ *domain.DatabaseInstance, fresh *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return k8s.WithoutDiskLine(fresh), nil
	})
	return err
}
