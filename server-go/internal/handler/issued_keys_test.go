package handler

// The in-memory instance stores know a key only while its row lives.
func (s *inMemoryInstanceStore) DatabaseKeyEverIssued(key string) (bool, error) {
	_, live := s.insts[key]
	return live, nil
}
