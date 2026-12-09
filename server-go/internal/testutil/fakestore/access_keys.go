package fakestore

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// FindByAccessKeyID returns the key with that public ID, revoked or not, or nil.
func (s *Tokens) FindByAccessKeyID(_ context.Context, keyID string) (*domain.AccessToken, error) {
	for _, token := range s.ByHash {
		if token.KeyID == keyID {
			return token, nil
		}
	}
	return nil, nil
}

// RevokeAccessKey marks the key revoked and keeps the row.
func (s *Tokens) RevokeAccessKey(_ context.Context, keyID string, _ time.Time) error {
	for _, token := range s.ByHash {
		if token.KeyID == keyID {
			token.Status = domain.TokenStatusRevoked
		}
	}
	return nil
}

func (s *Tokens) activeKeysOf(userID string) int {
	held := 0
	for _, token := range s.ByHash {
		if token.UserID == userID && token.CountsAgainstKeyCap(time.Now()) {
			held++
		}
	}
	return held
}

// CreateAccessKeyCapped stores the key while its owner holds fewer than maxActive.
func (s *Tokens) CreateAccessKeyCapped(_ context.Context, token *domain.AccessToken, maxActive int) error {
	if s.activeKeysOf(token.UserID) >= maxActive {
		return storage.ErrAccessKeyLimit
	}
	s.ByHash[token.TokenHash] = token
	return nil
}

// RotateAccessKey follows the rules of the Postgres store's rotation.
func (s *Tokens) RotateAccessKey(_ context.Context, oldKeyID string, fresh *domain.AccessToken, grace time.Duration, maxActive int) (*time.Time, error) {
	now := time.Now()
	old, _ := s.FindByAccessKeyID(context.Background(), oldKeyID)
	if old == nil || old.UserID != fresh.UserID || !old.CountsAgainstKeyCap(now) {
		return nil, storage.ErrAccessKeyNotRotatable
	}
	var until *time.Time
	if grace <= 0 {
		old.Status = domain.TokenStatusRevoked
	} else {
		if s.activeKeysOf(fresh.UserID) > maxActive {
			return nil, storage.ErrAccessKeyLimit
		}
		end := now.Add(grace)
		if old.ExpiresAt != nil && old.ExpiresAt.Before(end) {
			end = *old.ExpiresAt
		}
		old.ExpiresAt, until = &end, &end
	}
	s.ByHash[fresh.TokenHash] = fresh
	return until, nil
}
