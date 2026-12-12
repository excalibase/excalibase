package sshbastion

import (
	"context"

	"golang.org/x/crypto/ssh"
)

const (
	channelDirectTCPIP = "direct-tcpip"

	msgUnknownChannel = "unknown channel type"
	// msgProhibited is the one refusal text for a forward: a missing project
	// and someone else's project look the same.
	msgProhibited    = "administratively prohibited"
	msgConnectFailed = "connect failed"
	msgChannelCap    = "too many open channels"
)

type channelHandler func(s *Server, ctx context.Context, id identity, clientIP string, nc ssh.NewChannel)

// channelHandlers is every channel type the bastion opens: direct-tcpip and
// nothing else. session, x11, forwarded-tcpip, tun@openssh.com,
// direct-streamlocal@openssh.com and anything unknown get UnknownChannelType,
// so there is never a shell, exec, subsystem, pty, env, agent or X11 request
// to answer.
var channelHandlers = map[string]channelHandler{
	channelDirectTCPIP: (*Server).openForward,
}

// benignGlobalRequests are answered "no" without counting a refusal;
// OpenSSH sends them on its own. Every other global request, tcpip-forward
// (ssh -R), cancel-tcpip-forward and the streamlocal forwards among them, is
// answered "no" and counted.
var benignGlobalRequests = map[string]bool{
	"keepalive@openssh.com":        true,
	"no-more-sessions@openssh.com": true,
}

func (s *Server) handleChannel(ctx context.Context, id identity, clientIP string, nc ssh.NewChannel) {
	handler, known := channelHandlers[nc.ChannelType()]
	if !known {
		s.refusedChannels.Add(1)
		s.logger.Info("channel refused", logReason, "channel_type", logKeyID, logField(id.keyID))
		_ = nc.Reject(ssh.UnknownChannelType, msgUnknownChannel)
		return
	}
	handler(s, ctx, id, clientIP, nc)
}

// serveGlobalRequests answers no to every global request; no code path here
// can say yes.
func (s *Server) serveGlobalRequests(reqs <-chan *ssh.Request) {
	for req := range reqs {
		if !benignGlobalRequests[req.Type] {
			s.refusedRequests.Add(1)
		}
		_ = req.Reply(false, nil)
	}
}

// serveChannelRequests answers no to every request on a forward: pty-req,
// shell, exec, subsystem, env, x11-req, auth-agent-req and the rest.
func (s *Server) serveChannelRequests(reqs <-chan *ssh.Request) {
	for req := range reqs {
		s.refusedRequests.Add(1)
		_ = req.Reply(false, nil)
	}
}
