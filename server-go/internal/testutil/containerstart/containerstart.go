// Package containerstart retries a test container's start when Docker could not bind its host port.
package containerstart

import (
	"context"
	"reflect"
	"strings"

	"github.com/testcontainers/testcontainers-go"
)

// MaxTries bounds how often a start is attempted.
const MaxTries = 3

// IsPortBindError is true for Docker's refusal to publish a port another process took between the
// moment it chose the ephemeral port and the moment it bound it. Nothing else is worth a retry.
func IsPortBindError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "address already in use")
}

// Start runs start, and again after a port-bind failure, up to MaxTries times. A container that a
// failed try left behind goes to terminate (which must accept a zero value) before the next try.
func Start[C any](ctx context.Context, start func() (C, error), terminate func(context.Context, C)) (C, error) {
	container, err := start()
	for try := 1; try < MaxTries && IsPortBindError(err); try++ {
		terminate(ctx, container)
		container, err = start()
	}
	return container, err
}

// Terminate is the terminate argument for Start when the container type is a testcontainers
// container: it removes what a failed try left behind and ignores the nil a failed start returns.
func Terminate[C interface {
	Terminate(context.Context, ...testcontainers.TerminateOption) error
}](ctx context.Context, container C) {
	value := reflect.ValueOf(container)
	if !value.IsValid() || ((value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface) && value.IsNil()) {
		return
	}
	_ = container.Terminate(ctx)
}
