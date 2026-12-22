package mysqlkeepalive

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// limitUnacked puts UnackedTimeout on the socket before it connects, so the
// SYN is bounded too.
func limitUnacked(_, _ string, conn syscall.RawConn) error {
	var setErr error
	if err := conn.Control(func(fd uintptr) {
		setErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(UnackedTimeout.Milliseconds()))
	}); err != nil {
		return err
	}
	if setErr != nil {
		return fmt.Errorf("set TCP_USER_TIMEOUT: %w", setErr)
	}
	return nil
}
