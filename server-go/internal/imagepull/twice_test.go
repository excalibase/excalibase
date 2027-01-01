package imagepull

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// EXC-1549: a registry that did not answer is asked once more, a refusal is told at once.
func TestTwice(t *testing.T) {
	silent := errors.New(`Get "https://r/v2/": net/http: request canceled while waiting for connection (Client.Timeout exceeded)`)
	tests := []struct {
		name  string
		errs  []error
		pulls int
		fails bool
	}{
		{"works at once", nil, 1, false},
		{"works at the second try", []error{silent}, 2, false},
		{"a pull limit passes", []error{errors.New("toomanyrequests: You have reached your pull rate limit")}, 2, false},
		{"never answers", []error{silent, silent}, 2, true},
		{"wrong login", []error{errors.New("pull access denied for r/web, repository does not exist or may require 'docker login'")}, 1, true},
		{"no such image", []error{errors.New("manifest for r/web:9 not found: manifest unknown")}, 1, true},
		{"no such image, by kind", []error{errNotFound{}}, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				engine, start := &fakeEngine{pullErrs: tt.errs}, time.Now()
				err := Twice(context.Background(), engine, "r/web:1", "login")
				if (err != nil) != tt.fails || len(engine.pulls) != tt.pulls {
					t.Errorf("err %v after %d pulls", err, len(engine.pulls))
				}
				if want := time.Duration(tt.pulls-1) * againAfter; time.Since(start) != want {
					t.Errorf("took %s, want %s", time.Since(start), want)
				}
			})
		})
	}
}

func TestTwice_ACallerThatLeavesEndsThePause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	engine := &fakeEngine{pullErrs: []error{errors.New("i/o timeout")}}
	if err := Twice(ctx, engine, "r/web:1", ""); err == nil || len(engine.pulls) != 1 {
		t.Fatalf("err %v after %d pulls", err, len(engine.pulls))
	}
}
