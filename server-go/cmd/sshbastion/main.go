// Command sshbastion is the EXC-966 SSH bastion.
package main

import (
	"context"
	"errors"
	"net"
)

func main() {}

func run(ctx context.Context, getenv func(string) string, listen func(network, address string) (net.Listener, error)) error {
	return errors.New("not built")
}

const (
	envHostKeyFile    = "SSH_BASTION_HOST_KEY_FILE"
	envListenAddr     = "SSH_BASTION_LISTEN_ADDR"
	defaultListenAddr = ":2222"
)
