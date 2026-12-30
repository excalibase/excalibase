package storage

import (
	"context"
	"fmt"
	"time"
)

// Bounded is Within for a call that answers only with an error.
func Bounded(ctx context.Context, limit time.Duration, call func(context.Context) error) error {
	_, err := Within(ctx, limit, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, call(ctx)
	})
	return err
}

// Within runs a read that must be answered within limit. lib/pq does not give up
// on a server that has stopped talking, whatever the context says, so the
// deadline is kept here too (EXC-1368). A read left behind ends when its
// connection does; the pool bounds how many there can be.
func Within[T any](ctx context.Context, limit time.Duration, read func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type answer struct {
		value T
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		var got answer
		defer func() {
			if p := recover(); p != nil {
				got.err = fmt.Errorf("read panicked: %v", p)
			}
			done <- got
		}()
		got.value, got.err = read(ctx)
	}()
	select {
	case got := <-done:
		return got.value, got.err
	case <-ctx.Done():
		var none T
		return none, fmt.Errorf("read not answered: %w", ctx.Err())
	}
}
