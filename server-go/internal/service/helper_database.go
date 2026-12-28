package service

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// superuserRunner feeds input to psql as the superuser in one database of a
// project's server, and returns what it printed.
type superuserRunner func(ctx context.Context, database, input string) (string, error)

const installedExtensionsSQL = "\\pset format unaligned\n\\pset tuples_only on\n" +
	"SELECT extname FROM pg_catalog.pg_extension ORDER BY extname;"

// helperInput is a script as the superuser may run it on a customer's server.
func helperInput(script string) string {
	return pgroles.PinnedSearchPath + pgroles.QuietSessionSQL() + script + "\n"
}

// helperAttempts bounds the re-runs of a step that lost to the same step running
// beside it: a new project's creation and a pass, or two passes.
const helperAttempts = 4

// ensureHelperDatabase makes the project's helper database and gives it the
// extensions the platform installed in the project's own (EXC-1371). Every
// step may be run again.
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
	if _, err := run(ctx, defaultPostgresSuperuser, helperInput(pgroles.HelperDatabaseSQL(helper, owner))); err != nil {
		return fmt.Errorf("make the helper database: %w", err)
	}
	if _, err := run(ctx, helper, helperInput(pgroles.HelperPublicSchemaSQL)); err != nil {
		return fmt.Errorf("hand the helper's public schema to the owner: %w", err)
	}
	installed, err := run(ctx, database, helperInput(installedExtensionsSQL))
	if err != nil {
		return fmt.Errorf("read the installed extensions: %w", err)
	}
	for _, name := range strings.Fields(installed) {
		statement, ok := schema.PlatformCreateSQL(name)
		if !ok {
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

// helperRunner reaches the project's primary, on a cluster or on one host.
func (s *ProvisioningService) helperRunner(inst *domain.DatabaseInstance) superuserRunner {
	return func(ctx context.Context, database, input string) (string, error) {
		if inst.DeploymentMode != domain.ModeDocker {
			primary, err := clusterPrimary(ctx, s.k8sClient, inst)
			if err != nil {
				return "", err
			}
			return s.podPsql(ctx, inst.Namespace, primary, superuserPsql(database), input)
		}
		primary, err := s.currentPrimary(ctx, inst)
		if err != nil {
			return "", err
		}
		return s.containerPsql(ctx, primary, superuserPsql(database), input)
	}
}

// createHelperAtRegistration spares a new project the wait for the next pass,
// which makes it anyway if this fails or the server stops first.
func (s *ProvisioningService) createHelperAtRegistration(ctx context.Context, spec projectRoleSpec) {
	inst := &domain.DatabaseInstance{ProjectID: spec.projectID, Namespace: spec.namespace, Infra: spec.infra, DeploymentMode: domain.ModeK8s}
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
	for _, inst := range instances {
		if !hasHelperDatabase(inst) {
			continue
		}
		projectCtx, cancel := context.WithTimeout(ctx, reconcileTimeout)
		err := ensureHelperDatabase(projectCtx, s.helperRunner(inst), inst.DatabaseName, inst.Username)
		cancel()
		if err != nil {
			failed = append(failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		}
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
	helper := pgroles.HelperDatabaseName(database)
	if err := s.runExtensionStatement(ctx, projectID, helper, statement); err != nil {
		log.Printf("WARN: project %s: extension not yet in the helper database: %v", projectID, err)
	}
}
