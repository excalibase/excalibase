package handler

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// addressReadTimeout bounds the certificate read a deploy answer waits for.
const addressReadTimeout = 5 * time.Second

// AppAddressState reads whether the app's own address has its certificate. It
// is the same read GET .../certificate answers from: the cert-manager
// Certificate's Ready condition, with no dial to the address.
type AppAddressState interface {
	HostCertificate(ctx context.Context, projectID, appID string) (*service.HostCertificateView, error)
}

// SetAddressState wires the certificate read. Without it (no ACME issuer) a
// deploy answer carries no address fields.
func (h *AppDeployHandler) SetAddressState(address AppAddressState) { h.address = address }

// withAddress adds the address state to the answer for a deploy that is live.
// The rollout can be ready before the address's certificate is, so
// addressReady is true only once the certificate is issued. A certificate that
// cannot be read leaves the fields out: unknown is not "not ready", and it
// never fails a deploy that is live.
func (h *AppDeployHandler) withAddress(ctx context.Context, view deployView) deployView {
	if h.address == nil || view.Deploy == nil || view.Status != apphost.DeployStatusSucceeded || view.URL == "" {
		return view
	}
	ctx, cancel := context.WithTimeout(ctx, addressReadTimeout)
	defer cancel()
	cert, err := h.address.HostCertificate(ctx, view.ProjectID, view.AppID)
	if err != nil || cert == nil {
		if err != nil {
			log.Printf("deploy %s: address certificate: %v", view.ID, err)
		}
		return view
	}
	ready := cert.Status == apphost.DomainActive
	view.Certificate, view.AddressReady = cert, &ready
	return view
}
