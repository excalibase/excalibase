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
		"the token's maker beats a caller":    {func() context.Context { return WithMadeBy(acting, "other") }, "svc", "other"},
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

func TestWithMadeByIfUnset(t *testing.T) {
	base := context.Background()
	for name, tc := range map[string]struct {
		ctx  func() context.Context
		want string
	}{
		"the account acting for itself takes the old maker": {func() context.Context { return With(base, "svc", 1) }, "old"},
		"a maker from the sign-in token stays":              {func() context.Context { return WithMadeBy(With(base, "svc", 1), "root") }, "root"},
		"another admin rotating is the maker":               {func() context.Context { return With(With(base, "svc", 1), "admin-b", 1) }, "admin-b"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := MakerOf(WithMadeByIfUnset(tc.ctx(), "svc", "old"), "svc"); got != tc.want {
				t.Fatalf("MakerOf = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRootMakerOf(t *testing.T) {
	signedIn := With(context.Background(), "svc", 1)
	if got := RootMakerOf(signedIn, "svc"); got != "svc" {
		t.Fatalf("a request with no maker answers to the account, got %q", got)
	}
	if got := RootMakerOf(WithMadeBy(signedIn, "root"), "svc"); got != "root" {
		t.Fatalf("a request signed in with a token the person made answers to the person, got %q", got)
	}
}

func TestWithoutCallerDropsStampsAndMaker(t *testing.T) {
	stale := WithMadeBy(With(With(context.Background(), "other", 4), "svc", 1), "root")
	fresh := With(WithoutCaller(stale), "svc", 1)
	if got := MakerOf(fresh, "svc"); got != "" {
		t.Fatalf("a session's maker = %q, want none", got)
	}
}

func TestWithMadeByTokenAndWithoutCaller(t *testing.T) {
	base := With(context.Background(), "svc", 1)
	if got := MakerTokenOf(WithMadeByToken(base, "", "hash")); got != "" {
		t.Fatalf("a token with no maker is recorded as %q", got)
	}
	signedIn := WithMadeByToken(base, "root", "hash")
	if got := MakerTokenOf(signedIn); got != "hash" {
		t.Fatalf("MakerTokenOf = %q, want hash", got)
	}
	if got := MakerTokenOf(WithoutCaller(signedIn)); got != "" {
		t.Fatalf("a sign-in drops the caller's token, kept %q", got)
	}
}
