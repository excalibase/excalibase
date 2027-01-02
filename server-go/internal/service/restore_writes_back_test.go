package service

import (
	"context"
	"errors"
	"testing"
)

// The pass that lets writes in again after a broken restore waits while nobody can say whether it may, and does it at the next turn.
func TestWritesComeBackWhenTheNoteAnswersAgain(t *testing.T) {
	w := deadWithWritesStopped(t)
	s, silent := recoveryOf(w, nil), true
	s.older = func(context.Context) (bool, error) {
		if silent {
			return false, errors.New("silent")
		}
		return false, nil
	}
	s.RecoverInterruptedInPlaceRestores(context.Background())
	if !w.stopped {
		t.Error("it did not wait for an answer")
	}
	silent = false
	s.RecoverInterruptedInPlaceRestores(context.Background())
	assertWritesBack(t, w)
}
