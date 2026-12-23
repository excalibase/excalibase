package accountdelete

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// OwedLink is a waiting deletion whose holder has no cancel link: a lifted suspension took the old one (EXC-1134).
type OwedLink struct {
	UserID      string
	Email       string
	RequestedAt time.Time
}

// mailOwedCancelLinks gives such a holder the same mail a request sends, with a new cancel link. The link is
// recorded, and the seven days start, only once the mail was accepted; a failed send is tried at the next pass, and
// until then nothing of the account is removed. Without outgoing mail the stuck list and its alert say so. Only the
// sweep's leader runs this.
func (s *Service) mailOwedCancelLinks(ctx context.Context, report *Report) {
	if !s.canMail() {
		return
	}
	owed, err := s.deps.Store.OwedCancelLinks(ctx)
	if err != nil {
		log.Printf("account deletion sweep: list owed cancel links: %v", err)
		report.Failed++
		return
	}
	for _, link := range owed {
		if err := s.mailCancelLink(ctx, link); err != nil {
			log.Printf("account deletion sweep: new cancel link of %s: %v", link.UserID, err)
			report.Failed++
		}
	}
}

func (s *Service) mailCancelLink(ctx context.Context, link OwedLink) error {
	// A hashed address has no one behind it to mail; the deadline alert keeps naming the deletion.
	if emailhash.IsHashed(link.Email) {
		return nil
	}
	token, hash, err := mintToken()
	if err != nil {
		return err
	}
	// Never past the deadline counted from the request: the mail says the date that will be.
	dueAt := s.now().UTC().Add(GracePeriod)
	if last := link.RequestedAt.UTC().Add(PersonalDataDeadline); last.Before(dueAt) {
		dueAt = last
	}
	if err := s.deps.Notifier.CancelLinkRenewed(ctx, link.Email, dueAt, token); err != nil {
		return err
	}
	_, err = s.deps.Store.RecordCancelLink(ctx, link.UserID, hash, dueAt)
	return err
}
