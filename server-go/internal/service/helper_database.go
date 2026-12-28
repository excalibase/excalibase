package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// superuserRunner feeds input to psql as the superuser in one database of a
// project's server, and returns what it printed.
type superuserRunner func(ctx context.Context, database, input string) (string, error)

const installedExtensionsSQL = "SELECT extname FROM pg_catalog.pg_extension ORDER BY extname;"

// helperStatementLimit is the server's own end of a statement the pass has
// given up on: closing an exec does not stop the psql inside it.
const helperStatementLimit = "SET statement_timeout = '100s';\n"

// helperInput is a script as the superuser may run it on a customer's server,
// answering bare values.
func helperInput(script string) string {
	return "\\pset format unaligned\n\\pset tuples_only on\n" + helperStatementLimit +
		pgroles.PinnedSearchPath + script + "\n"
}

// helperAttempts bounds the re-runs of a step that lost to the same step running
// beside it: a new project's creation and a pass, or two passes.
const helperAttempts = 4

// ensureHelperDatabase makes the project's helper database and gives it the
// extensions the platform installed in the project's own (EXC-1371). Each part
// is read first and written only when it is missing, and may be run again.
func ensureHelperDatabase(ctx context.Context, run superuserRunner, database, owner string) error {
	var err error
	for range helperAttempts {
		if err = makeHelperDatabase(ctx, run, database, owner); err == nil || !lostToAnother(err) {
			break
		}
	}
	return err
}

func makeHelperDatabase(ctx context.Context, run superuserRunner, database, owner string) error {
	helper := pgroles.HelperDatabaseName(database)
	if err := ensureHelperItself(ctx, run, helper, owner); err != nil {
		return err
	}
	contents, err := run(ctx, helper, helperInput(pgroles.HelperContentsSQL(owner)))
	if err != nil {
		return fmt.Errorf("read the helper database: %w", err)
	}
	held := strings.Fields(contents)
	if slices.Contains(held, pgroles.HelperPublicSchemaTaken) {
		if _, err := run(ctx, helper, helperInput(pgroles.HelperPublicSchemaSQL)); err != nil {
			return fmt.Errorf("hand the helper's public schema to the owner: %w", err)
		}
	}
	if slices.Contains(held, pgroles.HelperSearchPathBroken) {
		if _, err := run(ctx, helper, helperInput(schema.SearchPathRepairSQL())); err != nil {
			return fmt.Errorf("repair the helper's search_path: %w", err)
		}
	}
	return installMissingExtensions(ctx, run, database, helper, held)
}

func ensureHelperItself(ctx context.Context, run superuserRunner, helper, owner string) error {
	state, err := run(ctx, defaultPostgresSuperuser, helperInput(pgroles.HelperDatabaseStateSQL(helper, owner)))
	if err != nil {
		return fmt.Errorf("look for the helper database: %w", err)
	}
	if strings.TrimSpace(state) == "ready" {
		return nil
	}
	if _, err := run(ctx, defaultPostgresSuperuser, helperInput(pgroles.HelperDatabaseSQL(helper, owner))); err != nil {
		return fmt.Errorf("make the helper database: %w", err)
	}
	return nil
}

func installMissingExtensions(ctx context.Context, run superuserRunner, database, helper string, held []string) error {
	installed, err := run(ctx, database, helperInput(installedExtensionsSQL))
	if err != nil {
		return fmt.Errorf("read the installed extensions: %w", err)
	}
	for _, name := range strings.Fields(installed) {
		statement, ok := schema.PlatformCreateSQL(name)
		if !ok || slices.Contains(held, name) {
			continue
		}
		if _, err := run(ctx, helper, helperInput(statement)); err != nil {
			return fmt.Errorf("install %s in the helper database: %w", name, err)
		}
	}
	return nil
}

// lostToAnother is the refusal of a statement that another one like it beat.
func lostToAnother(err error) bool {
	text := err.Error()
	return strings.Contains(text, "already exists") || strings.Contains(text, "duplicate key value") ||
		strings.Contains(text, "tuple concurrently updated")
}

// helperRunner reaches the project's primary, on a cluster or on one host, in
// the session the project's own role pass uses: a customer's database settings
// cannot reach it, and a customer's lock ends it instead of holding it.
func (s *ProvisioningService) helperRunner(inst *domain.DatabaseInstance) superuserRunner {
	version := -1
	return func(ctx context.Context, database, input string) (string, error) {
		exec, err := s.helperExecer(ctx, inst)
		if err != nil {
			return "", err
		}
		if version < 0 {
			version = probeServerVersionNum(ctx, exec, inst.DatabaseName)
		}
		command := superuserPsqlCommand(database, version)
		return dbscript.Psql(ctx, input, func(ctx context.Context, script string) (string, error) {
			return exec(ctx, command, script)
		})
	}
}

