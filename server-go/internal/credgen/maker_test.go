package credgen

import (
	"context"
	"testing"
)

func TestMakerOf(t *testing.T) {
	base := context.Background()
	acting := With(With(base, "admin", 3), "svc", 1)
	for name, tc := range map[string]struct {
		ctx   func() context.Context
		owner string
		want  string
	}{
		"an admin acting for the account":     {func() context.Context { return acting }, "svc", "admin"},
		"the newest other account wins":       {func() context.Context { return With(acting, "svc-2", 1) }, "svc", "svc-2"},
		"the account acting for itself":       {func() context.Context { return With(base, "svc", 1) }, "svc", ""},
		"a service key acting for an account": {func() context.Context { return WithServiceKey(With(base, "svc", 1), "service-account:sa-1", "EXSK1") }, "svc", "service-account:sa-1"},
		"the token it signed in with":         {func() context.Context { return WithMadeBy(With(base, "svc", 1), "admin") }, "svc", "admin"},
		"a caller beats the token's maker":    {func() context.Context { return WithMadeBy(acting, "other") }, "svc", "admin"},
		"no stamps and no maker":              {func() context.Context { return base }, "svc", ""},
		"an empty maker changes nothing":      {func() context.Context { return WithMadeBy(With(base, "svc", 1), "") }, "svc", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := MakerOf(tc.ctx(), tc.owner); got != tc.want {
				t.Fatalf("MakerOf = %q, want %q", got, tc.want)
			}
		})
	}
}
