package storagebudget

import (
	"errors"
	"log"
)

// ErrCountFailed is all a caller learns of a count that did not work out: nothing was allocated, try again.
var ErrCountFailed = errors.New("We could not check the free space just now. Nothing was changed. Try again in a minute.")

// countError keeps the cause for errors.Is and hides it from the text, which reaches customers.
type countError struct{ cause error }

func (e *countError) Error() string   { return ErrCountFailed.Error() }
func (e *countError) Unwrap() []error { return []error{ErrCountFailed, e.cause} }

func countFailed(cause error) error {
	log.Printf("ERROR: storage budget: %v", cause)
	return &countError{cause: cause}
}

// OnCount is told how every count went, nil or its failure, so staff can be alerted. Set before first use.
func (b *Budget) OnCount(heard func(error)) {
	if b != nil {
		b.onCount = heard
	}
}
