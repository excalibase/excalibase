package apphost

import (
	"context"
	"errors"
	"testing"
)

func TestOnlyAMarkedContextIsForARelease(t *testing.T) {
	if IsForRelease(context.Background()) {
		t.Error("an owner's start reads as a release's")
	}
	if !IsForRelease(context.WithoutCancel(ForRelease(context.Background()))) {
		t.Error("the mark is lost once the start is detached from its request")
	}
	if !errors.Is(ErrStartRefused, ErrStartFailed) {
		t.Error("a refused start is not a failed one")
	}
}
