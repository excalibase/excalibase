package storage

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// SSHTunnelSwitchStore keeps each project's SSH tunnel switch (EXC-966).
type SSHTunnelSwitchStore interface {
	// GetSSHTunnelSwitch returns the project's switch; a project that never
	// set one reads as off, with no change time.
	GetSSHTunnelSwitch(ctx context.Context, projectID string) (domain.SSHTunnelSwitchState, error)
	// SetSSHTunnelSwitch records the switch as updatedBy's change and returns
	// what it replaced and what is stored now.
	SetSSHTunnelSwitch(ctx context.Context, projectID string, want domain.SSHTunnelSwitch, updatedBy string) (domain.SSHTunnelSwitch, domain.SSHTunnelSwitchState, error)
}
