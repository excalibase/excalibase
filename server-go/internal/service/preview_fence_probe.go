package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The cluster's operator rewrites and reloads pg_hba some time after its object changes, so a login made right
// after the update may meet the old lines: the preview's login, a member of the reader, would then sign in to
// postgres and template1. No login is made until the server itself says the group's reject line is loaded.

// ErrReaderFenceNotLive is a server that has not loaded the reader group's pg_hba lines yet.
var ErrReaderFenceNotLive = errors.New("the database server has not loaded its new access rules yet")

var (
	readerFenceAttempts = 15
	readerFenceInterval = 2 * time.Second
)

// readerFenceProbeTag marks the probe's command, for the tests' fake server.
const readerFenceProbeTag = "reader-fence-live"

// readerFenceProbeSQL answers true once pg_hba on disk names the reader's group with a reject line and the server has
// loaded its configuration since that file was last written.
const readerFenceProbeSQL = `/* reader-fence-live */ SELECT (EXISTS (SELECT 1 FROM pg_catalog.pg_hba_file_rules r WHERE r.error IS NULL AND r.type = 'host' AND r.auth_method = 'reject' AND r.user_name @> ARRAY['+excalibase_reader'] AND r.database @> ARRAY['all']) AND pg_catalog.pg_conf_load_time() >= (pg_catalog.pg_stat_file(pg_catalog.current_setting('hba_file'))).modification)::text`

func readerFenceProbeCommand(dbName string) []string {
	return []string{"psql", "-X", "-tA", "-U", defaultPostgresSuperuser, "-d", superuserConninfo(dbName, 0), "-c", readerFenceProbeSQL}
}

// awaitReaderFenceLive waits for the primary to load the reader group's lines; any other answer is a refusal.
func (s *ProvisioningService) awaitReaderFenceLive(ctx context.Context, inst *domain.DatabaseInstance) error {
	spec := reconcileSpec(inst)
	exec := s.roleSQLExecer(spec.namespace, inst.Infra.PostgresPrimaryPod())
	for attempt := 0; attempt < readerFenceAttempts; attempt++ {
		out, err := askProjectDatabase(ctx, exec, spec.databaseName, readerFenceProbeCommand(spec.databaseName))
		if err != nil {
			return fmt.Errorf("check the database server's access rules: %w", err)
		}
		if strings.TrimSpace(out) == "true" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(readerFenceInterval):
		}
	}
	return ErrReaderFenceNotLive
}
