//go:build integration

package dockerapps

import (
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
)

// The edge reloading its route closes or resets connections that were idle or being opened; either is a drop the
// request is asked again for. CI saw a reset ("connection reset by peer") fail a close of the canary.
func TestEdgeDropsAreRetried(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"a closed connection", io.EOF, true},
		{"a closed connection, wrapped", fmt.Errorf("Get: %w", io.EOF), true},
		{"a reset connection", reset, true},
		{"a reset connection, wrapped", fmt.Errorf("Get: %w", reset), true},
		{"a refused connection is not a drop", &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, false},
		{"another error", fmt.Errorf("boom"), false},
		{"no error", nil, false},
	}
	for _, c := range cases {
		if got := isEdgeDrop(c.err); got != c.want {
			t.Errorf("%s: isEdgeDrop = %v, want %v", c.name, got, c.want)
		}
	}
}
