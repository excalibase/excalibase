// Package shapes holds the container Exec call shapes the guard must catch.
package shapes

import (
	"context"
	"io"

	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

type box struct{}

func (box) Exec(context.Context, []string, ...tcexec.ProcessOption) (int, io.Reader, error) {
	return 0, nil, nil
}

func RenamedContext(timeoutCtx context.Context, b box) { _, _, _ = b.Exec(timeoutCtx, []string{"x"}) }

func ForwardedOptions(ctx context.Context, b box) {
	opts := []tcexec.ProcessOption{}
	_, _, _ = b.Exec(ctx, []string{"x"}, opts...)
}

func MethodValue(ctx context.Context, b box) {
	run := b.Exec
	_, _, _ = run(ctx, []string{"x"})
}

func Drained(ctx context.Context, b box) {
	_, _, _ = b.Exec(ctx, []string{"x"}, tcexec.Multiplexed())
}

// Executor is how a test often holds a container: through an interface.
type Executor interface {
	Exec(context.Context, []string, ...tcexec.ProcessOption) (int, io.Reader, error)
}

func ThroughAnInterface(ctx context.Context, e Executor) { _, _, _ = e.Exec(ctx, []string{"x"}) }

func InAGoroutine(ctx context.Context, b box) {
	go func() { _, _, _ = b.Exec(ctx, []string{"x"}) }()
}

func MethodExpression(ctx context.Context, b box) {
	_, _, _ = box.Exec(b, ctx, []string{"x"})
}
