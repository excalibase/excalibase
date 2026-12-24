package handler

import "context"

func (s *mockUserStore) ChangeUserPassword(ctx context.Context, userID, hash string, generation int64) (int64, error) {
	s.mu.Lock()
	var username string
	if u := s.users[userID]; u != nil {
		username = u.Username
	}
	s.mu.Unlock()
	return generation + 1, s.UpdateUserPassword(ctx, username, hash)
}
