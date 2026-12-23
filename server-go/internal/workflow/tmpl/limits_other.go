//go:build !linux

package tmpl

import (
	"errors"
	"time"
)

// limitSelf refuses: without a memory limit nothing is evaluated. The platform
// ships as Linux images.
func limitSelf(int, time.Duration) error { return errors.New("no memory limit on this system") }
