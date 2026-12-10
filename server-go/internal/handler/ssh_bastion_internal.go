package handler

import (
	"context"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
	"github.com/go-chi/chi/v5"
)

// The SSH bastion's calls (EXC-966). Each route admits a service token that
// holds exactly that route's capability and nothing else.
const (
	SSHBastionAuthorizePath = "/internal/ssh/authorize"
	SSHBastionRecheckPath   = "/internal/ssh/recheck"
	SSHBastionReportPath    = "/internal/ssh/report"
)

type sshBastion interface {
	Open(ctx context.Context, req service.SSHAuthorizeRequest) sshtunnel.Opened
	Recheck(ctx context.Context, ids []string) ([]string, error)
	Report(ctx context.Context, report sshtunnel.Report) (int, error)
}

// SSHBastionHandler answers the bastion.
type SSHBastionHandler struct{ bastion sshBastion }

// NewSSHBastionHandler answers from bastion.
func NewSSHBastionHandler(bastion sshBastion) *SSHBastionHandler {
	return &SSHBastionHandler{bastion: bastion}
}

// Routes mounts the three calls, each behind its own capability.
func (h *SSHBastionHandler) Routes(r chi.Router) {}

func (h *SSHBastionHandler) authorize(w http.ResponseWriter, r *http.Request) {}
