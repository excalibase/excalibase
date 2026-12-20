package handler

import (
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// What a customer needs to open a tunnel (EXC-966): the bastion's configured
// public address, the fingerprint of its stored host key and the target names
// of this project's database. None of it is guessed: with any part missing the
// answer carries the status alone, so Studio shows no command.

const (
	sshAccessReady         = "ready"
	sshAccessNotConfigured = "not_configured"
	sshAccessUnavailable   = "unavailable"

	// sshTunnelUser is the login name Studio shows. The bastion knows people by
	// their key and ignores the name.
	sshTunnelUser = "tunnel"
)

// SSHHostKey is the public half of the bastion's host key.
type SSHHostKey interface {
	Fingerprint() string
	KnownHostsLine(host string, port int) string
}

// SSHAccessSource is where the address, host key and targets come from.
type SSHAccessSource struct {
	Host     string
	Port     int
	HostKey  func() (SSHHostKey, error)
	Projects interface {
		FindByProjectID(projectID string) (*domain.DatabaseInstance, error)
	}
}

type sshTarget struct {
	Engine domain.SSHEngine `json:"engine"`
	Host   string           `json:"host"`
	Port   int              `json:"port"`
}

type sshTunnelAccess struct {
	Status             string      `json:"status"`
	Host               string      `json:"host,omitempty"`
	Port               int         `json:"port,omitempty"`
	User               string      `json:"user,omitempty"`
	HostKeyFingerprint string      `json:"hostKeyFingerprint,omitempty"`
	KnownHostsLine     string      `json:"knownHostsLine,omitempty"`
	Targets            []sshTarget `json:"targets,omitempty"`
}

// SetAccess wires what the switch's answers say about connecting.
func (h *SSHTunnelSwitchHandler) SetAccess(source SSHAccessSource) { h.access = &source }

func (s SSHAccessSource) describe(projectID string) *sshTunnelAccess {
	if s.Host == "" || s.Port == 0 || s.HostKey == nil || s.Projects == nil {
		return &sshTunnelAccess{Status: sshAccessNotConfigured}
	}
	key, err := s.HostKey()
	if err != nil {
		log.Printf("WARN: SSH bastion host key not readable: %v", err)
		return &sshTunnelAccess{Status: sshAccessUnavailable}
	}
	inst, err := s.Projects.FindByProjectID(projectID)
	if err != nil || inst == nil {
		log.Printf("WARN: SSH tunnel targets of %s: project not readable: %v", safeLog(projectID), err)
		return &sshTunnelAccess{Status: sshAccessUnavailable}
	}
	return &sshTunnelAccess{Status: sshAccessReady, Host: s.Host, Port: s.Port, User: sshTunnelUser,
		HostKeyFingerprint: key.Fingerprint(), KnownHostsLine: key.KnownHostsLine(s.Host, s.Port), Targets: sshTargetsOf(inst)}
}

// sshTargetsOf are the forwards the bastion allows for this project, from the
// same table it decides by. The host is the bare database id, which the
// bastion always takes.
func sshTargetsOf(inst *domain.DatabaseInstance) []sshTarget {
	var targets []sshTarget
	for _, port := range []int{domain.SSHPortPostgres, domain.SSHPortMySQL, domain.SSHPortDocumentDB} {
		if forward, ok := domain.SSHForwardFor(inst, port); ok {
			targets = append(targets, sshTarget{Engine: forward.Engine, Host: inst.ProjectID, Port: port})
		}
	}
	return targets
}
