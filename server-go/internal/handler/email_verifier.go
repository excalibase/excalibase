package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// verificationTTL is how long a Studio verification link stays usable.
const verificationTTL = 24 * time.Hour

// ErrVerificationUnavailable means the platform cannot send verification
// mail, so no account can prove its address.
var ErrVerificationUnavailable = errors.New("email verification is not available")

// EmailVerifier mails and checks the links that prove a Studio account owns
// its email address.
type EmailVerifier struct {
	store       storage.EmailVerificationStore
	sender      email.Sender
	studioURL   string
	productName string
	now         func() time.Time
	// creditSignup grants the sign-up credit once an address is proven (EXC-866); nil when credits are not wired.
	creditSignup CreditSignup

	// noticeLimit allows one "you already have an account" mail per address per hour,
	// counted where every replica counts.
	noticeLimit *ratelimit.Limiter
}

// noticeInterval is how often one address is told it already has an account, so
// the sign-up form cannot be used to flood a mailbox.
const noticeInterval = time.Hour

// NewEmailVerifier counts notices in process until SetRateCounter hands it the shared counter;
// main always does.
func NewEmailVerifier(store storage.EmailVerificationStore, sender email.Sender, studioURL, productName string) *EmailVerifier {
	if productName == "" {
		productName = "Excalibase"
	}
	v := &EmailVerifier{
		store: store, sender: sender, studioURL: strings.TrimRight(studioURL, "/"),
		productName: productName, now: time.Now,
	}
	v.SetRateCounter(ratelimit.NewMemory())
	return v
}

// SetRateCounter makes the account-exists notice budget count in counter, which every replica must share.
func (v *EmailVerifier) SetRateCounter(counter ratelimit.Counter) {
	v.noticeLimit = ratelimit.NewLimiter(counter, "account-notice", 1, noticeInterval)
}

// Available reports whether verification mail can be sent at all.
func (v *EmailVerifier) Available() bool {
	return v != nil && v.store != nil && v.studioURL != "" && email.Configured(v.sender)
}

// Send files a fresh link for the account's current address and mails it.
func (v *EmailVerifier) Send(ctx context.Context, user *domain.User) error {
	if !v.Available() {
		return ErrVerificationUnavailable
	}
	token, hash, err := mintToken()
	if err != nil {
		return fmt.Errorf("mint verification token: %w", err)
	}
	if err := v.store.CreateEmailVerification(ctx, user.ID, user.Email, hash, v.now().Add(verificationTTL)); err != nil {
		return fmt.Errorf("store verification token: %w", err)
	}
	msg, err := email.BuildVerifyEmail(email.VerifyEmailData{
		UserEmail:   user.Email,
		VerifyURL:   v.studioURL + "/verify-email?" + url.Values{"token": {token}}.Encode(),
		ExpiresHour: int(verificationTTL / time.Hour),
		ProductName: v.productName,
	})
	if err != nil {
		return fmt.Errorf("build verification email: %w", err)
	}
	msg.To = []string{user.Email}
	messageID, err := v.sender.Send(ctx, msg)
	if err != nil {
		return fmt.Errorf("send verification email: %w", err)
	}
	logEmailSent("verify", user.Email, messageID, user.ID)
	return nil
}

// NotifyAccountExists mails the address a sign-up named, saying why no account
// was made: it already has one, or the chosen username is taken.
func (v *EmailVerifier) NotifyAccountExists(ctx context.Context, address string, usernameTaken bool) error {
	if !v.Available() {
		return ErrVerificationUnavailable
	}
	key := strings.ToLower(strings.TrimSpace(address))
	// The address's hour is taken before the send, so requests in parallel cannot all pass.
	taken, err := v.noticeLimit.Take(ctx, key)
	if err != nil {
		return fmt.Errorf("count sign-up notice: %w", err)
	}
	if !taken.Allowed {
		return nil
	}
	sent := false
	defer func() {
		if !sent {
			if refundErr := v.noticeLimit.Refund(ctx, key, taken); refundErr != nil {
				log.Printf("ERROR: give back sign-up notice budget: %v", refundErr)
			}
		}
	}()
	msg, err := email.BuildAccountExistsEmail(email.AccountExistsData{
		UserEmail: address, UsernameTaken: usernameTaken, SignInURL: v.studioURL + "/login", ProductName: v.productName,
	})
	if err != nil {
		return fmt.Errorf("build sign-up notice: %w", err)
	}
	msg.To = []string{address}
	messageID, err := v.sender.Send(ctx, msg)
	if err != nil {
		return fmt.Errorf("send sign-up notice: %w", err)
	}
	sent = true
	logEmailSent("account_exists", address, messageID, "")
	return nil
}

// Confirm spends a link and marks its account verified, returning the
// account's id.
func (v *EmailVerifier) Confirm(ctx context.Context, token string) (string, error) {
	if v == nil || v.store == nil {
		return "", ErrVerificationUnavailable
	}
	userID, err := v.store.ConsumeEmailVerification(ctx, hashToken(token), v.now())
	if err == nil {
		v.granted(ctx, userID)
	}
	return userID, err
}

// MarkVerified records that the account's address was proven another way.
func (v *EmailVerifier) MarkVerified(ctx context.Context, userID string) error {
	if v == nil || v.store == nil {
		return ErrVerificationUnavailable
	}
	if err := v.store.MarkEmailVerified(ctx, userID, v.now()); err != nil {
		return err
	}
	v.granted(ctx, userID)
	return nil
}
