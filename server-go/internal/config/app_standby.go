package config

import (
	"fmt"
	"os"
)

// StandbyConfig is how long a blue-green switch keeps the old copies warm (EXC-918): what an app gets when it
// asks for none, and the most it may ask for. The warm copies are billed, so the maximum bounds the bill.
type StandbyConfig struct {
	DefaultMinutes int
	MaxMinutes     int
}

const (
	// DefaultStandbyMinutes is the standby an app gets when it asks for none.
	DefaultStandbyMinutes = 15
	// DefaultStandbyMaxMinutes is the longest standby an app may ask for.
	DefaultStandbyMaxMinutes = 60
	// hardStandbyMaxMinutes is the ceiling no install may set above (a day).
	hardStandbyMaxMinutes = 1440
)

func loadStandby() StandbyConfig {
	return StandbyConfig{
		DefaultMinutes: positiveCap(os.Getenv("APP_STANDBY_DEFAULT_MINUTES"), DefaultStandbyMinutes),
		MaxMinutes:     positiveCap(os.Getenv("APP_STANDBY_MAX_MINUTES"), DefaultStandbyMaxMinutes),
	}
}

// validateStandby refuses a default above the maximum, and a value that is not a whole number of minutes.
func (c AppConfig) validateStandby() error {
	s := c.Standby
	if s == (StandbyConfig{}) {
		return nil // not loaded: the built-in values apply
	}
	if s.MaxMinutes < 1 || s.MaxMinutes > hardStandbyMaxMinutes {
		return fmt.Errorf("APP_STANDBY_MAX_MINUTES must be a whole number from 1 to %d (default %d)", hardStandbyMaxMinutes, DefaultStandbyMaxMinutes)
	}
	if s.DefaultMinutes < 1 || s.DefaultMinutes > s.MaxMinutes {
		return fmt.Errorf("APP_STANDBY_DEFAULT_MINUTES must be a whole number from 1 to APP_STANDBY_MAX_MINUTES (%d; default %d)", s.MaxMinutes, DefaultStandbyMinutes)
	}
	return nil
}
