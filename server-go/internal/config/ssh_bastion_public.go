package config

import (
	"fmt"
	"log"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Where customers reach the SSH bastion (EXC-966). Studio puts both into a
// command people paste into a shell, so only a plain host name or address and
// a port number are taken.
const (
	envSSHBastionPublicHost = "SSH_BASTION_PUBLIC_HOST"
	envSSHBastionPublicPort = "SSH_BASTION_PUBLIC_PORT"

	maxHostNameBytes = 253
)

var plainHostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// SSHBastionPublicAddress is the configured public host and port. With either
// unset there is no address: neither is ever guessed.
func SSHBastionPublicAddress(getenv func(string) string) (string, int, error) {
	host := strings.TrimSpace(getenv(envSSHBastionPublicHost))
	rawPort := strings.TrimSpace(getenv(envSSHBastionPublicPort))
	if host == "" || rawPort == "" {
		return "", 0, nil
	}
	if !isPlainHost(host) {
		return "", 0, fmt.Errorf("%s must be a host name or an IP address, got %q", envSSHBastionPublicHost, host)
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("%s must be a port from 1 to 65535, got %q", envSSHBastionPublicPort, rawPort)
	}
	return host, port, nil
}

// LoadSSHBastionPublic reads the address once at startup. A bad value is
// reported and treated as not set up: Studio then shows no command, and the
// control plane keeps serving everything else.
func LoadSSHBastionPublic() (string, int) {
	host, port, err := SSHBastionPublicAddress(os.Getenv)
	if err != nil {
		log.Printf("ERROR: ssh bastion public address ignored: %v", err)
	}
	return host, port
}

func isPlainHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == ""
	}
	return len(host) <= maxHostNameBytes && plainHostName.MatchString(host)
}
