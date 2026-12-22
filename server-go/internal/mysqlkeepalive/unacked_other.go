//go:build !linux

package mysqlkeepalive

import "syscall"

// limitUnacked does nothing where TCP_USER_TIMEOUT does not exist.
func limitUnacked(string, string, syscall.RawConn) error { return nil }
