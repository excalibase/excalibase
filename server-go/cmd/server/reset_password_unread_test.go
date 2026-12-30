package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type resetLookup struct {
	resetFake
	err error
}

func (f *resetLookup) FindUserByUsername(context.Context, string) (*domain.User, error) {
	return nil, f.err
}

// EXC-1422: with the database away the account is not "not found"; a name nobody has still is.
func TestResetPasswordTellsAFailedReadFromAnUnknownName(t *testing.T) {
	down := errors.New("connection refused")
	err := runPasswordReset(context.Background(), &resetLookup{err: down}, "ann", io.Discard)
	if !errors.Is(err, down) || strings.Contains(err.Error(), "not found") {
		t.Fatalf("answered %v; want the failed read", err)
	}
	err = runPasswordReset(context.Background(), &resetLookup{}, "ann", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("answered %v; want not found", err)
	}
}
