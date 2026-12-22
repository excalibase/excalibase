package pgkeepalive

import (
	"net"
	"time"
)

// NetDialer returns a dialer whose sockets carry the platform's dead-peer
// limits: probes for an idle socket, UnackedTimeout for one with bytes in
// flight (and for the connect itself). Database clients that bring their own
// socket wrapper, such as the customer-database pools, dial through it
// (EXC-1043). timeout bounds the dial; 0 means the caller's context alone.
func NetDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: Idle, Interval: Interval, Count: Count}, Control: limitUnacked}
}
