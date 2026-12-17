package store

import (
	"strings"
	"testing"
)

func TestOwnerIsStoredAndSurvivesRestart(t *testing.T) {
	s := newStore(t)
	if _, err := s.Put(PutInput{Bucket: "bkt", Key: "k", Body: strings.NewReader("x"), Size: 1, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	if got := list(t, s, ListInput{Max: 10}).Entries[0].Owner; got != "alice" {
		t.Errorf("owner %q, want alice", got)
	}
	if got := list(t, reopen(t, s), ListInput{Max: 10}).Entries[0].Owner; got != "alice" {
		t.Errorf("after restart: owner %q, want alice", got)
	}
}
