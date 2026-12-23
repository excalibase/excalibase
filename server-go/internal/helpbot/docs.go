package helpbot

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"time"
)

const (
	docsEvery = 24 * time.Hour
	// The spreads keep the server's copies from reading the site together.
	docsSpread     = time.Hour
	startSpread    = 30 * time.Second
	retryFirst     = time.Minute
	retryMax       = time.Hour
	refreshTimeout = 2 * time.Minute
	// minSections is the fewest a believable copy of the docs has.
	minSections = 100
)

// Section is one piece of a published docs page. It holds nothing about any
// project or account.
type Section struct {
	Title   string
	Heading string
	URL     string
	Text    string
}

// DocsSource reads every section of the published docs.
type DocsSource func(context.Context) ([]Section, error)

// RefreshDocs replaces the copy the bot answers from. The last good copy stays
// when the read fails or gives too little: too few sections, or under half of before.
func (b *Bot) RefreshDocs(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	sections, err := b.source(ctx)
	if err != nil {
		return err
	}
	need := b.minSections
	if current := b.docs.Load(); current != nil {
		need = max(need, len(current.entries)/2)
	}
	if len(sections) < need {
		return fmt.Errorf("%d sections read, want at least %d", len(sections), need)
	}
	b.docs.Store(newIndex(sections))
	log.Printf("help bot: %d docs sections read", len(sections))
	return nil
}

// KeepDocsFresh reads the docs shortly after the start and then once a day,
// retrying a failed read less and less often. It returns when ctx ends.
func (b *Bot) KeepDocsFresh(ctx context.Context) {
	delay, retry := spread(startSpread), retryFirst
	for b.wait(ctx, delay) {
		if err := b.RefreshDocs(ctx); err != nil {
			log.Printf("help bot: read the docs: %v", err)
			delay, retry = retry, min(2*retry, retryMax)
			continue
		}
		delay, retry = docsEvery+spread(docsSpread), retryFirst
	}
}

// waitFor reports whether the whole delay passed before ctx ended.
func waitFor(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// spread is a random delay under limit.
func spread(limit time.Duration) time.Duration {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(limit)))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64())
}
