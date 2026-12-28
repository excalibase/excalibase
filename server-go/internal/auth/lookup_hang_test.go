package auth

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type silentTokens struct{ release chan struct{} }

func (s silentTokens) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	<-s.release
	return nil, nil
}

func (s silentTokens) FindUserByID(context.Context, string) (*domain.User, error) { return nil, nil }

// EXC-1368: every bearer call passes this read, a function call included.
func TestAuthenticate_AServerThatStopsTalkingIsUnavailable(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	answered := make(chan error, 1)
	go func() {
		_, err := authenticate(context.Background(), silentTokens{release}, "hash")
		answered <- err
	}()
	select {
	case err := <-answered:
		if !storage.IsUnavailable(err) {
			t.Fatalf("got %v, want unavailable", err)
		}
	case <-time.After(lookupTimeout + 3*time.Second):
		t.Fatal("no answer")
	}
}
