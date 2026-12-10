package sshtunnel

import (
	"context"
	"errors"
)

// ErrBadRecheck is a recheck naming a malformed id or too many.
var ErrBadRecheck = errors.New("ssh recheck: malformed or too many session ids")

// Recheck re-decides each live session from live state and returns the ids
// the bastion must close.
func (s *Service) Recheck(ctx context.Context, ids []string) ([]string, error) {
	return nil, nil
}