// helperExecer runs a command where the project's primary is now.
func (s *ProvisioningService) helperExecer(ctx context.Context, inst *domain.DatabaseInstance) (roleSQLExecer, error) {
	if inst.DeploymentMode == domain.ModeDocker && s.dockerClient == nil {
		return nil, errors.New("no container engine to reach the database")
	}
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return nil, err
	}
	if inst.DeploymentMode == domain.ModeDocker {
		return s.roleSQLExecer(primary, ""), nil
	}
	return s.roleSQLExecer(inst.Namespace, primary), nil
}

// createHelperAtRegistration spares a new project the wait for the next pass,
// which makes it anyway if this fails or the server stops first.
func (s *ProvisioningService) createHelperAtRegistration(ctx context.Context, spec projectRoleSpec) {
	inst := &domain.DatabaseInstance{ProjectID: spec.projectID, Namespace: spec.namespace, Infra: spec.infra,
		DatabaseName: spec.databaseName, DeploymentMode: domain.ModeK8s}
	if s.dockerClient != nil {
		inst.DeploymentMode = domain.ModeDocker
	}
	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	if err := ensureHelperDatabase(ctx, s.helperRunner(inst), spec.databaseName, spec.adminUsername); err != nil {
		log.Printf("WARN: project %s: no helper database yet: %v", spec.projectID, err)
	}
}

// hasHelperDatabase is a project whose server takes a helper database.
func hasHelperDatabase(inst *domain.DatabaseInstance) bool {
	return reconcilesRoles(inst) && inst.DatabaseName != "" && inst.Username != ""
}

// ReconcileHelperDatabases gives every running Postgres project its helper:
// one made before it existed, one that was paused or restored, one whose
// helper the customer dropped.
func (s *ProvisioningService) ReconcileHelperDatabases(ctx context.Context) []error {
	if s.k8sClient == nil && s.dockerClient == nil {
		return nil
	}
	instances, err := s.store.FindAll()
	if err != nil {
		return []error{fmt.Errorf(listProjectsFailed, err)}
	}
	var failed []error
	for _, listed := range instances {
		if !hasHelperDatabase(listed) {
			continue
		}
		if err := s.reconcileHelper(ctx, listed.ProjectID); err != nil {
			failed = append(failed, fmt.Errorf(errProjectFmt, listed.ProjectID, err))
		}
	}
	return failed
}

// reconcileHelper is one project's step, within its own time limit. The row is
// read again: a pass is long, and a project paused or deleted since it was
// listed, or during the step, is left alone and is no failure.
func (s *ProvisioningService) reconcileHelper(ctx context.Context, projectID string) error {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil || !hasHelperDatabase(inst) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	failed := ensureHelperDatabase(ctx, s.helperRunner(inst), inst.DatabaseName, inst.Username)
	if failed == nil {
		return nil
	}
	if now, err := s.store.FindByProjectID(projectID); err == nil && (now == nil || !hasHelperDatabase(now)) {
		return nil
	}
	return failed
}

// installInHelper follows an extension into the helper. A helper that cannot
// take it now is left to the next pass: the project's install already stands.
func (s *ProvisioningService) installInHelper(ctx context.Context, projectID, database, statement string) {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil || inst.DatabaseName != database {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	helper := pgroles.HelperDatabaseName(database)
	if _, err := s.helperRunner(inst)(ctx, helper, helperInput(statement)); err != nil {
		log.Printf("WARN: project %s: extension not yet in the helper database: %v", projectID, err)
	}
}

// restoreHelperDatabase makes it before a restore in place ends: the backup may
// be older than it. A failure is left to the next pass, the restore stands.
func (s *ProvisioningService) restoreHelperDatabase(ctx context.Context, inst *domain.DatabaseInstance) {
	// The restored project runs again, whatever its row says meanwhile.
	running := *inst
	running.Status = string(domain.StatusActive)
	if !hasHelperDatabase(&running) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	if err := ensureHelperDatabase(ctx, s.helperRunner(&running), running.DatabaseName, running.Username); err != nil {
		log.Printf("WARN: project %s: no helper database yet after the restore: %v", running.ProjectID, err)
	}
}
