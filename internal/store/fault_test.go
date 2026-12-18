package store

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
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
	s.fs.syncDir = func(*os.File) error { return errInjected }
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
	s.fs.syncDir = func(*os.File) error { return errInjected }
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
	s.fs.syncDir = func(d *os.File) error { ops = append(ops, "fsync folder"); return realFS.syncDir(d) }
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

// A write that has already changed its folder when another write's fsync fails
// must fail too: that failed fsync may have covered both changes.
func TestFolderSyncFailureAlsoFailsWritesInFlight(t *testing.T) {
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	cases := map[string]struct {
		write   func(s *Store) error
		changed func(s *Store) bool
	}{
		"put": {
			func(s *Store) error {
				_, err := s.Put(PutInput{Bucket: "bkt", Key: "b", Body: strings.NewReader("x"), Size: 1})
				return err
			},
			func(s *Store) bool { return exists(s.objectPath("bkt", "b")) },
		},
		"delete": {
			func(s *Store) error { return s.Delete("bkt", "old") },
			func(s *Store) bool { return !exists(s.objectPath("bkt", "old")) },
		},
		"create bucket": {
			func(s *Store) error { return s.CreateBucket("second") },
			func(s *Store) bool { return exists(s.bucketDir("second")) },
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			put(t, s, "old", "data")
			if s.stripe("bkt", "a") == s.stripe("bkt", "b") || s.stripe("bkt", "a") == s.stripe("bkt", "old") {
				t.Fatal("the test needs keys with different locks")
			}

			var calls atomic.Int32
			firstSyncing, firstFailed := make(chan struct{}), make(chan struct{})
			s.fs.syncDir = func(*os.File) error {
				if calls.Add(1) > 1 {
					<-firstFailed
					return nil
				}
				close(firstSyncing)
				for deadline := time.Now().Add(5 * time.Second); !c.changed(s) && time.Now().Before(deadline); {
					time.Sleep(time.Millisecond)
				}
				close(firstFailed)
				return errInjected
			}

			first := make(chan error, 1)
			go func() {
				_, err := s.Put(PutInput{Bucket: "bkt", Key: "a", Body: strings.NewReader("x"), Size: 1})
				first <- err
			}()
			<-firstSyncing
			if err := c.write(s); !errors.Is(err, ErrWritesDisabled) {
				t.Errorf("write in flight got %v, want ErrWritesDisabled", err)
			}
			if err := <-first; !errors.Is(err, errInjected) {
				t.Errorf("first write got %v, want the fsync error", err)
			}
		})
	}
}

// Running out of file descriptors is not a disk error: no fsync ran, so writes
// must fail with a retryable error and work again once descriptors free up.
func TestOutOfFileDescriptorsKeepsWritesOn(t *testing.T) {
	s := newStore(t)
	s.fs.openDir = func(string) (*os.File, error) {
		return nil, &os.PathError{Op: "open", Path: "x", Err: syscall.EMFILE}
	}
	// Folders the store already knows keep their open handle, so commits work.
	put(t, s, "k", "data")
	if err := s.Delete("bkt", "k"); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := s.CreateBucket("other"); !errors.Is(err, ErrTooManyOpenFiles) {
		t.Errorf("create bucket: got %v, want ErrTooManyOpenFiles", err)
	}
	if s.WritesDisabled() {
		t.Fatal("running out of descriptors disabled writes")
	}

	s.fs.openDir = realFS.openDir
	if err := s.CreateBucket("other"); err != nil {
		t.Errorf("create bucket retry: %v", err)
	}
	if _, err := s.Put(PutInput{Bucket: "other", Key: "k", Body: strings.NewReader("x"), Size: 1}); err != nil {
		t.Errorf("put in the new bucket: %v", err)
	}
}

func TestFolderSyncFailureIsReported(t *testing.T) {
	s := newStore(t)
	if s.WritesDisabled() {
		t.Fatal("a new store has writes disabled")
	}
	put(t, s, "k", "data")
	s.fs.syncDir = func(*os.File) error { return errInjected }
	s.Delete("bkt", "k")
	if !s.WritesDisabled() {
		t.Error("WritesDisabled is false after a failed folder fsync")
	}
}
