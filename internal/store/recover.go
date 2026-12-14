package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Open locks the data folder and recovers it. There is no log to replay: files
// in tmp/ were never acknowledged, and files in buckets/ are complete.
func Open(dir string, opt Options) (*Store, error) { return open(dir, opt, realFS) }

func open(dir string, opt Options, fs fsOps) (*Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir, opt: opt, fs: fs, index: map[string][]Entry{}}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if s.lock, err = lockFolder(dir); err != nil {
		return nil, err
	}
	if err := s.recover(); err != nil {
		s.lock.Close()
		return nil, err
	}
	return s, nil
}

// The kernel releases this lock if the process dies.
func lockFolder(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "LOCK"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("lock data folder: %w", err)
	}
	return f, nil
}

func (s *Store) recover() error {
	tmp, buckets := filepath.Join(s.dir, "tmp"), filepath.Join(s.dir, "buckets")
	if err := os.RemoveAll(tmp); err != nil {
		return fmt.Errorf("clear tmp: %w", err)
	}
	for _, d := range []string{tmp, buckets} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	dirs, err := os.ReadDir(buckets)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if !d.IsDir() || !validBucketName(d.Name()) {
			s.opt.Log.Warn("ignoring unexpected entry", "path", filepath.Join(buckets, d.Name()))
			continue
		}
		if err := s.loadBucket(d.Name()); err != nil {
			return fmt.Errorf("load bucket %s: %w", d.Name(), err)
		}
	}
	// The last process may have died between a rename and its folder fsync.
	for _, d := range []string{buckets, s.dir, filepath.Dir(s.dir)} {
		if err := s.syncDir(d); err != nil {
			return err
		}
	}
	return nil
}

// Damaged files are logged and kept: GET reports them, PUT or DELETE clears them.
func (s *Store) loadBucket(bucket string) error {
	dir := s.bucketDir(bucket)
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	entries := make([]Entry, 0, len(files))
	for _, file := range files {
		path := filepath.Join(dir, file.Name())
		meta, err := readMeta(path)
		if err == nil && hashKey(meta.Key) != file.Name() {
			err = fmt.Errorf("%w: file name does not match its key", ErrCorrupt)
		}
		if err != nil {
			s.opt.Log.Error("skipping unreadable object", "path", path, "err", err)
			continue
		}
		entries = append(entries, Entry{Key: meta.Key, MD5: meta.MD5, Size: meta.Size, Modified: meta.Modified})
	}
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Key, b.Key) })
	s.index[bucket] = entries
	return s.syncDir(dir)
}

func readMeta(path string) (Meta, error) {
	f, err := os.Open(path)
	if err != nil {
		return Meta{}, err
	}
	defer f.Close()
	return readFooter(f)
}
