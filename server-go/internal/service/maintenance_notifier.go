package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// MaintenanceEmailConfig wires the owner mail.
type MaintenanceEmailConfig struct {
	Users        storage.UserStore
	Sender       email.Sender
	ProductName  string
	DashboardURL string
}

// MaintenanceEmail mails the project owner what an automatic update did.
type MaintenanceEmail struct {
	users        storage.UserStore
	sender       email.Sender
	productName  string
	dashboardURL string
}

func NewMaintenanceEmail(c MaintenanceEmailConfig) *MaintenanceEmail {
	return &MaintenanceEmail{users: c.Users, sender: c.Sender, productName: c.ProductName, dashboardURL: c.DashboardURL}
}

// NotifyMaintenance returns email.ErrNotConfigured untouched when no provider
// is wired, so the caller can tell "no channel" from a delivery failure.
func (n *MaintenanceEmail) NotifyMaintenance(ctx context.Context, inst *domain.DatabaseInstance, run domain.MaintenanceUpdate) error {
	if n.sender == nil || n.users == nil {
		return email.ErrNotConfigured
	}
	owner, err := n.users.FindUserByID(ctx, inst.OwnerID)
	if err != nil {
		return fmt.Errorf("lookup owner: %w", err)
	}
	if owner == nil || owner.Email == "" {
		return errNoOwnerEmail
	}
	msg, err := email.BuildAlertEmail(email.AlertData{
		Title:        maintenanceTitle(inst, run),
		Severity:     maintenanceSeverity(run.Status),
		Body:         maintenanceBody(inst, run),
		ProjectID:    inst.ProjectID,
		DashboardURL: n.dashboardURL,
		ProductName:  n.productName,
	})
	if err != nil {
		return fmt.Errorf("build maintenance email: %w", err)
	}
	msg.To = []string{owner.Email}
	msg.Tags["category"] = "maintenance-update"
	msg.IdempotencyKey = "maintenance-" + run.ID
	_, err = n.sender.Send(ctx, msg)
	return err
}

func maintenanceSeverity(status string) string {
	switch status {
	case domain.MaintenanceFailed:
		return "high"
	case domain.MaintenanceRolledBack:
		return "medium"
	default:
		return "low"
	}
}

func maintenanceTitle(inst *domain.DatabaseInstance, run domain.MaintenanceUpdate) string {
	switch run.Status {
	case domain.MaintenanceFailed:
		return "Maintenance update of " + displayName(inst) + " did not finish"
	case domain.MaintenanceRolledBack:
		return "Maintenance update of " + displayName(inst) + " was rolled back"
	default:
		return displayName(inst) + " was updated during its maintenance window"
	}
}

func maintenanceBody(inst *domain.DatabaseInstance, run domain.MaintenanceUpdate) string {
	body := fmt.Sprintf("The database of %s (%s) runs PostgreSQL %s. Maintenance moved it from image %s to image %s, a newer release of the same major version.",
		displayName(inst), inst.ProjectID, run.Major, shortImage(run.FromImage), shortImage(run.ToImage))
	body += " A database with a single instance restarts during an update, so connections drop for a short time."
	switch run.Status {
	case domain.MaintenanceCompleted:
		return body + " The database serves normally on the new image."
	default:
		return body + " Result: " + run.Error + "."
	}
}

// shortImage is the first twelve characters of an image's digest, enough to
// tell two releases apart in a mail.
func shortImage(image string) string {
	_, digest, found := strings.Cut(image, "@sha256:")
	if !found {
		return image
	}
	if len(digest) > 12 {
		digest = digest[:12]
	}
	return digest
}
