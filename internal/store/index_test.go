package store

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func seed(t *testing.T, keys ...string) *Store {
	t.Helper()
	s := newStore(t)
	for _, k := range keys {
		put(t, s, k, k)
	}
	return s
}

func list(t *testing.T, s *Store, in ListInput) ListResult {
	t.Helper()
	r, err := s.List("bkt", in)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func keysOf(r ListResult) []string {
	keys := []string{}
	for _, e := range r.Entries {
		keys = append(keys, e.Key)
	}
	return keys
}

// pages follows Last until the listing ends, and returns everything seen.
func pages(t *testing.T, s *Store, in ListInput) (all []string, sizes []int) {
	t.Helper()
	for {
		r := list(t, s, in)
		all = append(append(all, keysOf(r)...), r.Prefixes...)
		sizes = append(sizes, len(r.Entries)+len(r.Prefixes))
		if !r.Truncated {
			return all, sizes
		}
		in.After, in.AfterIsPrefix = r.Last, r.LastIsPrefix
	}
}

func TestListOrderAndPrefix(t *testing.T) {
	s := seed(t, "b", "a/2", "é", "a", "a/1", "B", "ab")
	if got, want := keysOf(list(t, s, ListInput{Max: 10})), []string{"B", "a", "a/1", "a/2", "ab", "b", "é"}; !slices.Equal(got, want) {
		t.Errorf("order: got %q, want %q", got, want)
	}
	if got, want := keysOf(list(t, s, ListInput{Prefix: "a/", Max: 10})), []string{"a/1", "a/2"}; !slices.Equal(got, want) {
		t.Errorf("prefix: got %q, want %q", got, want)
	}
	if got := keysOf(list(t, s, ListInput{Prefix: "zzz", Max: 10})); len(got) != 0 {
		t.Errorf("unmatched prefix: got %q", got)
	}
	if got, want := keysOf(list(t, s, ListInput{Prefix: "a", After: "B", Max: 10})), []string{"a", "a/1", "a/2", "ab"}; !slices.Equal(got, want) {
		t.Errorf("After before the prefix: got %q, want %q", got, want)
	}
}

func TestListPaging(t *testing.T) {
	s := newStore(t)
	want := make([]string, 2500)
	for i := range want {
		want[i] = fmt.Sprintf("k%05d", i)
		s.indexPut("bkt", Entry{Key: want[i]}) // skip 2,500 fsyncs: only the index matters here
	}
	got, sizes := pages(t, s, ListInput{Max: 1000})
	if !slices.Equal(got, want) {
		t.Error("pages skipped or repeated keys")
	}
	if !reflect.DeepEqual(sizes, []int{1000, 1000, 500}) {
		t.Errorf("page sizes %v", sizes)
	}
}

func TestListExactPageIsNotTruncated(t *testing.T) {
	s := seed(t, "a", "b")
	if r := list(t, s, ListInput{Max: 2}); r.Truncated {
		t.Error("nothing is left, but Truncated is set")
	}
}

func TestListDelimiter(t *testing.T) {
	s := seed(t, "a/1", "a/2", "a/b/3", "c", "d/1", "e")
	r := list(t, s, ListInput{Delimiter: "/", Max: 10})
	if !slices.Equal(keysOf(r), []string{"c", "e"}) || !slices.Equal(r.Prefixes, []string{"a/", "d/"}) {
		t.Errorf("got keys %q, prefixes %q", keysOf(r), r.Prefixes)
	}
	r = list(t, s, ListInput{Prefix: "a/", Delimiter: "/", Max: 10})
	if !slices.Equal(keysOf(r), []string{"a/1", "a/2"}) || !slices.Equal(r.Prefixes, []string{"a/b/"}) {
		t.Errorf("under a/: got keys %q, prefixes %q", keysOf(r), r.Prefixes)
	}
	got, sizes := pages(t, s, ListInput{Delimiter: "/", Max: 1})
	if !slices.Equal(got, []string{"a/", "c", "d/", "e"}) || !reflect.DeepEqual(sizes, []int{1, 1, 1, 1}) {
		t.Errorf("one per page: got %q, sizes %v", got, sizes)
	}
}

func TestListMaxZero(t *testing.T) {
	s := seed(t, "a")
	if r := list(t, s, ListInput{Max: 0}); len(r.Entries) != 0 || r.Truncated {
		t.Errorf("got %+v, want empty and not truncated", r)
	}
}

func TestListSurvivesDeletionOfTokenKey(t *testing.T) {
	s := seed(t, "a", "b", "c", "d")
	first := list(t, s, ListInput{Max: 2})
	if err := s.Delete("bkt", first.Last); err != nil {
		t.Fatal(err)
	}
	second := list(t, s, ListInput{Max: 2, After: first.Last})
	if got := keysOf(second); !slices.Equal(got, []string{"c", "d"}) {
		t.Errorf("got %q, want [c d]", got)
	}
}

func TestListReflectsOverwriteAndDelete(t *testing.T) {
	s := seed(t, "a", "b")
	m := put(t, s, "a", "longer")
	if err := s.Delete("bkt", "b"); err != nil {
		t.Fatal(err)
	}
	r := list(t, s, ListInput{Max: 10})
	if len(r.Entries) != 1 || r.Entries[0].Size != 6 || r.Entries[0].MD5 != m.MD5 {
		t.Errorf("got %+v", r.Entries)
	}
}
