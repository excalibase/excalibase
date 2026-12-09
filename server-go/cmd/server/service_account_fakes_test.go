package main

import (
	"context"
	"errors"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/iam"
)

// fakeAccounts is what the fake platform store knows of service accounts' policies and of database ids: the
// reads the policy decision makes, answered as the Postgres store answers them.
type fakeAccounts struct {
	mu          sync.Mutex
	attachments map[string][]iam.Attachment // org/account
	documents   map[string]string           // policy id
	disabled    map[string]bool             // org/account
	aliases     map[string]string           // database id in either spelling -> internal key
	failReads   error
	// keyDisabled is what the key lookup says of the account behind the one key of the matrix.
	keyDisabled bool
}

func accountKey(orgID, accountID string) string { return orgID + "/" + accountID }

func (a *fakeAccounts) hold(orgID, accountID string, attachments ...iam.Attachment) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.attachments == nil {
		a.attachments = map[string][]iam.Attachment{}
	}
	a.attachments[accountKey(orgID, accountID)] = attachments
}

func (a *fakeAccounts) document(policyID, document string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.documents == nil {
		a.documents = map[string]string{}
	}
	a.documents[policyID] = document
}

func (a *fakeAccounts) disable(orgID, accountID string, off bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disabled == nil {
		a.disabled = map[string]bool{}
	}
	a.disabled[accountKey(orgID, accountID)] = off
}

func (a *fakeAccounts) alias(spelling, key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.aliases == nil {
		a.aliases = map[string]string{}
	}
	a.aliases[spelling] = key
}

// ServiceAccountAttachments: a disabled account has none, as in the store.
func (p *fakePlatform) ServiceAccountAttachments(_ context.Context, orgID, accountID string) ([]iam.Attachment, error) {
	p.accounts.mu.Lock()
	defer p.accounts.mu.Unlock()
	if p.accounts.failReads != nil {
		return nil, p.accounts.failReads
	}
	if p.accounts.disabled[accountKey(orgID, accountID)] {
		return nil, nil
	}
	return p.accounts.attachments[accountKey(orgID, accountID)], nil
}

func (p *fakePlatform) PolicyDocument(_ context.Context, _, policyID string, _ int) ([]byte, error) {
	p.accounts.mu.Lock()
	defer p.accounts.mu.Unlock()
	document, found := p.accounts.documents[policyID]
	if !found {
		return nil, errors.New("no such policy")
	}
	return []byte(document), nil
}

// DatabaseKey resolves either spelling of a database id the way the alias table does.
func (p *fakePlatform) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	p.accounts.mu.Lock()
	defer p.accounts.mu.Unlock()
	if p.accounts.failReads != nil {
		return "", false, p.accounts.failReads
	}
	key, found := p.accounts.aliases[alias]
	return key, found, nil
}
