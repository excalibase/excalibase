package service

import (
	"context"
	"log"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Backup files waiting on the disk are what heavy writing leaves too, so they alone say nothing of the
// uploads. The uploads are ours to fix when they stopped going through.
const (
	// archiverQuery reads the seconds since the last upload (-1: none since the statistics were reset,
	// as after a crash), the failures, and whether the latest attempt failed.
	archiverQuery = "SELECT COALESCE(extract(epoch FROM now() - last_archived_time)::bigint, -1), failed_count, COALESCE(last_failed_time > COALESCE(last_archived_time, '-infinity'), false) FROM pg_stat_archiver"
	// uploadsFailingFor is how long without an upload counts, with the latest attempt failed, and
	// uploadsStalledFor without one: an upload that hangs reports nothing.
	uploadsFailingFor, uploadsStalledFor = 60, 300
	// uploadsNeverFailures is how many failures count when nothing was uploaded at all.
	uploadsNeverFailures = 3
)

// uploadsFailing says the disk is short of room because backups cannot be uploaded. known is false when
// the database could not be asked.
func (g *DiskGuard) uploadsFailing(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured,
	waiting, mark int64) (failing, known bool) {
	if waiting < mark {
		return false, true
	}
	ctx, cancel := readContext(ctx)
	defer cancel()
	output, err := g.projects.k8sClient.ExecInPod(ctx, inst.Namespace, primaryOf(inst, cluster), postgresContainer,
		[]string{"psql", "-X", "-tA", "-U", defaultPostgresSuperuser, "-d", defaultPostgresSuperuser, "-c", archiverQuery})
	if err == nil {
		if failing, known = parseArchiver(output); known {
			return failing, true
		}
		err = unreadableReading(output)
	}
	log.Printf("disk guard: project %s: read the backup uploads: %v", inst.ProjectID, err)
	return false, false
}

func parseArchiver(output string) (failing, known bool) {
	fields := strings.Split(strings.TrimSpace(output), "|")
	if len(fields) != 3 {
		return false, false
	}
	since, sinceErr := strconv.ParseInt(fields[0], 10, 64)
	failures, failuresErr := strconv.ParseInt(fields[1], 10, 64)
	if sinceErr != nil || failuresErr != nil {
		return false, false
	}
	lastFailed := fields[2] == "t"
	if since < 0 {
		return lastFailed && failures >= uploadsNeverFailures, true
	}
	return since >= uploadsStalledFor || lastFailed && since >= uploadsFailingFor, true
}

// reclassify reads the cause of a hold again while the database is still short of room, and notes a
// change on the cluster.
func (g *DiskGuard) reclassify(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured,
	space diskSpace, state k8s.DiskReadOnly) (k8s.DiskReadOnly, error) {
	mark := readOnlyMark(space.size)
	if space.available >= leaveMark(mark) {
		return state, nil
	}
	failing, known := g.uploadsFailing(ctx, inst, cluster, space.waiting, mark)
	if !known || failing == state.Uploads {
		return state, nil
	}
	changed := state
	changed.Uploads = failing
	done, err := g.change(ctx, inst, func(_ *domain.DatabaseInstance, fresh *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return k8s.WithDiskReadOnly(fresh, changed), nil
	})
	if !done {
		return state, err
	}
	return changed, nil
}
