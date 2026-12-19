package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// matrixWakerTokens accepts no token the matrix holds: none of its principals is a waker.
type matrixWakerTokens struct{}

func (matrixWakerTokens) WakerNode(context.Context, string) (string, error) {
	return "", errors.New("not a waker token")
}

type matrixWakerRoutes struct{}

func (matrixWakerRoutes) WakerRoutesOn(context.Context, string) ([]storage.WakerRoute, error) {
	return nil, nil
}

func (matrixWakerRoutes) MarkWakerListening(context.Context, string, string, []int) error { return nil }

func (matrixWakerRoutes) Wake(context.Context, string, int) (string, error) {
	return "", storage.ErrNoWakerRoute
}

func matrixWaker(t *testing.T) *handler.WakerHandler {
	t.Helper()
	waker, err := handler.NewWakerHandler(matrixWakerTokens{}, matrixWakerRoutes{}, matrixWakerRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	return waker
}

// matrixProjectWaker wakes whatever it is asked for: the matrix only judges who may ask.
type matrixProjectWaker struct{}

func (matrixProjectWaker) WakeProject(context.Context, string) (string, error) { return "", nil }

func matrixProjectWake(t *testing.T) *handler.ProjectWakeHandler {
	t.Helper()
	wake, err := handler.NewProjectWakeHandler(matrixProjectWaker{}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return wake
}
