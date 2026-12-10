package sshbastion

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

type Config struct {
	HostKey          ssh.Signer
	Keys             KeyDirectory
	Authorizer       Authorizer
	Dialer           Dialer
	HandshakeTimeout time.Duration
	AuthorizeTimeout time.Duration
	DialTimeout      time.Duration
	Logger           *slog.Logger
}

type Server struct{ config *ssh.ServerConfig }

type identity struct{ keyID, fingerprint string }

func New(Config) (*Server, error) { return nil, errors.New("not built") }

func (s *Server) Serve(context.Context, net.Listener) error { return errors.New("not built") }

func (s *Server) handleChannel(context.Context, identity, string, ssh.NewChannel) {}

func (s *Server) publicKey(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
	return &ssh.Permissions{}, nil
}

func identityFrom(*ssh.Permissions) (identity, bool) { return identity{}, true }

type forwardTarget struct {
	host string
	port int
}

func parseDirectTCPIP([]byte) (forwardTarget, error) { return forwardTarget{}, nil }

const (
	maxForwardHostBytes   = 255
	maxDirectTCPIPPayload = 1024
	channelDirectTCPIP    = "direct-tcpip"
)

type Stats struct{ RefusedChannels, RefusedRequests int64 }

func (s *Server) Stats() Stats                             { return Stats{} }
func (s *Server) serveGlobalRequests(<-chan *ssh.Request)  {}
func (s *Server) serveChannelRequests(<-chan *ssh.Request) {}
