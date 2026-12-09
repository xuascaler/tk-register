package core

// AGY drafts have a distinct authenticated encryption purpose; ciphertext from
// Claude drafts, another owner or another flow cannot be reused here.
func (s *Store) SealAGYFlow(owner uint64, id, value string) (string, error) {
	return s.encrypt("agy-flow:"+idString(owner)+":"+id, value)
}

func (s *Store) OpenAGYFlow(owner uint64, id, value string) (string, error) {
	return s.decrypt("agy-flow:"+idString(owner)+":"+id, value)
}
