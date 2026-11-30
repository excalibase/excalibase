package egresscap

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/email"
)

type captureSender struct {
	sent []email.Message
	err  error
}

func (c *captureSender) Send(_ context.Context, msg email.Message) (string, error) {
	c.sent = append(c.sent, msg)
	return "id", c.err
}

type emails map[string]string

func (e emails) OwnerEmail(_ context.Context, ownerID string) (string, error) {
	if address, ok := e[ownerID]; ok {
		return address, nil
	}
	return "", errors.New("no such owner")
}

var sampleNotice = Notice{
	OwnerID: "u1", ProjectName: "Shop", TxBytes: 21_500_000_000, CapBytes: 20_000_000_000, ThrottleBps: 64_000,
	ResetsAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
}

func TestTheOwnerIsToldWhatHappenedWhyAndWhenItEnds(t *testing.T) {
	sender := &captureSender{}
	mail := NewMailNotifier(sender, emails{"u1": "dev@example.test"}, MailConfig{From: "no-reply@x.test", FromName: "Excalibase", SupportEmail: "help@x.test"})
	if err := mail.OverCap(context.Background(), sampleNotice); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("sent %d", len(sender.sent))
	}
	msg := sender.sent[0]
	if len(msg.To) != 1 || msg.To[0] != "dev@example.test" || msg.From != "no-reply@x.test" || msg.ReplyTo != "help@x.test" || msg.Tags["kind"] != "egress-cap" {
		t.Errorf("envelope %+v", msg)
	}
	for _, want := range []string{"Shop", "20 GB", "21.5 GB", "64 kbit/s", "1 December 2026", "help@x.test"} {
		if !strings.Contains(msg.TextBody, want) {
			t.Errorf("body lacks %q:\n%s", want, msg.TextBody)
		}
	}
	if !strings.Contains(msg.Subject, "Shop") {
		t.Errorf("subject %q", msg.Subject)
	}
}

func TestAMailThatCannotBeAddressedOrSentIsAnError(t *testing.T) {
	mail := NewMailNotifier(&captureSender{}, emails{}, MailConfig{})
	if err := mail.OverCap(context.Background(), sampleNotice); err == nil || errors.Is(err, ErrNoAddress) {
		t.Errorf("a failed lookup must fail and be tried again: %v", err)
	}
	failing := NewMailNotifier(&captureSender{err: errors.New("smtp down")}, emails{"u1": "dev@example.test"}, MailConfig{})
	if err := failing.OverCap(context.Background(), sampleNotice); err == nil {
		t.Error("a failed send must be an error")
	}
	blank := NewMailNotifier(&captureSender{}, emails{"u1": ""}, MailConfig{})
	if err := blank.OverCap(context.Background(), sampleNotice); !errors.Is(err, ErrNoAddress) {
		t.Errorf("an empty address is final: %v", err)
	}
}

func TestProjectNamesCannotInjectIntoTheSubject(t *testing.T) {
	sender := &captureSender{}
	mail := NewMailNotifier(sender, emails{"u1": "dev@example.test"}, MailConfig{})
	notice := sampleNotice
	notice.ProjectName = "Shop\r\nBcc: victim@example.test"
	if err := mail.OverCap(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(sender.sent[0].Subject, "\r\n") {
		t.Errorf("subject %q", sender.sent[0].Subject)
	}
}

func TestSizesReadInPlainUnits(t *testing.T) {
	for in, want := range map[int64]string{999: "999 B", 1_500: "1.5 kB", 2_000_000: "2 MB", 20_000_000_000: "20 GB", 3_250_000_000_000: "3.25 TB"} {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[int64]string{500: "500 bit/s", 64_000: "64 kbit/s", 1_500_000: "1.5 Mbit/s"} {
		if got := humanRate(in); got != want {
			t.Errorf("humanRate(%d) = %q, want %q", in, got, want)
		}
	}
}
