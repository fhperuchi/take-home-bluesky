package store

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
)

var errInjected = errors.New("injected failure")

func tmpFiles(t *testing.T, s *Store) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.dir, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// Every failure before the commit point must leave the old object in place and
// no temp file behind.
func TestFailureBeforeCommitKeepsOldObject(t *testing.T) {
	cases := []struct {
		name    string
		sabot   func(s *Store, in *PutInput)
		wantErr error
	}{
		{"body ends early", func(_ *Store, in *PutInput) { in.Size++ }, ErrIncompleteBody},
		{"body longer than declared", func(_ *Store, in *PutInput) { in.Size-- }, ErrIncompleteBody},
		{"body read error", func(_ *Store, in *PutInput) {
			in.Body = io.MultiReader(strings.NewReader("ne"), iotest.ErrReader(errInjected))
		}, errInjected},
		{"finalize rejects", func(_ *Store, in *PutInput) {
			in.Finalize = func([]byte) (*Checksum, error) { return nil, errInjected }
		}, errInjected},
		{"disk full", func(s *Store, _ *PutInput) {
			s.fs.write = func(*os.File, []byte) (int, error) { return 0, syscall.ENOSPC }
		}, ErrNoSpace},
		{"file fsync fails", func(s *Store, _ *PutInput) {
			s.fs.syncFile = func(*os.File) error { return errInjected }
		}, errInjected},
		{"rename fails", func(s *Store, _ *PutInput) {
			s.fs.rename = func(string, string) error { return errInjected }
		}, errInjected},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newStore(t)
			put(t, s, "k", "old")
			in := PutInput{Bucket: "bkt", Key: "k", Body: strings.NewReader("new"), Size: 3}
			c.sabot(s, &in)

			if _, err := s.Put(in); !errors.Is(err, c.wantErr) {
				t.Errorf("got error %v, want %v", err, c.wantErr)
			}
			if got := get(t, s, "k"); got != "old" {
				t.Errorf("object is now %q, want old", got)
			}
			if n := tmpFiles(t, s); n != 0 {
				t.Errorf("%d temp files left behind", n)
			}
			// The failure must not poison later writes.
			s.fs = realFS
			put(t, s, "k", "newer")
		})
	}
}

func TestBodyErrorsAreTheClientsFault(t *testing.T) {
	s := newStore(t)
	_, err := s.Put(PutInput{Bucket: "bkt", Key: "k", Body: iotest.ErrReader(errInjected), Size: 3})
	var bodyErr *BodyError
	if !errors.As(err, &bodyErr) {
		t.Errorf("got %T, want *BodyError", err)
	}
}

// After a failed folder fsync nobody knows what is on disk, so the store must
// stop accepting writes rather than acknowledge something it cannot promise.
func TestFolderSyncFailureDisablesWrites(t *testing.T) {
	s := newStore(t)
	put(t, s, "k", "old")
	s.fs.syncDir = func(string) error { return errInjected }
	if _, err := s.Put(PutInput{Bucket: "bkt", Key: "k", Body: strings.NewReader("new"), Size: 3}); !errors.Is(err, errInjected) {
		t.Errorf("got %v, want the fsync error", err)
	}
	s.fs = realFS // the disk "recovers", but the store must not trust it

	if _, err := s.Put(PutInput{Bucket: "bkt", Key: "k2", Body: strings.NewReader("x"), Size: 1}); !errors.Is(err, ErrWritesDisabled) {
		t.Errorf("put: got %v, want ErrWritesDisabled", err)
	}
	if err := s.Delete("bkt", "k"); !errors.Is(err, ErrWritesDisabled) {
		t.Errorf("delete: got %v, want ErrWritesDisabled", err)
	}
	if err := s.CreateBucket("other"); !errors.Is(err, ErrWritesDisabled) {
		t.Errorf("create bucket: got %v, want ErrWritesDisabled", err)
	}
	if got := get(t, s, "k"); got != "new" {
		t.Errorf("reads should still work, got %q", got)
	}
	if n := tmpFiles(t, s); n != 0 {
		t.Errorf("%d temp files left behind", n)
	}
}

func TestDeleteFolderSyncFailure(t *testing.T) {
	s := newStore(t)
	put(t, s, "k", "old")
	s.fs.syncDir = func(string) error { return errInjected }
	if err := s.Delete("bkt", "k"); !errors.Is(err, errInjected) {
		t.Errorf("got %v, want the fsync error", err)
	}
	if err := s.Delete("bkt", "k"); !errors.Is(err, ErrWritesDisabled) {
		t.Errorf("a retry must not report success, got %v", err)
	}
}

// kill -9 cannot test power-loss safety, because the kernel still writes its
// cache. What protects against a power cut is this exact order.
func TestDurabilityOrder(t *testing.T) {
	s := newStore(t)
	var ops []string
	s.fs.syncFile = func(f *os.File) error { ops = append(ops, "fsync file"); return realFS.syncFile(f) }
	s.fs.rename = func(a, b string) error { ops = append(ops, "rename"); return realFS.rename(a, b) }
	s.fs.syncDir = func(p string) error { ops = append(ops, "fsync folder"); return realFS.syncDir(p) }
	put(t, s, "k", "data")
	if want := []string{"fsync file", "rename", "fsync folder"}; !slices.Equal(ops, want) {
		t.Errorf("PUT did %q, want %q", ops, want)
	}
	ops = nil
	if err := s.Delete("bkt", "k"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"fsync folder"}; !slices.Equal(ops, want) {
		t.Errorf("DELETE did %q, want %q", ops, want)
	}
}
