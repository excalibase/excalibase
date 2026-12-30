package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

// The route table tests mount the hand over's routes only for a deletion service that can hand over (EXC-1324).

func (emptyAccountDeletion) HandOverChoice(context.Context, string, string) (*accountdelete.HandOverChoice, error) {
	return &accountdelete.HandOverChoice{}, nil
}

func (emptyAccountDeletion) HandOverStuck(context.Context, string, string, string, string) (*accountdelete.Transfer, error) {
	return &accountdelete.Transfer{}, nil
}
