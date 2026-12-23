package accountdelete

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// mailOwedCancelLinks gives a holder whose date a lifted suspension moved the same mail a request sends, with a new
// cancel link (EXC-1134). The link is claimed before it is mailed, so two replicas send one.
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
	for _, userID := range owed {
		if err := s.mailCancelLink(ctx, userID); err != nil {
			log.Printf("account deletion sweep: new cancel link of %s: %v", userID, err)
			report.Failed++
		}
	}
}

func (s *Service) mailCancelLink(ctx context.Context, userID string) error {
	token, hash, err := mintToken()
	if err != nil {
		return err
	}
	address, dueAt, claimed, err := s.deps.Store.ClaimCancelLink(ctx, userID, hash)
	if err != nil || !claimed || emailhash.IsHashed(address) {
		return err
	}
	s.deps.Notifier.DeletionRequested(context.WithoutCancel(ctx), address, dueAt, token)
	return nil
}
