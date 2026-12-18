package store

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func reopen(t *testing.T, s *Store) *Store {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(s.dir, quiet())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	return again
}

func TestReopenKeepsObjects(t *testing.T) {
	s := seed(t, "b", "a/../x", "a")
	before := list(t, s, ListInput{Max: 10})
	s = reopen(t, s)
	after := list(t, s, ListInput{Max: 10})
	if !slices.Equal(keysOf(before), keysOf(after)) || before.Entries[0].MD5 != after.Entries[0].MD5 {
		t.Errorf("listing changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if got := get(t, s, "a/../x"); got != "a/../x" {
		t.Errorf("got %q", got)
	}
}

func TestReopenClearsTmp(t *testing.T) {
	s := seed(t, "a")
	if err := os.WriteFile(filepath.Join(s.dir, "tmp", "put-123"), []byte("half an upl"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := tmpFiles(t, reopen(t, s)); n != 0 {
		t.Errorf("%d leftovers in tmp", n)
	}
}

func TestDamagedObject(t *testing.T) {
	damage := map[string]func(s *Store) error{
		"truncated": func(s *Store) error { return os.Truncate(s.objectPath("bkt", "bad"), 5) },
		"file of another key": func(s *Store) error {
			raw, err := os.ReadFile(s.objectPath("bkt", "good"))
			if err != nil {
				return err
			}
			return os.WriteFile(s.objectPath("bkt", "bad"), raw, 0o600)
		},
	}
	for name, breakIt := range damage {
		t.Run(name, func(t *testing.T) {
			s := seed(t, "bad", "good")
			if err := breakIt(s); err != nil {
				t.Fatal(err)
			}
			s = reopen(t, s) // one bad file must not stop the server from starting

			if got := keysOf(list(t, s, ListInput{Max: 10})); !slices.Equal(got, []string{"good"}) {
				t.Errorf("listed %q, want only good", got)
			}
			// Not ErrNoSuchKey: the object is damaged, not absent.
			if _, err := s.Get("bkt", "bad"); !errors.Is(err, ErrCorrupt) {
				t.Errorf("get: %v, want ErrCorrupt", err)
			}
			put(t, s, "bad", "repaired")
			if got := get(t, s, "bad"); got != "repaired" {
				t.Errorf("after repair: %q", got)
			}
		})
	}
}

func TestStrayFilesAreIgnored(t *testing.T) {
	s := seed(t, "a")
	for _, p := range []string{"buckets/.DS_Store", "buckets/bkt/.DS_Store"} {
		if err := os.WriteFile(filepath.Join(s.dir, p), []byte("finder"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := keysOf(list(t, reopen(t, s), ListInput{Max: 10})); !slices.Equal(got, []string{"a"}) {
		t.Errorf("listed %q", got)
	}
}

// If a previous process died between rename and fsync, the new object is
// visible but could still vanish in a power cut. Serving it before syncing
// would promise more than the disk does.
func TestOpenSyncsBucketDirs(t *testing.T) {
	s := seed(t, "a")
	s.Close()
	var synced []string
	fs := realFS
	fs.syncDir = func(d *os.File) error {
		synced = append(synced, d.Name())
		return realFS.syncDir(d)
	}
	again, err := open(s.dir, quiet(), fs)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	for _, dir := range []string{"buckets", "buckets/bkt"} {
		if !slices.Contains(synced, filepath.Join(s.dir, dir)) {
			t.Errorf("%s was not synced; synced %q", dir, synced)
		}
	}
}

func TestOpenFailsIfSyncFails(t *testing.T) {
	s := seed(t, "a")
	s.Close()
	fs := realFS
	fs.syncDir = func(*os.File) error { return errInjected }
	if _, err := open(s.dir, quiet(), fs); !errors.Is(err, errInjected) {
		t.Errorf("got %v, want the fsync error", err)
	}
}
