package sshbastion

import (
	"crypto/rand"
	"encoding/binary"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

const keepaliveRequest = "keepalive@openssh.com"

// keepalive asks the client for a reply every interval and closes conn once
// that many probes in a row went unanswered: a client whose network went away
// holds no slot for longer than interval times the missed limit. Any reply,
// even "no", counts as alive. It ends when done closes.
func (s *Server) keepalive(conn ssh.Conn, done <-chan struct{}) {
	ticker := time.NewTicker(s.limits.keepaliveInterval)
	defer ticker.Stop()
	var outstanding atomic.Bool
	missed := 0
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}
		if !outstanding.Load() {
			missed = 0
			outstanding.Store(true)
			go func() {
				if _, _, err := conn.SendRequest(keepaliveRequest, true, nil); err == nil {
					outstanding.Store(false)
				}
			}()
			continue
		}
		missed++
		if missed >= s.limits.keepaliveMaxMissed {
			s.keepaliveClosed.Add(1)
			s.logger.Info("connection closed", logReason, "keepalive")
			_ = conn.Close()
			return
		}
	}
}

// randomFraction is a uniform draw in [0, 1) for the early drop.
func randomFraction() float64 {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return float64(binary.BigEndian.Uint64(raw[:])>>11) / (1 << 53)
}
