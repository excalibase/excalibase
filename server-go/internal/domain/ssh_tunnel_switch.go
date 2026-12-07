package domain

import (
	"errors"
	"time"
)

// ErrInvalidSSHTunnelSwitch marks a switch that cannot be stored as asked.
var ErrInvalidSSHTunnelSwitch = errors.New("invalid SSH tunnel switch")

// SSHTunnelSwitchState is a project's stored switch and who last changed it.
// UpdatedAt is nil for a project that never set one.
type SSHTunnelSwitchState struct {
	ProjectID string
	SSHTunnelSwitch
	UpdatedBy string
	UpdatedAt *time.Time
}

// Validate refuses the allow-list exception on a switch that is off: turning
// tunnels back on later must never bring an old exception with it.
func (s SSHTunnelSwitch) Validate() error {
	if s.IgnoresAllowList && !s.Enabled {
		return ErrInvalidSSHTunnelSwitch
	}
	return nil
}
