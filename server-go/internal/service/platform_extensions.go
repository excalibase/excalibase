package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

var (
	// ErrExtensionNotPlatform refuses a name the platform does not install.
	ErrExtensionNotPlatform = errors.New("the platform does not install this extension")
	// ErrExtensionInUse refuses to remove an extension other objects need.
	ErrExtensionInUse = errors.New("other objects depend on the extension")
)

// InstallPlatformExtension creates one of the platform's extensions in the
// project's database as the superuser (EXC-1083).
func (s *ProvisioningService) InstallPlatformExtension(ctx context.Context, projectID, database, name string) error {
	statement, ok := schema.PlatformCreateSQL(name)
	if !ok {
		return ErrExtensionNotPlatform
	}
	return s.runExtensionStatement(ctx, projectID, database, statement)
}

// RemovePlatformExtension drops one of them; the superuser owns it, so the
// customer's login cannot.
func (s *ProvisioningService) RemovePlatformExtension(ctx context.Context, projectID, database, name string, cascade bool) error {
	statement, ok := schema.PlatformDropSQL(name, cascade)
	if !ok {
		return ErrExtensionNotPlatform
	}
	err := s.runExtensionStatement(ctx, projectID, database, statement)
	if err != nil && strings.Contains(err.Error(), "other objects depend on it") {
		return fmt.Errorf(wrappedPair, ErrExtensionInUse, err)
	}
	return err
}

func (s *ProvisioningService) runExtensionStatement(ctx context.Context, projectID, database, statement string) error {
	// psql without a name would work in its default database instead.
	if database == "" {
		return errors.New("no database named for the extension")
	}
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil {
		return fmt.Errorf("find project %s: %w", projectID, err)
	}
	if inst == nil {
		return fmt.Errorf("project %s not found", projectID)
	}
	if inst.DeploymentMode != domain.ModeDocker {
		return s.execAsSuperuser(ctx, inst, database, statement)
	}
	if s.dockerClient == nil {
		return errors.New("no container engine to install the extension with")
	}
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return err
	}
	input := pgroles.PinnedSearchPath + pgroles.QuietSessionSQL() + statement + "\n"
	_, err = s.dockerClient.ExecInContainerStdin(ctx, primary, superuserPsql(database), input)
	return err
}
