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

const (
	dateLayout = "2 Jan 2006"
	signOff    = "\nThe Excalibase team\n"
)

// Render is the subject and plain-text body of a delivery. It uses only the notice's own details,
// which belong to the one org it was recorded for.
func Render(d Delivery, cfg MailConfig) (subject, body string) {
	day := d.Details.PauseAt.UTC().Format(dateLayout)
	org := cleanName(d.Details.OrgName)
	var b strings.Builder
	b.WriteString("Hello,\n\n")
	if d.Event == EventGraceStarted && len(d.Details.Services) == 0 {
		return renderNothingToPause(&b, d, cfg, org, day)
	}
	switch d.Event {
	case EventGraceStarted:
		subject = "Your Excalibase services will pause on " + day
		fmt.Fprintf(&b, "The credit of your organisation %q is used up. %s\n\n", org, blockedNow)
		fmt.Fprintf(&b, "On %s, %s, we will pause these services, newest first, so that what keeps running fits your free allowance:\n", day, clock(d))
		writeServices(&b, d.Details.Services)
		writeNotDeployed(&b, d, day)
		b.WriteString("\nYour data is kept: nothing is deleted, and disks are never touched.\n")
	case EventReminder:
		subject = "Reminder: your Excalibase services will pause on " + day
		fmt.Fprintf(&b, "This is a reminder that the credit of your organisation %q is still used up.\n\n", org)
		fmt.Fprintf(&b, "On %s, %s, in about a day, we will pause these services:\n", day, clock(d))
		writeServices(&b, d.Details.Services)
		writeNotDeployed(&b, d, day)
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
		b.WriteString(signOff)
		return subject, b.String()
	}
	b.WriteString("\nTo keep your services running, add credit. " + addCreditText(cfg) + "\n")
	writeUsageLink(&b, cfg)
	if d.Event != EventPaused {
		b.WriteString("Paused services start again by themselves when credit returns.\n")
	} else {
		b.WriteString("They start again by themselves when credit returns.\n")
	}
	b.WriteString(signOff)
	return subject, b.String()
}

// blockedNow is what credit at zero refuses at once, in the words Studio's banner uses.
const blockedNow = "Until credit returns, adding disk, or compute above your free allowance, is refused."

// renderNothingToPause is the first mail of an org that runs nothing above its allowance, with any
// apps it never deployed: it must not announce a pause of anything that runs.
func renderNothingToPause(b *strings.Builder, d Delivery, cfg MailConfig, org, day string) (subject, body string) {
	fmt.Fprintf(b, "The credit of your organisation %q is used up. %s\n\n", org, blockedNow)
	b.WriteString("Nothing you are running will be paused: it fits your free allowance.\n")
	writeNotDeployed(b, d, day)
	ask := "\nTo start more, add credit. "
	if len(d.Details.NotDeployed) > 0 {
		ask = "\nTo run these apps, add credit. "
	}
	b.WriteString(ask + addCreditText(cfg) + "\n")
	writeUsageLink(b, cfg)
	b.WriteString(signOff)
	return "Your Excalibase credit is used up", b.String()
}

func writeNotDeployed(b *strings.Builder, d Delivery, day string) {
	if len(d.Details.NotDeployed) == 0 {
		return
	}
	b.WriteString("\nThese apps were never deployed. The size they reserve does not fit your free allowance:\n")
	writeServices(b, d.Details.NotDeployed)
	fmt.Fprintf(b, "If you deploy them while the credit is used up, what runs above your free allowance is paused from %s, %s, newest first.\n", day, clock(d))
}

func writeUsageLink(b *strings.Builder, cfg MailConfig) {
	if cfg.StudioURL != "" {
		fmt.Fprintf(b, "Your balance and what was used: %s/usage\n", strings.TrimRight(cfg.StudioURL, "/"))
	}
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
