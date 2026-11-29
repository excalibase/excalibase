package creditnotice

import (
	"fmt"
	"strings"
	"unicode"
)

// MailConfig is what a mail needs from configuration.
type MailConfig struct {
	From, FromName string
	// SupportEmail is where a customer writes to add credit; it is also the mail's reply-to.
	SupportEmail string
	// StudioURL is the Studio origin; the mail links its Usage page.
	StudioURL string
}

const dateLayout = "2 Jan 2006"

// Render is the subject and plain-text body of a delivery. It uses only the notice's own details,
// which belong to the one org it was recorded for.
func Render(d Delivery, cfg MailConfig) (subject, body string) {
	day := d.Details.PauseAt.UTC().Format(dateLayout)
	org := cleanName(d.Details.OrgName)
	var b strings.Builder
	b.WriteString("Hello,\n\n")
	switch d.Event {
	case EventGraceStarted:
		subject = "Your Excalibase services will pause on " + day
		fmt.Fprintf(&b, "The credit of your organisation %q is used up. New services and growth are blocked now.\n\n", org)
		fmt.Fprintf(&b, "On %s, %s, we will pause these services, newest first, so that what keeps running fits your free allowance:\n", day, clock(d))
		writeServices(&b, d.Details.Services)
		b.WriteString("\nYour data is kept: nothing is deleted, and disks are never touched.\n")
	case EventReminder:
		subject = "Reminder: your Excalibase services will pause on " + day
		fmt.Fprintf(&b, "This is a reminder that the credit of your organisation %q is still used up.\n\n", org)
		fmt.Fprintf(&b, "On %s, %s, in about a day, we will pause these services:\n", day, clock(d))
		writeServices(&b, d.Details.Services)
		b.WriteString("\nYour data is kept: nothing is deleted, and disks are never touched.\n")
	case EventPaused:
		subject = "Your Excalibase services were paused"
		fmt.Fprintf(&b, "The credit of your organisation %q stayed used up, so we paused these services:\n", org)
		writeServices(&b, d.Details.Services)
		b.WriteString("\nYour data is kept: nothing is deleted, and disks were not touched.\n")
	default:
		subject = "Your Excalibase services are running again"
		fmt.Fprintf(&b, "Credit is back on your organisation %q, so the services we paused start again by themselves:\n", org)
		writeServices(&b, d.Details.Services)
		b.WriteString("\nThey may take a few minutes to be ready.\n")
		b.WriteString("\nThe Excalibase team\n")
		return subject, b.String()
	}
	b.WriteString("\nTo keep your services running, add credit. " + addCreditText(cfg) + "\n")
	if cfg.StudioURL != "" {
		fmt.Fprintf(&b, "Your balance and what was used: %s/usage\n", strings.TrimRight(cfg.StudioURL, "/"))
	}
	if d.Event != EventPaused {
		b.WriteString("Paused services start again by themselves when credit returns.\n")
	} else {
		b.WriteString("They start again by themselves when credit returns.\n")
	}
	b.WriteString("\nThe Excalibase team\n")
	return subject, b.String()
}

func clock(d Delivery) string { return d.Details.PauseAt.UTC().Format("15:04 UTC") }

// addCreditText is the sentence Studio's banner uses: there is no self-serve purchase yet.
func addCreditText(cfg MailConfig) string {
	if cfg.SupportEmail == "" {
		return "Reply to this email to add credit."
	}
	return "Write to " + cfg.SupportEmail + " to add credit."
}

func writeServices(b *strings.Builder, services []ServiceRef) {
	for _, service := range services {
		fmt.Fprintf(b, "- %s (%s)\n", cleanName(service.Name), cleanName(service.Kind))
	}
}

const maxNameLength = 100

// cleanName drops control characters and line separators from a name a person typed, so it cannot
// start a line of its own in the mail, and caps its length.
func cleanName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, name)
	if runes := []rune(cleaned); len(runes) > maxNameLength {
		cleaned = string(runes[:maxNameLength]) + "..."
	}
	return cleaned
}
