package storage

import (
	"errors"
	"fmt"
)

// ErrReadFailed marks a read that did not answer. It says nothing about whether
// the record is there, so no caller may take it as gone; over HTTP it is "try
// again".
var ErrReadFailed = errors.New("could not be read")

// ReadFailed is the error of a read of what that failed with err.
func ReadFailed(what string, err error) error {
	return fmt.Errorf("read %s: %w: %w", what, ErrReadFailed, err)
}
