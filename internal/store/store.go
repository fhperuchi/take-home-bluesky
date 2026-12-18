// Package store is a crash-safe object store on a local disk.
//
// Objects are written and fsynced in tmp/, then renamed to
// buckets/<bucket>/<sha256(key)>. The rename is the only commit point.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

var (
	ErrNoSuchBucket      = errors.New("no such bucket")
	ErrBucketExists      = errors.New("bucket already exists")
	ErrInvalidBucketName = errors.New("invalid bucket name")
	ErrNoSuchKey         = errors.New("no such key")
	ErrNoSpace           = errors.New("not enough disk space")
	ErrWritesDisabled    = errors.New("writes are disabled after a failed fsync; restart the server")
	ErrTooManyOpenFiles  = errors.New("out of file descriptors; retry later")
	ErrIncompleteBody    = errors.New("body length does not match the declared length")
	ErrLocked            = errors.New("data folder is in use by another server")
)

// Options are the settings Open uses.
type Options struct {
	MinFree uint64 // free bytes to keep in reserve
	Log     *slog.Logger
}

// Store is the storage engine: objects on disk plus an in-memory index of keys.
type Store struct {
	dir  string
	opt  Options
	fs   fsOps
	lock *os.File

	// Set after a failed folder fsync, cleared only by a restart. Retrying is
	// not safe: the next fsync can succeed without the data being on disk.
	writesDisabled atomic.Bool
	syncMu         sync.Mutex          // see syncDir
	dirs           map[string]*os.File // open folders, so an fsync never needs a new descriptor

	stripes  [256]sync.RWMutex // one per group of keys
	createMu sync.Mutex

	indexMu sync.RWMutex
	index   map[string][]Entry // bucket -> entries sorted by key
}

func (s *Store) CreateBucket(name string) error {
	if !validBucketName(name) {
		return ErrInvalidBucketName
	}
	s.createMu.Lock()
	defer s.createMu.Unlock()
	if s.writesDisabled.Load() {
		return ErrWritesDisabled
	}
	if s.BucketExists(name) {
		return ErrBucketExists
	}
	if err := os.Mkdir(s.bucketDir(name), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return diskError("create bucket", err)
	}
	if err := s.syncDir(filepath.Join(s.dir, "buckets")); err != nil {
		return err
	}
	if _, err := s.openDir(s.bucketDir(name)); err != nil {
		return err
	}
	s.indexMu.Lock()
	s.index[name] = nil
	s.indexMu.Unlock()
	return nil
}

func (s *Store) BucketExists(name string) bool {
	s.indexMu.RLock()
	defer s.indexMu.RUnlock()
	_, ok := s.index[name]
	return ok
}

// Delete removes an object. Deleting a missing key succeeds, as in S3.
func (s *Store) Delete(bucket, key string) error {
	if !s.BucketExists(bucket) {
		return ErrNoSuchBucket
	}
	err := s.commit(bucket, key, func(path string) error {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return ErrNoSuchKey
		}
		if err != nil {
			return diskError("delete", err)
		}
		return nil
	}, func() { s.indexRemove(bucket, key) })
	if errors.Is(err, ErrNoSuchKey) {
		return nil
	}
	return err
}

// commit changes one object's file and makes the change durable. Readers of the
// key wait until it is. The index follows the disk even if the fsync fails.
func (s *Store) commit(bucket, key string, change func(path string) error, updateIndex func()) error {
	mu := s.stripe(bucket, key)
	mu.Lock()
	defer mu.Unlock()
	if s.writesDisabled.Load() {
		return ErrWritesDisabled
	}
	if err := change(s.objectPath(bucket, key)); err != nil {
		return err
	}
	err := s.syncDir(s.bucketDir(bucket))
	updateIndex()
	return err
}

// WritesDisabled reports whether a failed fsync has stopped all writes.
func (s *Store) WritesDisabled() bool { return s.writesDisabled.Load() }

func (s *Store) Close() error {
	s.syncMu.Lock()
	for _, d := range s.dirs {
		d.Close()
	}
	s.dirs = nil
	s.syncMu.Unlock()
	return s.lock.Close()
}

// openDir returns the folder's cached handle, opening it on first use.
func (s *Store) openDir(path string) (*os.File, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	return s.openDirLocked(path)
}

func (s *Store) openDirLocked(path string) (*os.File, error) {
	if d, ok := s.dirs[path]; ok {
		return d, nil
	}
	d, err := s.fs.openDir(path)
	if err != nil {
		return nil, diskError("open folder", err)
	}
	s.dirs[path] = d
	return d, nil
}

// syncDir runs one folder fsync at a time. A failed fsync may have covered other
// writes too, so those must see writesDisabled instead of trusting a later fsync.
// Failing to open the folder is different: no fsync ran, so nothing was lost.
func (s *Store) syncDir(path string) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if s.writesDisabled.Load() {
		return ErrWritesDisabled
	}
	d, err := s.openDirLocked(path)
	if err != nil {
		return err
	}
	if err := s.fs.syncDir(d); err != nil {
		s.writesDisabled.Store(true)
		s.opt.Log.Error("folder fsync failed; writes disabled until restart", "path", path, "err", err)
		return fmt.Errorf("fsync folder: %w", err)
	}
	return nil
}

func (s *Store) bucketDir(bucket string) string {
	return filepath.Join(s.dir, "buckets", bucket)
}

// objectPath hashes the key to avoid path traversal, long file names and
// collisions on case-insensitive disks.
func (s *Store) objectPath(bucket, key string) string {
	return filepath.Join(s.bucketDir(bucket), hashKey(key))
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// stripe returns the lock for one object: the same object always gets the same
// lock, and different objects usually get different ones so they run in parallel.
func (s *Store) stripe(bucket, key string) *sync.RWMutex {
	h := fnv.New32a()
	h.Write([]byte(bucket + "\x00" + key))
	return &s.stripes[h.Sum32()%uint32(len(s.stripes))]
}

func (s *Store) checkSpace(size int64) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.dir, &st); err != nil {
		return fmt.Errorf("check free space: %w", err)
	}
	free := uint64(st.Bavail) * uint64(st.Bsize)
	if free < s.opt.MinFree || free-s.opt.MinFree < uint64(size) {
		return ErrNoSpace
	}
	return nil
}

func diskError(op string, err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return fmt.Errorf("%s: %w", op, ErrNoSpace)
	}
	if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) {
		return fmt.Errorf("%s: %w: %w", op, ErrTooManyOpenFiles, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func validBucketName(name string) bool {
	return bucketName.MatchString(name) && !strings.Contains(name, "..")
}
